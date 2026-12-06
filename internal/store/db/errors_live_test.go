package dbstore_test

import (
	"errors"
	"fmt"
	"testing"

	dbstore "github.com/NookMux/NookMux/internal/store/db"
	optionstore "github.com/NookMux/NookMux/internal/store/option"
	perfmetricsstore "github.com/NookMux/NookMux/internal/store/perfmetrics"
	ticketstore "github.com/NookMux/NookMux/internal/store/ticket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm/clause"
)

// TestLiveIsUniqueViolation 在当前库上真实制造唯一键冲突、主键冲突与其它错误，验证
// IsUniqueViolation 的判定：两种冲突为真（被包裹后同样为真），非空约束冲突、表不存在、
// 普通错误与空错误为假。
func TestLiveIsUniqueViolation(t *testing.T) {
	bootBatchDeleteStore(t)

	metrics := func() *dbstore.Handle { return dbstore.DB.Model(&perfmetricsstore.PerfMetric{}) }
	insertBucket := func(row map[string]any) error { return metrics().Create(row).Error }

	// 唯一键 uk_perf_model_group_bucket：同一 (model_name, group, bucket_start) 写第二次。
	const model = "live-unique"
	require.NoError(t, insertBucket(map[string]any{"model_name": model, "group": "live", "bucket_start": 1}))
	uniqueErr := insertBucket(map[string]any{"model_name": model, "group": "live", "bucket_start": 1})
	require.Error(t, uniqueErr, "重复的唯一键必须被数据库拒绝")
	assert.True(t, dbstore.IsUniqueViolation(uniqueErr), "唯一键冲突应判定为真: (%T) %v", uniqueErr, uniqueErr)
	assert.True(t, dbstore.IsUniqueViolation(fmt.Errorf("写入指标桶失败: %w", uniqueErr)), "被包裹的唯一键冲突应判定为真")

	// 主键：options 的主键是字符串列，各库都允许显式写入，用重复的主键制造冲突
	// （perf_metrics 的主键是自增列，达梦不允许给自增列显式赋值）。
	const optionKey = "live-unique-pk"
	insertOption := func(value string) error {
		return dbstore.DB.Model(&optionstore.Option{}).Create(map[string]any{"key": optionKey, "value": value}).Error
	}
	require.NoError(t, insertOption("first"))
	primaryKeyErr := insertOption("second")
	require.Error(t, primaryKeyErr, "重复的主键必须被数据库拒绝")
	assert.True(t, dbstore.IsUniqueViolation(primaryKeyErr), "主键冲突应判定为真: (%T) %v", primaryKeyErr, primaryKeyErr)

	// 其它错误：非空列写入 NULL、访问不存在的表。
	notNullErr := dbstore.DB.Model(&ticketstore.Ticket{}).Create(map[string]any{
		"user_id": 1, "title": nil, "type": ticketstore.TicketTypeQuestion, "status": ticketstore.TicketStatusPending, "created_at": 1, "updated_at": 1,
	}).Error
	require.Error(t, notNullErr, "非空列写入 NULL 必须被数据库拒绝")
	assert.False(t, dbstore.IsUniqueViolation(notNullErr), "非空约束冲突不应判定为唯一键冲突: (%T) %v", notNullErr, notNullErr)

	missingTableErr := dbstore.DB.Exec("SELECT * FROM ?", clause.Table{Name: "live_test_no_such_table"}).Error
	require.Error(t, missingTableErr, "访问不存在的表必须报错")
	assert.False(t, dbstore.IsUniqueViolation(missingTableErr), "表不存在不应判定为唯一键冲突: (%T) %v", missingTableErr, missingTableErr)

	assert.False(t, dbstore.IsUniqueViolation(errors.New("boom")), "普通错误不应判定为唯一键冲突")
	assert.False(t, dbstore.IsUniqueViolation(nil), "空错误不应判定为唯一键冲突")
}

// TestLiveIsUniqueViolationIgnoresCheckConstraint 检查约束被违反不是唯一键冲突：各库都对
// 违反 CHECK 的写入报错，这个错误不得被当成唯一键冲突。
func TestLiveIsUniqueViolationIgnoresCheckConstraint(t *testing.T) {
	bootBatchDeleteStore(t)

	const table = "live_test_unique_violation_check"
	require.NoError(t, dbstore.DB.Exec("CREATE TABLE ? (? INTEGER CHECK (? > 0))", clause.Table{Name: table}, clause.Column{Name: "v"}, clause.Column{Name: "v"}).Error)
	t.Cleanup(func() { _ = dbstore.DB.Exec("DROP TABLE ?", clause.Table{Name: table}).Error })

	require.NoError(t, dbstore.DB.Exec("INSERT INTO ? (?) VALUES (1)", clause.Table{Name: table}, clause.Column{Name: "v"}).Error)
	checkErr := dbstore.DB.Exec("INSERT INTO ? (?) VALUES (-1)", clause.Table{Name: table}, clause.Column{Name: "v"}).Error
	require.Error(t, checkErr, "违反检查约束的写入必须被数据库拒绝")
	assert.False(t, dbstore.IsUniqueViolation(checkErr), "检查约束冲突不应判定为唯一键冲突: (%T) %v", checkErr, checkErr)
}
