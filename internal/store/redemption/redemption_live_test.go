package redemptionstore_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/NookMux/NookMux/internal/common"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	dbmigrate "github.com/NookMux/NookMux/internal/store/db/migrate"
	redemptionstore "github.com/NookMux/NookMux/internal/store/redemption"
	"github.com/NookMux/NookMux/internal/store/storetest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm/clause"
)

// redemptionBatchSize 是清理失效兑换码时每条语句删除的行数上限。
const redemptionBatchSize = 100

// bootRedemptionStore 让本测试面对一个迁移完成的空库。
func bootRedemptionStore(t *testing.T) {
	t.Helper()
	storetest.Boot(t)
	storetest.RunAsMaster(t)
	if err := dbmigrate.InitDB(); err != nil {
		t.Fatalf("InitDB 失败: %v", err)
	}
}

// redemptionRows 返回 count 条兑换码：key 是 32 位的序号，从 firstSeq 起依次递增；
// status、expiredTime 与 deletedAt 决定这批兑换码是否有效、是否已被软删除。
func redemptionRows(firstSeq int, count, status int, expiredTime int64, deletedAt *time.Time) []map[string]any {
	rows := make([]map[string]any, 0, count)
	for i := 0; i < count; i++ {
		row := map[string]any{
			"user_id":      1,
			"key":          fmt.Sprintf("%032d", firstSeq+i),
			"status":       status,
			"name":         "live",
			"quota":        100,
			"created_time": 1_700_000_000,
			"expired_time": expiredTime,
		}
		if deletedAt != nil {
			row["deleted_at"] = *deletedAt
		}
		rows = append(rows, row)
	}
	return rows
}

// remainingRedemptionStatuses 返回未被软删除的兑换码状态，按 id 升序。
func remainingRedemptionStatuses(t *testing.T) []int {
	t.Helper()
	var statuses []int
	require.NoError(t, dbstore.DB.Model(&redemptionstore.Redemption{}).Order(clause.OrderByColumn{Column: clause.Column{Name: "id"}}).Pluck("status", &statuses).Error)
	return statuses
}

// TestLiveDeleteInvalidRedemptionsSoftDeletesInBoundedBatches 验证失效兑换码的清理
// 分批软删除：每条语句最多动 redemptionBatchSize 行；有效兑换码与已软删除的行不受影响。
func TestLiveDeleteInvalidRedemptionsSoftDeletesInBoundedBatches(t *testing.T) {
	bootRedemptionStore(t)

	now := time.Now().Unix()
	deletedAt := time.Now().Add(-time.Minute)
	// 序号区间依次是 1–100、101–200、201–250、251–265、266–275、276–300，互不重叠。
	storetest.InsertRows(t, dbstore.DB, &redemptionstore.Redemption{}, redemptionRows(1, 100, common.RedemptionCodeStatusUsed, 0, nil))
	storetest.InsertRows(t, dbstore.DB, &redemptionstore.Redemption{}, redemptionRows(101, 100, common.RedemptionCodeStatusDisabled, 0, nil))
	storetest.InsertRows(t, dbstore.DB, &redemptionstore.Redemption{}, redemptionRows(201, 50, common.RedemptionCodeStatusEnabled, now-3600, nil))
	storetest.InsertRows(t, dbstore.DB, &redemptionstore.Redemption{}, redemptionRows(251, 15, common.RedemptionCodeStatusEnabled, 0, nil))
	storetest.InsertRows(t, dbstore.DB, &redemptionstore.Redemption{}, redemptionRows(266, 10, common.RedemptionCodeStatusEnabled, now+3600, nil))
	storetest.InsertRows(t, dbstore.DB, &redemptionstore.Redemption{}, redemptionRows(276, 25, common.RedemptionCodeStatusUsed, 0, &deletedAt))

	rows := storetest.RecordStatementRows(t, dbstore.DB, "redemptions")

	deleted, err := redemptionstore.DeleteInvalidRedemptions()
	require.NoError(t, err)
	assert.Equal(t, int64(250), deleted, "已失效且未软删除的兑换码全部删除")
	assert.Equal(t, []int64{redemptionBatchSize, redemptionBatchSize, 50}, rows.Take(), "每条语句最多软删除 redemptionBatchSize 行")

	remaining := remainingRedemptionStatuses(t)
	require.Len(t, remaining, 25, "有效的兑换码必须原样保留")
	for _, status := range remaining {
		assert.Equal(t, common.RedemptionCodeStatusEnabled, status)
	}

	var softDeleted int64
	require.NoError(t, dbstore.DB.Unscoped().Model(&redemptionstore.Redemption{}).
		Where("? IS NOT NULL", clause.Column{Name: "deleted_at"}).Count(&softDeleted).Error)
	assert.Equal(t, int64(275), softDeleted, "本次软删除 250 条，加上事先已软删除的 25 条")

	// 再次清理没有可删的行：不发出任何删除语句。
	deleted, err = redemptionstore.DeleteInvalidRedemptions()
	require.NoError(t, err)
	assert.Zero(t, deleted)
	assert.Empty(t, rows.Take())
}
