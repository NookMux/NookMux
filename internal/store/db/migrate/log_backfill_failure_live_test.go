package dbmigrate

import (
	"errors"
	"testing"

	dbstore "github.com/NookMux/NookMux/internal/store/db"
	"github.com/NookMux/NookMux/internal/store/log"
	"github.com/NookMux/NookMux/internal/store/storetest"
)

// 本文件在真实库上验证日志回填出错即停，共用 log_backfill_failure_test.go 的故障注入、准备与
// 断言：日志与主库同库时由 InitLogDB 把回填写入失败的错误返回给启动流程；日志库独立于主库
// 时三步回填按顺序执行，中间一步写入失败即停。

// TestLiveInitLogDBReturnsLogBackfillWriteError 日志与主库同库时，主节点的 InitLogDB 回填历史
// 日志。回填写入失败时它返回带着出错的迁移与日志主键的错误：三步回填都不留标记，历史日志
// 原样不动，也不输出 SysError。排除故障后再次 InitLogDB 走完全部回填。
func TestLiveInitLogDBReturnsLogBackfillWriteError(t *testing.T) {
	storetest.Boot(t)
	storetest.RunAsMaster(t)
	if err := InitDB(); err != nil {
		t.Fatalf("InitDB 失败: %v", err)
	}
	logID := seedLegacyHeaderLog(t, dbstore.DB.DB)
	errorLog := captureMigrateSysError(t)
	injected := errors.New("live test: 日志回填写入被拒绝")
	stop := failUpdatesOfTable(t, dbstore.DB.DB, "logs", injected)

	err := InitLogDB()

	if !errors.Is(err, injected) {
		t.Fatalf("回填写入失败时 InitLogDB 返回 %v, want 包装 %v 的错误", err, injected)
	}
	requireErrorContains(t, err, "backfillLogClientHeaderColumns", "update id=")
	assertHeaderLogUntouched(t, dbstore.DB.DB, logID)
	assertNoLogBackfillMarker(t, dbstore.DB.DB)
	assertNoSysError(t, errorLog)

	stop()
	if err := InitLogDB(); err != nil {
		t.Fatalf("排除故障后 InitLogDB 失败: %v", err)
	}
	assertHeaderLogBackfilled(t, dbstore.DB.DB, logID)
	for _, marker := range []string{logClientHeaderBackfillMarker, logPlatformBackfillMarker, logChannelNameBackfillMarker} {
		if !optionRowExists(t, dbstore.DB.DB, marker) {
			t.Errorf("排除故障后重跑没有留下标记 %s", marker)
		}
	}
	assertNoSysError(t, errorLog)
}

// TestLiveBackfillLogColumnsStopsAtFirstErrorOnSplitLogDB 日志库独立于主库时，三步回填按顺序
// 执行、出错即停：客户端平台的写入失败时返回带着出错的迁移与平台名的错误，这一步与排在它
// 后面的渠道名快照都不留标记，渠道名快照没有被处理；排除故障后重跑，余下的步骤完成。
func TestLiveBackfillLogColumnsStopsAtFirstErrorOnSplitLogDB(t *testing.T) {
	storetest.Boot(t)
	logTarget, ok := storetest.PickLogPeer(t)
	if !ok {
		t.Skip("没有与主库不同家族的其它数据库可用")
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
	// 空库上的那一次启动已经给三步回填落下了标记：删掉它们，让三步在写入数据之后重新执行。
	for _, marker := range []string{logClientHeaderBackfillMarker, logPlatformBackfillMarker, logChannelNameBackfillMarker} {
		removeMigrationMarker(t, marker)
	}
	channelID := seedBackfillChannel(t, dbstore.DB.DB, "主渠道")
	logHandle := dbstore.LOG_DB
	legacyID := seedLegacyHeaderLog(t, logHandle.DB)
	for _, createdAt := range []int64{1793160001, 1793160002} {
		if err := logHandle.Model(&logstore.Log{}).Create(map[string]any{
			"user_id": 1, "created_at": createdAt, "type": logstore.LogTypeConsume,
			"ua": "-", "x_title": "-", "http_referer": "-", "platform": "opencode", "channel_name": "", "other": "",
			"channel_id": channelID,
		}).Error; err != nil {
			t.Fatalf("写入待补渠道名的历史日志失败: %v", err)
		}
	}

	errorLog := captureMigrateSysError(t)
	injected := errors.New("live test: 客户端平台的写入被拒绝")
	stop := failPlatformUpdates(t, logHandle.DB, injected)

	err := backfillLogColumns()

	if !errors.Is(err, injected) {
		t.Fatalf("平台写入失败时 backfillLogColumns 返回 %v, want 包装 %v 的错误", err, injected)
	}
	requireErrorContains(t, err, "backfillLogPlatforms")
	var blankNames int64
	if err := logHandle.Model(&logstore.Log{}).Where("channel_id = ?", channelID).Where("channel_name = ?", "").Count(&blankNames).Error; err != nil {
		t.Fatalf("统计渠道名快照为空的日志失败: %v", err)
	}
	if blankNames != 2 {
		t.Errorf("渠道名快照为空的日志 = %d 条, want 2（渠道名回填尚未执行）", blankNames)
	}
	for _, marker := range []string{logPlatformBackfillMarker, logChannelNameBackfillMarker} {
		if optionRowExists(t, dbstore.DB.DB, marker) {
			t.Errorf("出错的步骤与排在它后面的步骤不应留下标记 %s", marker)
		}
	}
	assertNoSysError(t, errorLog)

	stop()
	if err := backfillLogColumns(); err != nil {
		t.Fatalf("排除故障后 backfillLogColumns 失败: %v", err)
	}
	assertHeaderLogBackfilled(t, logHandle.DB, legacyID)
	var named int64
	if err := logHandle.Model(&logstore.Log{}).Where("channel_id = ?", channelID).Where("channel_name = ?", "主渠道").Count(&named).Error; err != nil {
		t.Fatalf("统计渠道名快照已回填的日志失败: %v", err)
	}
	if named != 2 {
		t.Errorf("渠道名快照为「主渠道」的日志 = %d 条, want 2", named)
	}
	for _, marker := range []string{logClientHeaderBackfillMarker, logPlatformBackfillMarker, logChannelNameBackfillMarker} {
		if !optionRowExists(t, dbstore.DB.DB, marker) {
			t.Errorf("排除故障后重跑没有留下标记 %s", marker)
		}
	}
	assertNoSysError(t, errorLog)
}
