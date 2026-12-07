package dbmigrate

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	dbstore "github.com/NookMux/NookMux/internal/store/db"
	frozenmodels "github.com/NookMux/NookMux/internal/store/db/migrate/frozenmodels"
	dbschema "github.com/NookMux/NookMux/internal/store/db/schema"
	"github.com/NookMux/NookMux/internal/store/dialect"
	"github.com/NookMux/NookMux/internal/store/storetest"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// 本文件在真实库上验证从节点的启动核对（TestLiveInitDBAsSlaveVerifiesVersions 与
// TestLiveInitLogDBAsSlaveVerifiesLogTrack 覆盖「库里还没有版本」的情形，这里覆盖其余几种）：
//   - 库里多出程序里没有的版本：声明为 rollback_safe 时按一致处理，从节点与主节点都能启动；没有声明时从节点
//     拒绝启动（TestLiveInitDBAsSlaveOnUnknownVersion）；
//   - 版本号相同而名称不同：从节点拒绝启动（TestLiveInitDBAsSlaveRejectsRenamedVersion）；
//   - 存量库打基线并迁移完成之后从节点的比对通过，基线行不参与比较（TestLiveInitDBAsSlavePassesOnUpgradedLegacyDatabase）；
//   - 主节点迁移到一半时从节点等待，超过等待上限之后拒绝启动，错误里只写明缺少的版本；主节点完成之后通过
//     （TestLiveInitDBAsSlaveWaitsForRemainingVersions）；
//   - 主节点在执行不向后兼容的结构版本时中途退出，库里有状态为 running 的版本行：从节点把它按缺少处理，同样等待并在
//     上限之后拒绝启动（TestLiveInitDBAsSlaveWaitsForRunningVersion）。

// futureVersion 是往版本表里写入「程序里没有的版本」时用的版本号与名称。
const (
	futureVersion      = 99
	futureVersionName  = "future_schema"
	futureLogVersion   = 98
	futureLogName      = "future_log_backfill"
	renamedVersionName = "renamed_version"
)

// insertAppliedVersionRow 往版本表里写入一行版本记录：轨道、版本号、名称由参数给出，校验和取 Go 迁移与基线行的
// 占位值。rollback_safe 的写法随库不同：PostgreSQL 系的列是布尔值，其余数据库上是 1 或 0。
func insertAppliedVersionRow(t *testing.T, handle *gorm.DB, kind dialect.Kind, track dbschema.Track, version int, name string, rollbackSafe bool) {
	t.Helper()

	literal := "0"
	if rollbackSafe {
		literal = "1"
	}
	if dbstore.NewHandle(nil, kind).Dialect.Family() == dialect.FamilyPostgreSQL {
		literal = strings.Replace(literal, "0", "FALSE", 1)
		literal = strings.Replace(literal, "1", "TRUE", 1)
	}
	err := handle.Exec("INSERT INTO ? (?, ?, ?, ?, ?, ?, ?) VALUES (?, ?, ?, ?, "+literal+", 0, 0)",
		clause.Table{Name: dbschema.MigrationsTable},
		clause.Column{Name: "track"}, clause.Column{Name: "version"}, clause.Column{Name: "name"}, clause.Column{Name: "checksum"},
		clause.Column{Name: "rollback_safe"}, clause.Column{Name: "applied_at"}, clause.Column{Name: "execution_ms"},
		string(track), version, name, dbschema.ChecksumPlaceholder).Error
	if err != nil {
		t.Fatalf("往 %s 轨道写入多出的版本 %d（%s）失败: %v", track, version, name, err)
	}
}

// bootAsMaster 以主节点身份对当前库执行一次 InitDB，启动失败时判测试失败。调用处的库可以是空库、存量库或删过
// 版本行的库：空库上是全新安装，存量库上是打基线之后的升级，删过版本行的库上重新执行被删掉版本行的版本。
func bootAsMaster(t *testing.T) {
	t.Helper()

	storetest.RunAsMaster(t)
	if err := InitDB(); err != nil {
		t.Fatalf("主节点的启动失败: %v", err)
	}
}

// TestLiveInitDBAsSlaveOnUnknownVersion 是库里多出程序里没有的版本（日志库与主库同库，两条轨道各多出一个）：
// 多出的版本声明为 rollback_safe 时，从节点与主节点都能启动，多出的版本行原样留在库里；有一个没有声明为
// rollback_safe 时从节点拒绝启动，错误里写明这个版本。
func TestLiveInitDBAsSlaveOnUnknownVersion(t *testing.T) {
	t.Run("声明为 rollback_safe 的版本按一致处理", func(t *testing.T) {
		target := storetest.Boot(t)
		bootAsMaster(t)
		handle := openBootHandle(t, target)
		kind := handle.Kind()
		insertAppliedVersionRow(t, handle.DB, kind, dbschema.TrackMain, futureVersion, futureVersionName, true)
		insertAppliedVersionRow(t, handle.DB, kind, dbschema.TrackLog, futureLogVersion, futureLogName, true)
		closeMainPool(t)

		bootAsSlave(t)
		if err := InitDB(); err != nil {
			t.Fatalf("库里多出声明为 rollback_safe 的版本时从节点的启动被拒绝: %v", err)
		}
		closeMainPool(t)

		// 主节点同样可以启动：执行器核对版本行时对多出的 rollback_safe 版本同样放行。
		storetest.RunAsMaster(t)
		if err := InitDB(); err != nil {
			t.Fatalf("库里多出声明为 rollback_safe 的版本时主节点的启动被拒绝: %v", err)
		}
		for track, extra := range map[dbschema.Track]struct {
			version int
			name    string
		}{
			dbschema.TrackMain: {futureVersion, futureVersionName},
			dbschema.TrackLog:  {futureLogVersion, futureLogName},
		} {
			rows, exists, err := dbschema.ReadApplied(context.Background(), dbstore.DB, track)
			if err != nil || !exists {
				t.Fatalf("读取 %s 轨道的版本行失败: %v（版本表存在：%v）", track, err, exists)
			}
			if len(rows) == 0 || rows[len(rows)-1].Version != extra.version || rows[len(rows)-1].Name != extra.name || !rows[len(rows)-1].RollbackSafe {
				t.Errorf("%s 轨道最后一行版本记录 = %v, want 多出的版本 %d（%s）原样留在库里", track, rows[len(rows)-1], extra.version, extra.name)
			}
		}
	})

	for _, tc := range []struct {
		track   dbschema.Track
		version int
		name    string
	}{
		{dbschema.TrackMain, futureVersion, futureVersionName},
		{dbschema.TrackLog, futureLogVersion, futureLogName},
	} {
		t.Run(string(tc.track)+" 轨道多出没有声明为 rollback_safe 的版本", func(t *testing.T) {
			target := storetest.Boot(t)
			bootAsMaster(t)
			handle := openBootHandle(t, target)
			insertAppliedVersionRow(t, handle.DB, handle.Kind(), tc.track, tc.version, tc.name, false)
			closeMainPool(t)
			bootAsSlave(t)

			err := InitDB()

			if !errors.Is(err, dbschema.ErrUnknownVersion) {
				t.Fatalf("库里多出没有声明为 rollback_safe 的版本时从节点启动返回 %v, want 包装 dbschema.ErrUnknownVersion 的错误", err)
			}
			requireErrorContains(t, err, "从节点核对版本未通过", string(tc.track)+" 轨道",
				fmt.Sprintf("版本 %d（%s）", tc.version, tc.name), "没有声明为 rollback_safe")
		})
	}
}

// TestLiveInitDBAsSlaveRejectsRenamedVersion 是版本号相同而名称不同：库里某个数据版本的名称被改成程序里没有的
// 名称，从节点拒绝启动，错误里写明这个版本在库里与在程序里的名称。两条轨道各验证一次。
func TestLiveInitDBAsSlaveRejectsRenamedVersion(t *testing.T) {
	for _, version := range []dbschema.GoVersion{
		{Track: dbschema.TrackMain, Number: 3, Name: "normalize_emails"},
		{Track: dbschema.TrackLog, Number: 4, Name: "log_platforms"},
	} {
		t.Run(string(version.Track)+" 轨道", func(t *testing.T) {
			target := storetest.Boot(t)
			bootAsMaster(t)
			handle := openBootHandle(t, target)
			result := handle.Exec("UPDATE ? SET ? = ? WHERE ? = ? AND ? = ?",
				clause.Table{Name: dbschema.MigrationsTable}, clause.Column{Name: "name"}, renamedVersionName,
				clause.Column{Name: "track"}, string(version.Track), clause.Column{Name: "version"}, version.Number)
			if result.Error != nil || result.RowsAffected != 1 {
				t.Fatalf("改写 %s 轨道版本 %d 的名称失败: %v（改动了 %d 行）", version.Track, version.Number, result.Error, result.RowsAffected)
			}
			closeMainPool(t)
			bootAsSlave(t)

			err := InitDB()

			if !errors.Is(err, dbschema.ErrNameMismatch) {
				t.Fatalf("版本号相同而名称不同时从节点启动返回 %v, want 包装 dbschema.ErrNameMismatch 的错误", err)
			}
			requireErrorContains(t, err, "从节点核对版本未通过", string(version.Track)+" 轨道",
				fmt.Sprintf("版本 %d 在库里是 %s，在程序里是 %s", version.Number, renamedVersionName, version.Name))
		})
	}
}

// TestLiveInitDBAsSlavePassesOnUpgradedLegacyDatabase 是存量库（不带版本表）经主节点打基线并迁移完成之后，从节点
// 的比对通过：版本表里的基线行不参与比较。日志库独立部署时日志库轨道同样通过。
func TestLiveInitDBAsSlavePassesOnUpgradedLegacyDatabase(t *testing.T) {
	t.Run("日志库与主库同库", func(t *testing.T) {
		openLegacyStartupDB(t)
		closeMainPool(t)
		trace := traceStartup(t)
		bootAsMaster(t)
		kind := dbstore.DB.Kind()
		// 打基线：两条轨道都留下版本 0 的基线行，之后才是升级之后的版本行。
		assertVersionRows(t, dbstore.DB, dbschema.TrackMain, kind, legacyRows(dbschema.TrackMain))
		assertVersionRows(t, dbstore.DB, dbschema.TrackLog, kind, legacyRows(dbschema.TrackLog))
		closeMainPool(t)
		bootAsSlave(t)
		if err := InitDB(); err != nil {
			t.Fatalf("存量库升级完成之后从节点的启动被拒绝: %v", err)
		}
		if countLines(trace.sysLines(), "判定为存量库") != 2 {
			t.Errorf("主节点启动时应把两条轨道都判定为存量库，系统日志：%q", trace.sysLines())
		}
	})

	t.Run("日志库独立部署", func(t *testing.T) {
		logTarget, ok := storetest.PickLogPeer(t)
		if !ok {
			t.Skip("独立部署的日志库需要另一种数据库可用")
		}
		// 日志库独立部署的存量库：主库是旧版本程序建出的库，日志库只有旧版本程序建出的 logs 表。LOG_SQL_DSN 在
		// openLegacyStartupDB 之后写入：它里面的 storetest.Boot 把 LOG_SQL_DSN 置空。
		openLegacyStartupDB(t)
		logTarget.Apply(t, "LOG_SQL_DSN")
		logHandle, _, ok := openLogPeerHandle(t)
		if !ok {
			t.Skip("没有其它种类的数据库可以充当独立部署的日志库")
		}
		if err := logHandle.DB.AutoMigrate(frozenmodels.LogModels()...); err != nil {
			t.Fatalf("按冻结结构建出旧日志库的 logs 表失败: %v", err)
		}
		closeMainPool(t)
		bootAsMaster(t)
		if err := InitLogDB(); err != nil {
			t.Fatalf("日志库独立部署时主节点对日志库轨道的启动失败: %v", err)
		}
		assertVersionRows(t, dbstore.DB, dbschema.TrackMain, dbstore.DB.Kind(), legacyRows(dbschema.TrackMain))
		assertVersionRows(t, dbstore.LOG_DB, dbschema.TrackLog, dbstore.LOG_DB.Kind(), legacyRows(dbschema.TrackLog))
		closeMainPool(t)
		closeLogPool(t)

		bootAsSlave(t)
		if err := InitDB(); err != nil {
			t.Fatalf("存量主库升级完成之后从节点的 InitDB 被拒绝: %v", err)
		}
		if err := InitLogDB(); err != nil {
			t.Fatalf("存量日志库升级完成之后从节点的 InitLogDB 被拒绝: %v", err)
		}
	})
}

// TestLiveInitDBAsSlaveWaitsForRemainingVersions 是主节点迁移到一半时的库：基线行与前面的版本的行已经写入，
// 后面的版本还没有。从节点等到上限之后拒绝启动，错误里写明缺少的版本；主节点完成剩下的版本之后从节点通过。
func TestLiveInitDBAsSlaveWaitsForRemainingVersions(t *testing.T) {
	target := storetest.Boot(t)
	bootAsMaster(t)
	handle := openBootHandle(t, target)
	kind := handle.Kind()
	deleteVersionRow(t, handle.DB, dbschema.TrackMain, 5)
	deleteVersionRow(t, handle.DB, dbschema.TrackMain, 6)
	deleteVersionRow(t, handle.DB, dbschema.TrackLog, 5)
	closeMainPool(t)
	shortenReplicaWait(t, 300*time.Millisecond, 20*time.Millisecond)
	bootAsSlave(t)
	trace := traceStartup(t)

	err := InitDB()

	requireErrorContains(t, err, "从节点核对版本未通过：已等待",
		"main 轨道的版本 5（remove_chat_playground_data）、6（remove_multimodal_text_mode）",
		"log 轨道的版本 5（log_channel_names）")
	if strings.Contains(err.Error(), "版本 3") || strings.Contains(err.Error(), "版本 4") {
		t.Errorf("错误里只应写明缺少的版本，得到 %q", err)
	}
	// 等待期间每次重读版本行都记一条日志，日志里写明缺少的版本。
	waiting := countLines(trace.sysLines(), "从节点等待主节点完成迁移：库里缺少 main 轨道的版本 5（remove_chat_playground_data）、6（remove_multimodal_text_mode）"+
		"与 log 轨道的版本 5（log_channel_names）")
	if waiting == 0 {
		t.Errorf("从节点等待期间应记下写明缺少的版本的日志，系统日志：%q", trace.sysLines())
	}
	if waiting != countLines(trace.sysLines(), "从节点等待主节点完成迁移") {
		t.Errorf("从节点等待期间的日志里有的没有写明缺少的版本，系统日志：%q", trace.sysLines())
	}
	closeMainPool(t)

	bootAsMaster(t)
	if err := InitDB(); err != nil {
		t.Fatalf("主节点完成剩下的版本失败: %v", err)
	}
	assertVersionRows(t, dbstore.DB, dbschema.TrackMain, kind, freshRows(dbschema.TrackMain))
	assertVersionRows(t, dbstore.DB, dbschema.TrackLog, kind, freshRows(dbschema.TrackLog))
	closeMainPool(t)
	bootAsSlave(t)
	if err := InitDB(); err != nil {
		t.Fatalf("主节点完成剩下的版本之后从节点的启动被拒绝: %v", err)
	}
}

// TestLiveInitDBAsSlaveWaitsForRunningVersion 是主节点在执行不向后兼容的结构版本时中途退出的库（MySQL 与达梦）：库里有
// 这个版本状态为 running 的版本行。从节点把它按缺少处理，等到上限之后拒绝启动，错误里写明这个版本；主节点重新启动、
// 把这个版本执行完之后，从节点的核对通过。
func TestLiveInitDBAsSlaveWaitsForRunningVersion(t *testing.T) {
	if kind := storetest.Current(t).Kind; kind != dialect.MySQL && kind != dialect.Dameng {
		t.Skip("只有 MySQL 与达梦上结构版本的语句逐条生效，不向后兼容的版本执行到一半时退出才留下 running 的版本行")
	}
	target := storetest.Boot(t)
	useStartupScripts(t, startupScriptsWithUnsafeProbe)
	point := scriptPoint{track: dbschema.TrackMain, version: unsafeProbeVersionNumber, index: 1}
	assertExitedAfter(t, startBootChild(t, target, bootChildOptions{exitAfter: &point, scripts: bootScriptsUnsafeProbe}), point)
	handle := openBootHandle(t, target)
	kind := handle.Kind()
	assertVersionRows(t, handle, dbschema.TrackMain, kind, unsafeProbeScriptsRows(unsafeProbeRunningRow))

	shortenReplicaWait(t, 300*time.Millisecond, 20*time.Millisecond)
	bootAsSlave(t)
	trace := traceStartup(t)

	err := InitDB()

	running := fmt.Sprintf("main 轨道的版本 %d（%s）", unsafeProbeVersionNumber, unsafeProbeVersionName)
	requireErrorContains(t, err, "从节点核对版本未通过：已等待", running)
	if countLines(trace.sysLines(), "从节点等待主节点完成迁移") == 0 {
		t.Errorf("从节点等待期间应记下写明缺少的版本的日志，系统日志：%q", trace.sysLines())
	}
	closeMainPool(t)

	useStartupScripts(t, startupScriptsWithUnsafeProbe)
	bootAsMaster(t)
	if err := InitDB(); err != nil {
		t.Fatalf("主节点把执行到一半的版本执行完失败: %v", err)
	}
	assertVersionRows(t, dbstore.DB, dbschema.TrackMain, kind, unsafeProbeScriptsRows(unsafeProbeRow))
	closeMainPool(t)

	bootAsSlave(t)
	if err := InitDB(); err != nil {
		t.Fatalf("主节点完成之后从节点的启动被拒绝: %v", err)
	}
}
