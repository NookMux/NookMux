package dbmigrate

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"testing"
	"time"

	dbstore "github.com/NookMux/NookMux/internal/store/db"
	dbschema "github.com/NookMux/NookMux/internal/store/db/schema"
	"github.com/NookMux/NookMux/internal/store/dialect"
	"github.com/NookMux/NookMux/internal/store/storetest"
	"gorm.io/gorm/clause"
)

// 本文件在真实库（MySQL）上验证迁移锁在迁移期间丢失之后立刻重启的行为（迁移设计的「持锁期间」一节）：
//   - 持锁的副本有一条语句正在服务端等元数据锁时，持锁连接被结束：这个副本的启动以「迁移锁在迁移期间丢失」的
//     错误终止，被取消的那条语句仍留在服务端继续等锁；
//   - 立刻重启：新的一次执行取到迁移锁，守卫看不到那条还在等锁的语句，同一条加列语句再下发一次；挡住它们的会话
//     结束之后先到的那条执行成功，后一条以重复的列名失败，这次启动以错误终止；
//   - 再重启一次成功：守卫跳过已经生效的加列语句，结构与版本行正确。
//
// 两个启动失败的副本都是真实的子进程（入口是 TestLiveBootHelperProcess）。库先按内嵌的脚本全新安装，之后的启动
// 迁移只剩只供测试的结构版本 boot_probe 与 lock_probe 要执行：lock_probe 给应用表 channels 加列、建索引。

// lockKeepAliveInterval 与执行器持锁期间的保活间隔相同：保活从取到迁移锁的时刻起每隔这么久做一次。
const lockKeepAliveInterval = 30 * time.Second

// mySQLLockConnection 匹配 MySQL 上「已取得迁移锁」的日志里的连接号。
var mySQLLockConnection = regexp.MustCompile(`连接号 (\d+)`)

// lockConnectionID 取出 MySQL 上「已取得迁移锁」的日志 line 里持锁连接的连接号。
func lockConnectionID(t *testing.T, line string) int {
	t.Helper()

	match := mySQLLockConnection.FindStringSubmatch(line)
	if match == nil {
		t.Fatalf("「已取得迁移锁」的日志里没有连接号：%s", line)
	}
	id, err := strconv.Atoi(match[1])
	if err != nil {
		t.Fatalf("「已取得迁移锁」的日志里的连接号 %q 不是整数: %v", match[1], err)
	}
	return id
}

// metadataLockWaiters 给出 handle 所连的 MySQL 上正在等元数据锁的会话数。
func metadataLockWaiters(t *testing.T, handle *dbstore.Handle) int {
	t.Helper()

	var waiting int
	if err := handle.Raw("SELECT count(*) FROM information_schema.PROCESSLIST WHERE STATE = 'Waiting for table metadata lock'").Scan(&waiting).Error; err != nil {
		t.Fatalf("查询正在等元数据锁的会话失败: %v", err)
	}
	return waiting
}

// awaitMetadataLockWaiters 等到 handle 所连的 MySQL 上等元数据锁的会话数正好是 want，超过上限时判测试失败。
func awaitMetadataLockWaiters(t *testing.T, handle *dbstore.Handle, want int) {
	t.Helper()

	deadline := time.Now().Add(60 * time.Second)
	for {
		if got := metadataLockWaiters(t, handle); got == want {
			return
		} else if time.Now().After(deadline) {
			t.Fatalf("等元数据锁的会话数在 %s 之后是 %d 个, want %d 个", 60*time.Second, got, want)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// awaitKeepAliveMidpoint 等到 takenAt 之后落在保活间隔正中间的时刻。takenAt 是副本取到迁移锁的时刻，保活从这一刻
// 起每隔 lockKeepAliveInterval 做一次。
func awaitKeepAliveMidpoint(t *testing.T, takenAt time.Time) {
	t.Helper()

	midpoint := takenAt.Add(lockKeepAliveInterval / 2)
	for !midpoint.After(time.Now()) {
		midpoint = midpoint.Add(lockKeepAliveInterval)
	}
	time.Sleep(time.Until(midpoint))
}

// assertStatementIndexes 断言 child 这次启动为主库轨道上各版本下发的语句序号：want 按版本号给出，没有列出的版本
// 不下发任何语句。who 说明这个子进程。
func assertStatementIndexes(t *testing.T, who string, child *bootChild, want map[int][]int) {
	t.Helper()

	for _, statement := range child.statements() {
		if statement.Track != dbschema.TrackMain {
			t.Errorf("%s下发了主库轨道之外的脚本语句：%s 轨道的版本 %d 的第 %d 条", who, statement.Track, statement.Version, statement.Index)
		}
	}
	for version, indexes := range want {
		if got := scriptIndexes(child.statements(), dbschema.TrackMain, version); !slices.Equal(got, indexes) {
			t.Errorf("%s为主库轨道的版本 %d 下发的语句序号 = %v, want %v", who, version, got, indexes)
		}
	}
	if got := len(child.statements()); got != len(want[probeVersionNumber])+len(want[lockProbeVersionNumber]) {
		t.Errorf("%s共下发了 %d 条脚本语句, want 只有所列版本的 %d 条：%v", who, got, len(want[probeVersionNumber])+len(want[lockProbeVersionNumber]), child.statements())
	}
}

// TestLiveMySQLRestartRightAfterMigrationLockLost 是迁移锁丢失之后立刻重启。另一个会话在事务里读过表 channels，持有
// 它的元数据锁，结构版本 lock_probe 的加列语句在服务端等这把锁；这时结束持锁连接，持锁的副本在下一次保活时
// 发觉迁移锁丢失，以错误终止启动，被取消的加列语句留在服务端继续等锁。立刻重启的副本取到迁移锁，守卫看不到那条
// 还在等锁的加列语句，把同一条语句再下发一次；事务结束之后先到的那条执行成功，后一条以重复的列名失败。再重启
// 一次成功。
func TestLiveMySQLRestartRightAfterMigrationLockLost(t *testing.T) {
	if kind := storetest.Current(t).Kind; kind != dialect.MySQL {
		t.Skip("被取消之后仍留在服务端等元数据锁的语句只在 MySQL 上出现")
	}
	target := storetest.Boot(t)
	storetest.RunAsMaster(t)
	if err := InitDB(); err != nil {
		t.Fatalf("全新安装失败: %v", err)
	}
	closeMainPool(t)
	observer := openBootHandle(t, target)

	// 另一个会话在事务里读过 channels：事务结束之前它一直持有 channels 的元数据锁。
	blocker := observer.DB.Begin()
	if blocker.Error != nil {
		t.Fatalf("开启持有元数据锁的事务失败: %v", blocker.Error)
	}
	t.Cleanup(func() { _ = blocker.Rollback().Error })
	var firstID int
	if err := blocker.Raw("SELECT ? FROM ? LIMIT 1", clause.Column{Name: "id"}, clause.Table{Name: lockProbeTable}).Scan(&firstID).Error; err != nil {
		t.Fatalf("在事务里读表 %s 失败: %v", lockProbeTable, err)
	}

	alter := scriptPoint{track: dbschema.TrackMain, version: lockProbeVersionNumber, index: 1}
	first := startBootChild(t, target, bootChildOptions{hold: &alter, scripts: bootScriptsLockProbe})
	lockLine := first.awaitLine(t, "持锁的进程取得迁移锁", "SYS\t已取得迁移锁", 60*time.Second)
	first.awaitLine(t, "持锁的进程停在加列语句之前", "HELD", 60*time.Second)

	// 迁移锁丢失由保活发觉，加列语句自己等元数据锁也有上限，两个时限都是 30 秒。让加列语句在两次保活的正中间
	// 下发：结束持锁连接之后，下一次保活发觉时加列语句离自己的等锁上限还有大约一半间隔。
	awaitKeepAliveMidpoint(t, lockLine.at)
	first.release(t)
	awaitMetadataLockWaiters(t, observer, 1)
	if err := observer.DB.Exec(fmt.Sprintf("KILL %d", lockConnectionID(t, lockLine.text))).Error; err != nil {
		t.Fatalf("结束持锁连接失败: %v", err)
	}

	if code := first.wait(t, 2*time.Minute); code != bootHelperFailureCode {
		first.report()
		t.Fatalf("持锁连接被结束之后启动的进程以退出码 %d 结束, want %d", code, bootHelperFailureCode)
	}
	requireErrorContains(t, errors.New(first.bootError(t)), "迁移主库失败", "迁移锁在迁移期间丢失",
		fmt.Sprintf("main 轨道的版本 %d（%s）的第 1 条语句", lockProbeVersionNumber, lockProbeVersionName))
	// 被取消的加列语句留在服务端：启动的进程已经退出，等元数据锁的会话还在。
	// 持锁的进程执行完 boot_probe 并留下它的版本行，之后在 lock_probe 的加列语句上中止：lock_probe 没有版本行。
	assertStatementIndexes(t, "持锁的进程", first, map[int][]int{probeVersionNumber: {1, 2, 3}, lockProbeVersionNumber: {1}})
	awaitMetadataLockWaiters(t, observer, 1)
	time.Sleep(time.Second)
	if got := metadataLockWaiters(t, observer); got != 1 {
		t.Fatalf("启动的进程退出 1 秒之后等元数据锁的会话 = %d 个, want 被取消的加列语句仍留在服务端（1 个）", got)
	}

	// 立刻重启：新的一次执行守卫看不到还在等锁的加列语句，同一条语句再下发一次。
	second := startBootChild(t, target, bootChildOptions{scripts: bootScriptsLockProbe})
	awaitMetadataLockWaiters(t, observer, 2)
	if err := blocker.Commit().Error; err != nil {
		t.Fatalf("结束持有元数据锁的事务失败: %v", err)
	}
	if code := second.wait(t, 2*time.Minute); code != bootHelperFailureCode {
		second.report()
		t.Fatalf("立刻重启的进程以退出码 %d 结束, want 与留在服务端的加列语句相撞之后以 %d 结束", code, bootHelperFailureCode)
	}
	requireErrorContains(t, errors.New(second.bootError(t)), "迁移主库失败",
		fmt.Sprintf("main 轨道的版本 %d（%s）的第 1 条语句", lockProbeVersionNumber, lockProbeVersionName), "Duplicate column name")
	awaitMetadataLockWaiters(t, observer, 0)
	// 立刻重启的进程只剩 lock_probe 要执行：boot_probe 已有版本行。
	assertStatementIndexes(t, "立刻重启的进程", second, map[int][]int{lockProbeVersionNumber: {1}})

	// 再启动一次成功：boot_probe 已有版本行，lock_probe 跳过已经生效的加列语句、建出索引。
	storetest.RunAsMaster(t)
	useStartupScripts(t, startupScriptsWithLockProbe)
	third := traceStartup(t)
	if err := InitDB(); err != nil {
		t.Fatalf("迁移锁丢失后重启失败一次之后的再次启动失败: %v", err)
	}
	if got := scriptIndexes(third.statements(), dbschema.TrackMain, lockProbeVersionNumber); !slices.Equal(got, []int{2}) {
		t.Errorf("再次启动为结构版本 lock_probe 下发的语句序号 = %v, want 只有建索引的语句 [2]", got)
	}
	if got := scriptIndexes(third.statements(), dbschema.TrackMain, probeVersionNumber); len(got) != 0 {
		t.Errorf("再次启动时结构版本 boot_probe 已有版本行，仍为它下发了语句 %v", got)
	}
	kind := dbstore.DB.Kind()
	assertVersionRows(t, dbstore.DB, dbschema.TrackMain, kind, append(append(freshRows(dbschema.TrackMain), probeRow), lockProbeRow))
	assertVersionRows(t, dbstore.DB, dbschema.TrackLog, kind, freshRows(dbschema.TrackLog))
	lines := initLinesOfTable(readInitStructure(t, dbstore.DB.DB, kind), lockProbeTable)
	if !fixtureHasLine(lines, "列 "+lockProbeTable+"."+lockProbeColumn+" ") || !fixtureHasLine(lines, fixtureIndexPrefix(lockProbeTable, lockProbeIndex)) {
		t.Errorf("再次启动之后表 %s 的结构 = %q, want 有列 %s 与索引 %s", lockProbeTable, lines, lockProbeColumn, lockProbeIndex)
	}
}
