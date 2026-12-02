package logstore_test

import (
	"sync"
	"testing"

	dbstore "github.com/NookMux/NookMux/internal/store/db"
	dbmigrate "github.com/NookMux/NookMux/internal/store/db/migrate"
	logstore "github.com/NookMux/NookMux/internal/store/log"
	"github.com/NookMux/NookMux/internal/store/storetest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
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

// insertRows 把 rows 逐行以 map 行写入 model 所指的表。不用结构体 Create：GORM 会把
// 结构体里带 default 标签的零值替换成默认值，写入的数据会失真。也不走 CreateInBatches：
// 模型带默认值列、数据库支持 RETURNING 时，它把回填的主键行追加进批次切片，覆盖调用方
// 切片里下一批的数据。
func insertRows(t *testing.T, handle *dbstore.Handle, model any, rows []map[string]any) {
	t.Helper()
	for i, row := range rows {
		if err := handle.Model(model).Create(row).Error; err != nil {
			t.Fatalf("写入 %T 第 %d 行失败: %v", model, i, err)
		}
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
	require.NoError(t, dbstore.LOG_DB.Model(&logstore.Log{}).Order("created_at").Pluck("created_at", &times).Error)
	return times
}

// TestLiveDeleteLogsInRangeDeletesInBoundedBatches 验证日志的区间清理按主键分批进行：
// 每条语句最多删除 limit 条，区间内的日志全部删除，区间外的日志原样保留。
func TestLiveDeleteLogsInRangeDeletesInBoundedBatches(t *testing.T) {
	bootLogStore(t)

	insertRows(t, dbstore.LOG_DB, &logstore.Log{}, logRows(logRangeStart-25, 25))
	insertRows(t, dbstore.LOG_DB, &logstore.Log{}, logRows(logRangeStart, 250))
	insertRows(t, dbstore.LOG_DB, &logstore.Log{}, logRows(logRangeEnd+1, 25))

	rows := recordStatementRows(t, dbstore.LOG_DB, "logs")

	deleted, err := logstore.DeleteLogsInRange(t.Context(), logRangeStart, logRangeEnd, logBatchSize)
	require.NoError(t, err)
	assert.Equal(t, int64(250), deleted)
	assert.Equal(t, []int64{100, 100, 50}, rows.take(), "每条语句最多删除 logBatchSize 条")
	want := append(timeRange(logRangeStart-25, logRangeStart-1), timeRange(logRangeEnd+1, logRangeEnd+25)...)
	assert.Equal(t, want, remainingLogTimes(t), "区间外的日志必须原样保留")

	// DeleteOldLog 走同一区间入口：截止时刻之前的日志分批删完。
	deleted, err = logstore.DeleteOldLog(t.Context(), logRangeEnd+25, logBatchSize)
	require.NoError(t, err)
	assert.Equal(t, int64(50), deleted)
	assert.Equal(t, []int64{50}, rows.take())
	assert.Empty(t, remainingLogTimes(t))
}

// TestLiveDeleteLogsInRangeDefaultBatchSize limit 不大于 0 时按默认的每批 100 条删除。
func TestLiveDeleteLogsInRangeDefaultBatchSize(t *testing.T) {
	bootLogStore(t)

	for _, limit := range []int{0, -1} {
		insertRows(t, dbstore.LOG_DB, &logstore.Log{}, logRows(logRangeStart, 250))
		rows := recordStatementRows(t, dbstore.LOG_DB, "logs")

		deleted, err := logstore.DeleteLogsInRange(t.Context(), logRangeStart, logRangeEnd, limit)
		require.NoError(t, err)
		assert.Equal(t, int64(250), deleted, "limit=%d", limit)
		assert.Equal(t, []int64{100, 100, 50}, rows.take(), "limit=%d 时每条语句最多删除 100 条", limit)
		assert.Empty(t, remainingLogTimes(t))
	}
}

// statementRows 按执行顺序记录同一张表上每条 DELETE / UPDATE 语句影响的行数。
type statementRows struct {
	mu   sync.Mutex
	rows []int64
}

// take 返回到目前为止记录到的各行数，并清空记录。
func (r *statementRows) take() []int64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	rows := r.rows
	r.rows = nil
	return rows
}

// recordStatementRows 在 handle 上记录针对 table 的每条 DELETE / UPDATE 语句影响的行数，
// 供断言单条语句影响的行数不超过批大小（软删除模型的删除是一条 UPDATE）。
func recordStatementRows(t *testing.T, handle *dbstore.Handle, table string) *statementRows {
	t.Helper()
	recorded := &statementRows{}
	record := func(tx *gorm.DB) {
		if tx.Error != nil || tx.Statement.Table != table {
			return
		}
		recorded.mu.Lock()
		recorded.rows = append(recorded.rows, tx.RowsAffected)
		recorded.mu.Unlock()
	}
	const callback = "live_test:record_statement_rows"
	if err := handle.Callback().Delete().After("gorm:delete").Register(callback, record); err != nil {
		t.Fatalf("注册 DELETE 语句记录回调失败: %v", err)
	}
	if err := handle.Callback().Update().After("gorm:update").Register(callback, record); err != nil {
		t.Fatalf("注册 UPDATE 语句记录回调失败: %v", err)
	}
	return recorded
}
