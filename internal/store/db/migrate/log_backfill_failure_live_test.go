package dbmigrate

import (
	"context"
	"errors"
	"strconv"
	"testing"

	dbstore "github.com/NookMux/NookMux/internal/store/db"
	dbschema "github.com/NookMux/NookMux/internal/store/db/schema"
	"github.com/NookMux/NookMux/internal/store/dialect"
	"github.com/NookMux/NookMux/internal/store/storetest"
	"gorm.io/gorm/clause"
)

// 本文件在真实库上验证日志库轨道的数据版本（三个日志回填）出错即停，共用 log_backfill_failure_test.go 的故障
// 注入、准备与断言：
//   - 日志库与主库同库的存量库：三个回填随日志库轨道在主节点启动的一次迁移里执行，写入失败时启动把错误返回
//     给启动流程；
//   - 日志库独立部署：主节点对日志库执行日志库轨道，三个回填按顺序执行，数据版本按批提交，中间一个写入失败
//     即停，排在它前面的版本已经提交（日志库是 SQLite 时整个迁移回滚）。

// TestLiveStartupStopsWhenLogBackfillWriteFails 日志库与主库同库的存量库里有一条客户端请求头还在 Other JSON 里的
// 历史日志。数据版本 log_client_headers 写回失败时启动返回带着出错的迁移与日志主键的错误，历史日志原样不动，
// 也不输出 SysError；出错的数据版本不留版本行，排在它后面的日志库轨道的数据版本不执行：SQLite 上整个迁移
// 回滚，库里没有版本表；其余数据库上主库轨道已经完成，日志库轨道只有基线行、版本 1 的行与对账迁移的行。
// 排除故障后重新启动，迁移走完，三个日志回填全部完成。
func TestLiveStartupStopsWhenLogBackfillWriteFails(t *testing.T) {
	handle := openLegacyStartupDB(t)
	logID := seedLegacyHeaderLog(t, handle)
	errorLog := captureMigrateSysError(t)
	injected := errors.New("live test: 日志回填写入被拒绝")
	stop := failUpdatesOfTable(t, handle, "logs", injected)

	err := runStartupMigration()

	if !errors.Is(err, injected) {
		t.Fatalf("回填写入失败时启动返回 %v, want 包装 %v 的错误", err, injected)
	}
	requireErrorContains(t, err, "backfillLogClientHeaderColumns", "update id="+strconv.Itoa(logID))
	assertHeaderLogUntouched(t, handle, logID)
	kind := dbstore.DB.Kind()
	if kind == dialect.SQLite {
		assertNoVersionTable(t, dbstore.DB, dbschema.TrackMain)
	} else {
		assertVersionRows(t, dbstore.DB, dbschema.TrackMain, kind, legacyRows(dbschema.TrackMain))
		assertVersionRows(t, dbstore.DB, dbschema.TrackLog, kind, []wantApplied{baselineVersionRow, initVersionRow, reconcileRow})
	}
	assertNoSysError(t, errorLog)

	stop()
	if err := runStartupMigration(); err != nil {
		t.Fatalf("排除故障后启动失败: %v", err)
	}
	assertHeaderLogBackfilled(t, handle, logID)
	requireStartupCompleted(t)
	assertNoSysError(t, errorLog)
}

// deleteLogDataVersionRows 删掉日志库轨道上数据版本的行（版本 3 起的全部版本），让它们在下次迁移时重新执行。
func deleteLogDataVersionRows(t *testing.T) {
	t.Helper()

	if err := dbstore.LOG_DB.Exec("DELETE FROM ? WHERE ? = ? AND ? >= 3", clause.Table{Name: dbschema.MigrationsTable}, clause.Column{Name: "track"}, string(dbschema.TrackLog), clause.Column{Name: "version"}).Error; err != nil {
		t.Fatalf("删除日志库轨道上数据版本的行失败: %v", err)
	}
}

// TestLiveLogTrackStopsAtFirstErrorOnIndependentLogDB 日志库独立部署：日志库轨道上三个回填按顺序执行，数据版本
// 按批提交。客户端平台的写入失败时返回带着出错的迁移与平台名的错误，这一步与排在它后面的渠道名快照都不留
// 版本行，渠道名快照没有被处理；排在它前面的客户端请求头回填已经提交并留下版本行（日志库是 SQLite 时整个
// 迁移回滚，库里留着版本 1 与版本 2 的行）。排除故障后重新执行，日志库轨道的版本行补齐。
func TestLiveLogTrackStopsAtFirstErrorOnIndependentLogDB(t *testing.T) {
	storetest.Boot(t)
	logTarget, ok := storetest.PickLogPeer(t)
	if !ok {
		t.Skip("没有其它种类的数据库可以充当独立部署的日志库")
	}
	logTarget.Apply(t, "LOG_SQL_DSN")
	storetest.RunAsMaster(t)
	clearLogDB(t)

	if err := InitDB(); err != nil {
		t.Fatalf("InitDB 失败: %v", err)
	}
	if err := InitLogDB(); err != nil {
		t.Fatalf("InitLogDB 失败: %v", err)
	}
	// 空库上的那一次启动已经执行过三个回填：删掉它们的版本行，让三步在写入数据之后重新执行。
	deleteLogDataVersionRows(t)
	channelID := seedBackfillChannel(t, dbstore.DB.DB, "主渠道")
	logHandle := dbstore.LOG_DB
	legacyID := seedLegacyHeaderLog(t, logHandle.DB)
	for _, createdAt := range []int64{1793160001, 1793160002} {
		seedChannelNameLog(t, logHandle.DB, channelID, createdAt)
	}

	errorLog := captureMigrateSysError(t)
	injected := errors.New("live test: 客户端平台的写入被拒绝")
	stop := failPlatformUpdates(t, logHandle.DB, injected)

	err := migrateStartupLog(context.Background())

	if !errors.Is(err, injected) {
		t.Fatalf("平台写入失败时 migrateStartupLog 返回 %v, want 包装 %v 的错误", err, injected)
	}
	requireErrorContains(t, err, "backfillLogPlatforms")
	if got := countChannelNameSnapshots(t, logHandle.DB, channelID, ""); got != 2 {
		t.Errorf("渠道名快照为空的日志 = %d 条, want 2（渠道名回填尚未执行）", got)
	}
	// 日志库是全新安装的库，没有基线行：版本 1 与版本 2 的行一直在，数据版本的行从版本 3 起。
	kind := logHandle.Kind()
	if kind == dialect.SQLite {
		assertVersionRows(t, logHandle, dbschema.TrackLog, kind, []wantApplied{initVersionRow, reconcileRow})
		assertHeaderLogUntouched(t, logHandle.DB, legacyID)
	} else {
		assertVersionRows(t, logHandle, dbschema.TrackLog, kind, []wantApplied{initVersionRow, reconcileRow,
			{version: 3, name: "log_client_headers"}})
		// 客户端请求头回填已经提交：三个请求头写进了专用列；客户端平台是出错的那一步，platform 仍为空。
		if row := loadLogBackfillColumns(t, logHandle.DB, legacyID); row.Ua != "claude-cli/2.1.0 (external, cli)" || row.Platform != "" {
			t.Errorf("出错之后历史日志 = ua=%q platform=%q, want 请求头已回填、platform 仍为空", row.Ua, row.Platform)
		}
	}
	assertNoSysError(t, errorLog)

	stop()
	if err := migrateStartupLog(context.Background()); err != nil {
		t.Fatalf("排除故障后 migrateStartupLog 失败: %v", err)
	}
	assertHeaderLogBackfilled(t, logHandle.DB, legacyID)
	if got := countChannelNameSnapshots(t, logHandle.DB, channelID, "主渠道"); got != 2 {
		t.Errorf("渠道名快照为「主渠道」的日志 = %d 条, want 2", got)
	}
	assertVersionRows(t, logHandle, dbschema.TrackLog, kind, freshRows(dbschema.TrackLog))
	assertNoSysError(t, errorLog)
}
