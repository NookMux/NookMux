package logstore_test

import (
	"testing"

	dbstore "github.com/NookMux/NookMux/internal/store/db"
	dbmigrate "github.com/NookMux/NookMux/internal/store/db/migrate"
	logstore "github.com/NookMux/NookMux/internal/store/log"
	"github.com/NookMux/NookMux/internal/store/storetest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm/clause"
)

// logRange 是日志清理用例的时间区间；logBatchSize 是清理时每条语句删除的条数上限。
const (
	logRangeStart = int64(1_700_000_000)
	logRangeEnd   = logRangeStart + 249
	logBatchSize  = 100
)

// bootLogStore 让本测试面对一个迁移完成的空库：主库与日志库同库。
func bootLogStore(t *testing.T) {
	t.Helper()
	storetest.Boot(t)
	storetest.RunAsMaster(t)
	if err := dbmigrate.InitDB(); err != nil {
		t.Fatalf("InitDB 失败: %v", err)
	}
	if err := dbmigrate.InitLogDB(); err != nil {
		t.Fatalf("InitLogDB 失败: %v", err)
	}
}

// logRows 返回 count 条消费日志：created_at 从 start 起每条加 1 秒。
func logRows(start int64, count int) []map[string]any {
	rows := make([]map[string]any, 0, count)
	for i := 0; i < count; i++ {
		rows = append(rows, map[string]any{
			"user_id":           1,
			"username":          "live",
			"created_at":        start + int64(i),
			"type":              logstore.LogTypeConsume,
			"content":           "live seed",
			"model_name":        "live-model",
			"quota":             1,
			"prompt_tokens":     1,
			"completion_tokens": 1,
			"use_time":          1,
			"channel_id":        1,
			"token_id":          1,
		})
	}
	return rows
}

// timeRange 返回 [start, end] 内逐秒递增的时间戳。
func timeRange(start, end int64) []int64 {
	times := make([]int64, 0, end-start+1)
	for ts := start; ts <= end; ts++ {
		times = append(times, ts)
	}
	return times
}

// remainingLogTimes 返回按时间升序排列的全部日志 created_at。
func remainingLogTimes(t *testing.T) []int64 {
	t.Helper()
	var times []int64
	require.NoError(t, dbstore.LOG_DB.Model(&logstore.Log{}).Order(clause.OrderByColumn{Column: clause.Column{Name: "created_at"}}).Pluck("created_at", &times).Error)
	return times
}

// TestLiveDeleteLogsInRangeDeletesInBoundedBatches 验证日志的区间清理按主键分批进行：
// 每条语句最多删除 limit 条，区间内的日志全部删除，区间外的日志原样保留。
func TestLiveDeleteLogsInRangeDeletesInBoundedBatches(t *testing.T) {
	bootLogStore(t)

	storetest.InsertRows(t, dbstore.LOG_DB, &logstore.Log{}, logRows(logRangeStart-25, 25))
	storetest.InsertRows(t, dbstore.LOG_DB, &logstore.Log{}, logRows(logRangeStart, 250))
	storetest.InsertRows(t, dbstore.LOG_DB, &logstore.Log{}, logRows(logRangeEnd+1, 25))

	rows := storetest.RecordStatementRows(t, dbstore.LOG_DB, "logs")

	deleted, err := logstore.DeleteLogsInRange(t.Context(), logRangeStart, logRangeEnd, logBatchSize)
	require.NoError(t, err)
	assert.Equal(t, int64(250), deleted)
	assert.Equal(t, []int64{100, 100, 50}, rows.Take(), "每条语句最多删除 logBatchSize 条")
	want := append(timeRange(logRangeStart-25, logRangeStart-1), timeRange(logRangeEnd+1, logRangeEnd+25)...)
	assert.Equal(t, want, remainingLogTimes(t), "区间外的日志必须原样保留")

	// DeleteOldLog 走同一区间入口：截止时刻之前的日志分批删完。
	deleted, err = logstore.DeleteOldLog(t.Context(), logRangeEnd+25, logBatchSize)
	require.NoError(t, err)
	assert.Equal(t, int64(50), deleted)
	assert.Equal(t, []int64{50}, rows.Take())
	assert.Empty(t, remainingLogTimes(t))
}

// TestLiveDeleteLogsInRangeDefaultBatchSize limit 不大于 0 时按默认的每批 100 条删除。
func TestLiveDeleteLogsInRangeDefaultBatchSize(t *testing.T) {
	bootLogStore(t)

	for _, limit := range []int{0, -1} {
		storetest.InsertRows(t, dbstore.LOG_DB, &logstore.Log{}, logRows(logRangeStart, 250))
		rows := storetest.RecordStatementRows(t, dbstore.LOG_DB, "logs")

		deleted, err := logstore.DeleteLogsInRange(t.Context(), logRangeStart, logRangeEnd, limit)
		require.NoError(t, err)
		assert.Equal(t, int64(250), deleted, "limit=%d", limit)
		assert.Equal(t, []int64{100, 100, 50}, rows.Take(), "limit=%d 时每条语句最多删除 100 条", limit)
		assert.Empty(t, remainingLogTimes(t))
	}
}
