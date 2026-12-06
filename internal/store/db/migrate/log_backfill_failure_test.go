package dbmigrate

import (
	"context"
	"errors"
	"fmt"
	"github.com/NookMux/NookMux/internal/common"
	"github.com/NookMux/NookMux/internal/store/channel"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	dbschema "github.com/NookMux/NookMux/internal/store/db/schema"
	"github.com/NookMux/NookMux/internal/store/dialect"
	"github.com/NookMux/NookMux/internal/store/log"
	"github.com/NookMux/NookMux/internal/store/storetest"
	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"strconv"
	"testing"
)

// 本文件验证日志库轨道的数据版本（三个日志回填）出错即停：回填的查询或写入出错时，返回带着出错的迁移、日志主键
// 的错误，不输出 SysError。
//   - 日志库与主库同库时，三个回填随日志库轨道在主节点启动的一次迁移里执行；SQLite 上迁移出错时整个迁移回滚，
//     库里没有版本表。
//   - 日志库独立部署时，主节点对日志库执行日志库轨道（migrateStartupLog），数据版本读主库的渠道清单。
//
// log_backfill_failure_live_test.go 在真实库上验证同一条路径，并共用这里的准备与断言。

// legacyHeaderLogOther 是早期日志存放在 Other JSON 里的三个客户端请求头。
const legacyHeaderLogOther = `{"ua":"claude-cli/2.1.0 (external, cli)","x_title":"LegacyTitle","http_referer":"https://legacy.test/refer","model_ratio":1.5}`

// logBackfillColumns 是日志回填写入的各列，按日志主键读回。
type logBackfillColumns struct {
	Ua          string `gorm:"column:ua"`
	XTitle      string `gorm:"column:x_title"`
	HttpReferer string `gorm:"column:http_referer"`
	Other       string `gorm:"column:other"`
	Platform    string `gorm:"column:platform"`
	ChannelName string `gorm:"column:channel_name"`
}

// seedLegacyHeaderLog 以 map 行写入一条客户端请求头还在 Other JSON 里的历史日志，返回日志主键。
func seedLegacyHeaderLog(t *testing.T, handle *gorm.DB) int {
	t.Helper()

	if err := handle.Model(&logstore.Log{}).Create(map[string]any{
		"user_id": 1, "created_at": 1793160000, "type": logstore.LogTypeConsume,
		"ua": "", "x_title": "", "http_referer": "", "platform": "", "channel_name": "",
		"other": legacyHeaderLogOther,
	}).Error; err != nil {
		t.Fatalf("写入历史日志失败: %v", err)
	}
	var ids []int
	if err := handle.Model(&logstore.Log{}).Where(clause.Eq{Column: clause.Column{Name: "other"}, Value: legacyHeaderLogOther}).Pluck("id", &ids).Error; err != nil {
		t.Fatalf("读回历史日志的主键失败: %v", err)
	}
	if len(ids) != 1 {
		t.Fatalf("带着旧请求头的历史日志有 %d 条, want 1", len(ids))
	}
	return ids[0]
}

// loadLogBackfillColumns 读回 id 这一条日志上由回填写入的各列。
func loadLogBackfillColumns(t *testing.T, handle *gorm.DB, id int) logBackfillColumns {
	t.Helper()

	var row logBackfillColumns
	if err := handle.Model(&logstore.Log{}).
		Select("ua", "x_title", "http_referer", "other", "platform", "channel_name").
		Where(clause.Eq{Column: clause.Column{Name: "id"}, Value: id}).
		Find(&row).Error; err != nil {
		t.Fatalf("读回历史日志 %d 失败: %v", id, err)
	}
	return row
}

// assertHeaderLogUntouched 断言 id 这一条历史日志还没有被回填：三个请求头仍只在 Other JSON 里，
// 平台为空。
func assertHeaderLogUntouched(t *testing.T, handle *gorm.DB, id int) {
	t.Helper()

	row := loadLogBackfillColumns(t, handle, id)
	if row.Ua != "" || row.XTitle != "" || row.HttpReferer != "" || row.Platform != "" {
		t.Errorf("没有回填时请求头与平台应为空，得到 ua=%q x_title=%q http_referer=%q platform=%q",
			row.Ua, row.XTitle, row.HttpReferer, row.Platform)
	}
	if row.Other != legacyHeaderLogOther {
		t.Errorf("没有回填时 Other JSON = %s, want 原样 %s", row.Other, legacyHeaderLogOther)
	}
}

// assertHeaderLogBackfilled 断言 id 这一条历史日志已经回填：三个请求头写入专用列并从 Other
// JSON 里移除，其余键留在 Other JSON 里，平台按请求头识别出来。
func assertHeaderLogBackfilled(t *testing.T, handle *gorm.DB, id int) {
	t.Helper()

	row := loadLogBackfillColumns(t, handle, id)
	if row.Ua != "claude-cli/2.1.0 (external, cli)" || row.XTitle != "LegacyTitle" || row.HttpReferer != "https://legacy.test/refer" {
		t.Errorf("回填后请求头 = ua=%q x_title=%q http_referer=%q", row.Ua, row.XTitle, row.HttpReferer)
	}
	if row.Other != `{"model_ratio":1.5}` {
		t.Errorf("回填后 Other JSON = %s, want 只留下 model_ratio", row.Other)
	}
	if row.Platform != "claude-code" {
		t.Errorf("回填后 platform = %q, want claude-code", row.Platform)
	}
}

// openSplitLogBackfillDB 让主库与日志库各用一个内存 SQLite 库：主库是按当前模型建好全部表的存量库，日志库
// 只有 logs 表，两个库都没有版本表。返回两个句柄，测试结束后复原并关闭。
func openSplitLogBackfillDB(t *testing.T) (main, logs *gorm.DB) {
	t.Helper()

	main = openStartupFailureTestDB(t, true)
	logs, err := gorm.Open(sqlite.Open(fmt.Sprintf("file:%s?mode=memory&cache=shared", t.Name()+"_logs")), &gorm.Config{})
	if err != nil {
		t.Fatalf("打开日志库失败: %v", err)
	}
	if err := logs.AutoMigrate(&logstore.Log{}); err != nil {
		t.Fatalf("建 logs 表失败: %v", err)
	}
	dbstore.LOG_DB = copyTestHandle(logs)
	t.Cleanup(func() {
		if sqlDB, err := logs.DB(); err == nil {
			if err := sqlDB.Close(); err != nil {
				t.Errorf("关闭日志库失败: %v", err)
			}
		}
	})
	return main, logs
}

// seedBackfillChannel 以 map 行在主库写入一个渠道，返回渠道主键。
func seedBackfillChannel(t *testing.T, main *gorm.DB, name string) int {
	t.Helper()

	if err := main.Model(&channelstore.Channel{}).Create(map[string]any{
		"type": 1, "key": "sk-" + name, "name": name, "status": common.ChannelStatusEnabled,
		"models": "gpt-4o", "group": "default", "priority": 0, "weight": 1, "base_url": "http://127.0.0.1:1",
	}).Error; err != nil {
		t.Fatalf("写入渠道 %s 失败: %v", name, err)
	}
	var ids []int
	if err := main.Model(&channelstore.Channel{}).Where(clause.Eq{Column: clause.Column{Name: "name"}, Value: name}).Pluck("id", &ids).Error; err != nil {
		t.Fatalf("读回渠道 %s 的主键失败: %v", name, err)
	}
	if len(ids) != 1 {
		t.Fatalf("名为 %s 的渠道有 %d 个, want 1", name, len(ids))
	}
	return ids[0]
}

// seedChannelNameLog 在 handle 上写入一条渠道名为快照、渠道主键为 channelID 的日志。
func seedChannelNameLog(t *testing.T, handle *gorm.DB, channelID int, createdAt int64) {
	t.Helper()

	if err := handle.Model(&logstore.Log{}).Create(map[string]any{
		"user_id": 1, "created_at": createdAt, "type": logstore.LogTypeConsume,
		"ua": "-", "x_title": "-", "http_referer": "-", "platform": "opencode", "channel_name": "", "other": "",
		"channel_id": channelID,
	}).Error; err != nil {
		t.Fatalf("写入待补渠道名的历史日志失败: %v", err)
	}
}

// countChannelNameSnapshots 统计 handle 上渠道主键为 channelID、渠道名快照为 name 的日志条数。
func countChannelNameSnapshots(t *testing.T, handle *gorm.DB, channelID int, name string) int64 {
	t.Helper()

	var count int64
	if err := handle.Model(&logstore.Log{}).Where(clause.Eq{Column: clause.Column{Name: "channel_id"}, Value: channelID}).Where(clause.Eq{Column: clause.Column{Name: "channel_name"}, Value: name}).
		Count(&count).Error; err != nil {
		t.Fatalf("统计渠道名快照为 %q 的日志失败: %v", name, err)
	}
	return count
}

// failPlatformUpdates 让 handle 上给 logs 表写 platform 列的更新语句以 injected 失败，其余更新
// 不受影响，返回解除注入的函数。
func failPlatformUpdates(t *testing.T, handle *gorm.DB, injected error) func() {
	t.Helper()

	const callback = "test:fail_platform_updates"
	if err := handle.Callback().Update().Before("gorm:update").Register(callback, func(tx *gorm.DB) {
		updates, isMap := tx.Statement.Dest.(map[string]interface{})
		_, writesPlatform := updates["platform"]
		if tx.Statement.Table == "logs" && isMap && writesPlatform {
			_ = tx.AddError(injected)
		}
	}); err != nil {
		t.Fatalf("注册更新回调失败: %v", err)
	}
	return func() {
		if err := handle.Callback().Update().Remove(callback); err != nil {
			t.Errorf("移除更新回调失败: %v", err)
		}
	}
}

// TestInitLogDBOnlyBindsHandleWhenLogDatabaseShared 日志库与主库同库时，InitLogDB 只让日志库句柄指向主库句柄：
// 不打开新的连接，不执行迁移，也不执行每次启动的处理。日志库轨道的迁移与核对都在 InitDB 里完成。
func TestInitLogDBOnlyBindsHandleWhenLogDatabaseShared(t *testing.T) {
	openStartupFailureTestDB(t, true)
	t.Setenv("LOG_SQL_DSN", "")
	var bootErr error
	statements := storetest.RecordStatements(t, func() {
		bootErr = InitLogDB()
	})

	if bootErr != nil {
		t.Fatalf("日志库与主库同库时 InitLogDB 失败: %v", bootErr)
	}

	if dbstore.LOG_DB != dbstore.DB {
		t.Fatalf("日志库与主库同库时日志库句柄应就是主库句柄，得到 %p 与 %p", dbstore.LOG_DB, dbstore.DB)
	}
	if len(statements) != 0 {
		t.Errorf("日志库与主库同库时 InitLogDB 发出了语句 %q, want 没有语句", statements)
	}
	assertNoVersionTable(t, dbstore.DB, dbschema.TrackMain)
}

// TestInitLogDBRequiresMainDatabaseWhenLogDatabaseShared 日志库与主库同库、主库连接尚未建立时，InitLogDB 返回写明
// 原因的错误：日志库句柄就是主库句柄，没有主库句柄时无从绑定。日志库句柄保持为空。
func TestInitLogDBRequiresMainDatabaseWhenLogDatabaseShared(t *testing.T) {
	openStartupFailureTestDB(t, false)
	t.Setenv("LOG_SQL_DSN", "")
	// 主节点进程 InitDB 之前的状态：主库句柄与日志库句柄都还没有打开。
	previousDB, previousLogDB := dbstore.DB, dbstore.LOG_DB
	dbstore.DB, dbstore.LOG_DB = nil, nil
	t.Cleanup(func() { dbstore.DB, dbstore.LOG_DB = previousDB, previousLogDB })

	err := InitLogDB()

	requireErrorContains(t, err, "初始化日志库失败", "主库连接尚未建立")
	if dbstore.LOG_DB != nil {
		t.Errorf("主库连接尚未建立时 InitLogDB 把日志库句柄绑成了 %p, want 保持为空", dbstore.LOG_DB)
	}
}

// TestStartupStopsWhenLogBackfillWriteFails 日志库与主库同库的存量库里有一条客户端请求头还在 Other JSON 里的历史
// 日志。数据版本 log_client_headers 写回失败时启动返回带着出错的迁移与日志主键的错误，历史日志原样不动，也不
// 输出 SysError；SQLite 上整个迁移回滚，库里没有版本表。排除故障后重新启动，迁移走完，三个日志回填全部完成。
func TestStartupStopsWhenLogBackfillWriteFails(t *testing.T) {
	handle := openStartupFailureTestDB(t, true)
	logID := seedLegacyHeaderLog(t, handle)
	errorLog := captureMigrateSysError(t)
	injected := errors.New("注入的日志回填写入失败")
	stop := failUpdatesOfTable(t, handle, "logs", injected)

	err := runStartupMigration()

	if !errors.Is(err, injected) {
		t.Fatalf("回填写入失败时启动返回 %v, want 包装 %v 的错误", err, injected)
	}
	requireErrorContains(t, err, "backfillLogClientHeaderColumns", "update id="+strconv.Itoa(logID))
	assertHeaderLogUntouched(t, handle, logID)
	assertNoVersionTable(t, dbstore.DB, dbschema.TrackMain)
	assertNoSysError(t, errorLog)

	stop()
	if err := runStartupMigration(); err != nil {
		t.Fatalf("排除故障后启动失败: %v", err)
	}
	assertHeaderLogBackfilled(t, handle, logID)
	assertVersionRows(t, copyTestHandle(handle), dbschema.TrackMain, dialect.SQLite, legacyRows(dbschema.TrackMain))
	assertVersionRows(t, copyTestHandle(handle), dbschema.TrackLog, dialect.SQLite, legacyRows(dbschema.TrackLog))
	assertNoSysError(t, errorLog)
}

// TestLogBackfillDataVersionsReturnQueryError 三个日志回填各自的查询失败时返回带着出错位置与原因的错误：客户端
// 请求头与客户端平台读日志的那一批，渠道名快照读主库的渠道清单。不输出 SysError。
func TestLogBackfillDataVersionsReturnQueryError(t *testing.T) {
	for _, tc := range []struct {
		name     string
		table    string
		mentions []string
		run      func(dbschema.Context) error
	}{
		{"客户端请求头", "logs", []string{"backfillLogClientHeaderColumns", "query batch failed"}, migrateLogClientHeaders},
		{"客户端平台", "logs", []string{"backfillLogPlatforms", "query batch failed"}, migrateLogPlatforms},
		{"渠道名快照", "channels", []string{"backfillLogChannelNames", "query channels failed"}, migrateLogChannelNames},
	} {
		t.Run(tc.name, func(t *testing.T) {
			handle := openStartupFailureTestDB(t, true)
			seedLegacyHeaderLog(t, handle)
			seedBackfillChannel(t, handle, "主渠道")
			target := copyTestHandle(handle)
			errorLog := captureMigrateSysError(t)
			injected := errors.New("注入的查询失败")
			stop := failQueriesOfTable(t, handle, tc.table, injected)

			err := tc.run(newTestContext(target, target))

			if !errors.Is(err, injected) {
				t.Fatalf("查询失败时回填返回 %v, want 包装 %v 的错误", err, injected)
			}
			requireErrorContains(t, err, tc.mentions...)
			assertNoSysError(t, errorLog)

			stop()
		})
	}
}

// TestLogTrackStopsAtFirstError 日志库独立于主库，日志库是一个只有 logs 表的存量库。主节点对日志库执行日志库
// 轨道时三个回填按顺序执行、出错即停：客户端平台的写入失败时返回带着出错的迁移与平台名的错误，渠道名快照没有
// 被处理。SQLite 上日志库轨道在一个写事务里执行，出错时整个回滚：排在它前面的客户端请求头回填做成的事不留在
// 库里，日志库没有版本表，主库不受影响。排除故障后重新执行，三个回填全部完成，日志库轨道的版本行是存量库
// 升级之后的版本行。
func TestLogTrackStopsAtFirstError(t *testing.T) {
	main, logs := openSplitLogBackfillDB(t)
	channelID := seedBackfillChannel(t, main, "主渠道")
	legacyID := seedLegacyHeaderLog(t, logs)
	for _, createdAt := range []int64{1793160001, 1793160002} {
		seedChannelNameLog(t, logs, channelID, createdAt)
	}
	errorLog := captureMigrateSysError(t)
	injected := errors.New("注入的平台写入失败")
	stop := failPlatformUpdates(t, logs, injected)

	err := migrateStartupLog(context.Background())

	if !errors.Is(err, injected) {
		t.Fatalf("平台写入失败时 migrateStartupLog 返回 %v, want 包装 %v 的错误", err, injected)
	}
	requireErrorContains(t, err, "迁移日志库失败", "backfillLogPlatforms", "claude-code")
	if got := countChannelNameSnapshots(t, logs, channelID, ""); got != 2 {
		t.Errorf("渠道名快照为空的日志 = %d 条, want 2（渠道名回填尚未执行）", got)
	}
	assertHeaderLogUntouched(t, logs, legacyID)
	assertNoVersionTable(t, dbstore.LOG_DB, dbschema.TrackLog)
	assertNoVersionTable(t, dbstore.DB, dbschema.TrackMain)
	assertNoSysError(t, errorLog)

	stop()
	if err := migrateStartupLog(context.Background()); err != nil {
		t.Fatalf("排除故障后 migrateStartupLog 失败: %v", err)
	}
	assertHeaderLogBackfilled(t, logs, legacyID)
	if got := countChannelNameSnapshots(t, logs, channelID, "主渠道"); got != 2 {
		t.Errorf("渠道名快照为「主渠道」的日志 = %d 条, want 2", got)
	}
	assertVersionRows(t, dbstore.LOG_DB, dbschema.TrackLog, dialect.SQLite, legacyRows(dbschema.TrackLog))
	assertNoVersionTable(t, dbstore.DB, dbschema.TrackMain)
	assertNoSysError(t, errorLog)
}
