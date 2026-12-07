package auditstore_test

import (
	"fmt"
	"testing"

	auditstore "github.com/NookMux/NookMux/internal/store/audit"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	dbmigrate "github.com/NookMux/NookMux/internal/store/db/migrate"
	"github.com/NookMux/NookMux/internal/store/storetest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm/clause"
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
	require.NoError(t, dbstore.DB.Model(&auditstore.AuditLog{}).Order(clause.OrderByColumn{Column: clause.Column{Name: "created_at"}}).Pluck("created_at", &times).Error)
	return times
}

// TestLiveDeleteAuditLogsInRangeDeletesInBoundedBatches 验证审计日志的区间清理按主键
// 分批进行：每条语句最多删除一批，区间内的审计日志全部删除，区间外的原样保留；
// 没有给出区间时不删除任何日志。
func TestLiveDeleteAuditLogsInRangeDeletesInBoundedBatches(t *testing.T) {
	bootAuditStore(t)

	storetest.InsertRows(t, dbstore.DB, &auditstore.AuditLog{}, auditRows(auditRangeStart-25, 25))
	storetest.InsertRows(t, dbstore.DB, &auditstore.AuditLog{}, auditRows(auditRangeStart, 250))
	storetest.InsertRows(t, dbstore.DB, &auditstore.AuditLog{}, auditRows(auditRangeEnd+1, 25))

	rows := storetest.RecordStatementRows(t, dbstore.DB, "audit_logs")

	deleted, err := auditstore.DeleteAuditLogsInRange(auditRangeStart, auditRangeEnd)
	require.NoError(t, err)
	assert.Equal(t, int64(250), deleted)
	assert.Equal(t, []int64{100, 100, 50}, rows.Take(), "每条语句最多删除一批审计日志")
	want := append(timeRange(auditRangeStart-25, auditRangeStart-1), timeRange(auditRangeEnd+1, auditRangeEnd+25)...)
	assert.Equal(t, want, remainingAuditTimes(t), "区间外的审计日志必须原样保留")

	_, err = auditstore.DeleteAuditLogsInRange(0, 0)
	require.ErrorIs(t, err, dbstore.ErrMissingWhereClause, "没有给出区间时不删除任何审计日志")
	assert.Empty(t, rows.Take())

	// DeleteOldAuditLogs 走同一区间入口：截止时刻之前的审计日志分批删完。
	deleted, err = auditstore.DeleteOldAuditLogs(auditRangeEnd + 25)
	require.NoError(t, err)
	assert.Equal(t, int64(50), deleted)
	assert.Equal(t, []int64{50}, rows.Take())
	assert.Empty(t, remainingAuditTimes(t))
}
