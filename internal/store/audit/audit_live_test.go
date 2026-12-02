package auditstore_test

import (
	"fmt"
	"sync"
	"testing"

	auditstore "github.com/NookMux/NookMux/internal/store/audit"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	dbmigrate "github.com/NookMux/NookMux/internal/store/db/migrate"
	"github.com/NookMux/NookMux/internal/store/storetest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

// auditRange 是审计日志清理用例的时间区间。
const (
	auditRangeStart = int64(1_700_000_000)
	auditRangeEnd   = auditRangeStart + 249
)

// bootAuditStore 让本测试面对一个迁移完成的空库。
func bootAuditStore(t *testing.T) {
	t.Helper()
	storetest.Boot(t)
	storetest.RunAsMaster(t)
	if err := dbmigrate.InitDB(); err != nil {
		t.Fatalf("InitDB 失败: %v", err)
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

// auditRows 返回 count 条审计日志：created_at 从 start 起每条加 1 秒。
func auditRows(start int64, count int) []map[string]any {
	rows := make([]map[string]any, 0, count)
	for i := 0; i < count; i++ {
		rows = append(rows, map[string]any{
			"created_at":  start + int64(i),
			"username":    "live",
			"ip":          "127.0.0.1",
			"module":      auditstore.AuditModuleLog,
			"action_type": auditstore.AuditActionDelete,
			"description": fmt.Sprintf("live seed %d", start+int64(i)),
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

// remainingAuditTimes 返回按时间升序排列的全部审计日志 created_at。
func remainingAuditTimes(t *testing.T) []int64 {
	t.Helper()
	var times []int64
	require.NoError(t, dbstore.DB.Model(&auditstore.AuditLog{}).Order("created_at").Pluck("created_at", &times).Error)
	return times
}

// TestLiveDeleteAuditLogsInRangeDeletesInBoundedBatches 验证审计日志的区间清理按主键
// 分批进行：每条语句最多删除一批，区间内的审计日志全部删除，区间外的原样保留；
// 没有给出区间时不删除任何日志。
func TestLiveDeleteAuditLogsInRangeDeletesInBoundedBatches(t *testing.T) {
	bootAuditStore(t)

	insertRows(t, dbstore.DB, &auditstore.AuditLog{}, auditRows(auditRangeStart-25, 25))
	insertRows(t, dbstore.DB, &auditstore.AuditLog{}, auditRows(auditRangeStart, 250))
	insertRows(t, dbstore.DB, &auditstore.AuditLog{}, auditRows(auditRangeEnd+1, 25))

	rows := recordStatementRows(t, dbstore.DB, "audit_logs")

	deleted, err := auditstore.DeleteAuditLogsInRange(auditRangeStart, auditRangeEnd)
	require.NoError(t, err)
	assert.Equal(t, int64(250), deleted)
	assert.Equal(t, []int64{100, 100, 50}, rows.take(), "每条语句最多删除一批审计日志")
	want := append(timeRange(auditRangeStart-25, auditRangeStart-1), timeRange(auditRangeEnd+1, auditRangeEnd+25)...)
	assert.Equal(t, want, remainingAuditTimes(t), "区间外的审计日志必须原样保留")

	_, err = auditstore.DeleteAuditLogsInRange(0, 0)
	require.ErrorIs(t, err, dbstore.ErrMissingWhereClause, "没有给出区间时不删除任何审计日志")
	assert.Empty(t, rows.take())

	// DeleteOldAuditLogs 走同一区间入口：截止时刻之前的审计日志分批删完。
	deleted, err = auditstore.DeleteOldAuditLogs(auditRangeEnd + 25)
	require.NoError(t, err)
	assert.Equal(t, int64(50), deleted)
	assert.Equal(t, []int64{50}, rows.take())
	assert.Empty(t, remainingAuditTimes(t))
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
