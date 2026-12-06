package usedatastore_test

import (
	"testing"

	dbstore "github.com/NookMux/NookMux/internal/store/db"
	"github.com/NookMux/NookMux/internal/store/storetest"
	usedatastore "github.com/NookMux/NookMux/internal/store/usedata"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm/clause"
)

// quotaUserIds 返回库里全部 quota_data 聚合行的 user_id，按 user_id 升序。开区间用例里
// 每个用户只有一行聚合数据，留下的行据此核对。
func quotaUserIds(t *testing.T) []int {
	t.Helper()
	var ids []int
	require.NoError(t, dbstore.DB.Table("quota_data").Order(clause.OrderByColumn{Column: clause.Column{Name: "user_id"}}).Pluck("user_id", &ids).Error)
	return ids
}

// userIdsBetween 返回 [first, last] 内逐个递增的用户 ID。
func userIdsBetween(first, last int) []int {
	ids := make([]int, 0, last-first+1)
	for id := first; id <= last; id++ {
		ids = append(ids, id)
	}
	return ids
}

// TestLiveDeleteQuotaDataInRangeHonorsOpenBounds 验证 quota_data 的区间清理按开区间理解取值
// 为 0 的端点：只给出下界时不限上界，只给出上界时不限下界，两端都给出时只删区间内的聚合行；
// 两端都不给出时没有删除范围，返回 dbstore.ErrMissingWhereClause，并且不发出任何删除语句。
func TestLiveDeleteQuotaDataInRangeHonorsOpenBounds(t *testing.T) {
	const (
		size     = 10
		rangeEnd = quotaRangeStart + size - 1
	)
	before := userIdsBetween(1, size)
	inside := userIdsBetween(size+1, 2*size)
	after := userIdsBetween(2*size+1, 3*size)

	cases := []struct {
		name           string
		start          int64
		end            int64
		wantDeleted    int64
		wantRemaining  []int
		wantMissingKey bool
	}{
		{name: "只有下界", start: quotaRangeStart, end: 0, wantDeleted: 20, wantRemaining: before},
		{name: "只有上界", start: 0, end: rangeEnd, wantDeleted: 20, wantRemaining: after},
		{name: "两端都有", start: quotaRangeStart, end: rangeEnd, wantDeleted: 10, wantRemaining: append(append([]int{}, before...), after...)},
		{name: "两端都没有", start: 0, end: 0, wantRemaining: append(append(append([]int{}, before...), inside...), after...), wantMissingKey: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			bootQuotaDataStore(t)
			// 三段聚合行的时间依次是区间之前、区间之内、区间之后，用户 ID 依次是 1 起、11 起、21 起。
			storetest.InsertRows(t, dbstore.DB, &usedatastore.QuotaData{}, quotaDataRows(1, quotaRangeStart-size, size))
			storetest.InsertRows(t, dbstore.DB, &usedatastore.QuotaData{}, quotaDataRows(size+1, quotaRangeStart, size))
			storetest.InsertRows(t, dbstore.DB, &usedatastore.QuotaData{}, quotaDataRows(2*size+1, rangeEnd+1, size))
			rows := storetest.RecordStatementRows(t, dbstore.DB, "quota_data")

			deleted, err := usedatastore.DeleteQuotaDataInRange(t.Context(), tc.start, tc.end, quotaBatchSize)
			if tc.wantMissingKey {
				require.ErrorIs(t, err, dbstore.ErrMissingWhereClause, "两端都不给出时必须拒绝没有范围的删除")
			} else {
				require.NoError(t, err)
			}
			assert.Equal(t, tc.wantDeleted, deleted, "删除的聚合行数")
			assert.Equal(t, tc.wantRemaining, quotaUserIds(t), "留下的聚合行")
			if tc.wantMissingKey {
				assert.Empty(t, rows.Take(), "没有删除范围时不发出任何删除语句")
			}
		})
	}
}
