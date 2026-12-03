package logstore_test

import (
	"testing"

	dbstore "github.com/NookMux/NookMux/internal/store/db"
	logstore "github.com/NookMux/NookMux/internal/store/log"
	"github.com/NookMux/NookMux/internal/store/storetest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// openBoundsRange 是开区间用例的时间区间：区间之内 10 条日志，区间之前、之后各有 10 条。
const (
	openBoundsStart = int64(1_700_000_000)
	openBoundsEnd   = openBoundsStart + 9
	openBoundsSize  = 10
)

// TestLiveDeleteLogsInRangeHonorsOpenBounds 验证日志的区间清理按开区间理解取值为 0 的端点：
// 只给出下界时不限上界，只给出上界时不限下界，两端都给出时只删区间内的日志；两端都不给出
// 时没有删除范围，返回 dbstore.ErrMissingWhereClause，并且不发出任何删除语句。
func TestLiveDeleteLogsInRangeHonorsOpenBounds(t *testing.T) {
	before := timeRange(openBoundsStart-openBoundsSize, openBoundsStart-1)
	inside := timeRange(openBoundsStart, openBoundsEnd)
	after := timeRange(openBoundsEnd+1, openBoundsEnd+openBoundsSize)

	cases := []struct {
		name           string
		start          int64
		end            int64
		wantDeleted    int64
		wantRemaining  []int64
		wantMissingKey bool
	}{
		{name: "只有下界", start: openBoundsStart, end: 0, wantDeleted: 20, wantRemaining: before},
		{name: "只有上界", start: 0, end: openBoundsEnd, wantDeleted: 20, wantRemaining: after},
		{name: "两端都有", start: openBoundsStart, end: openBoundsEnd, wantDeleted: 10, wantRemaining: append(append([]int64{}, before...), after...)},
		{name: "两端都没有", start: 0, end: 0, wantRemaining: append(append(append([]int64{}, before...), inside...), after...), wantMissingKey: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			bootLogStore(t)
			storetest.InsertRows(t, dbstore.LOG_DB, &logstore.Log{}, logRows(openBoundsStart-openBoundsSize, openBoundsSize))
			storetest.InsertRows(t, dbstore.LOG_DB, &logstore.Log{}, logRows(openBoundsStart, openBoundsSize))
			storetest.InsertRows(t, dbstore.LOG_DB, &logstore.Log{}, logRows(openBoundsEnd+1, openBoundsSize))
			rows := storetest.RecordStatementRows(t, dbstore.LOG_DB, "logs")

			deleted, err := logstore.DeleteLogsInRange(t.Context(), tc.start, tc.end, logBatchSize)
			if tc.wantMissingKey {
				require.ErrorIs(t, err, dbstore.ErrMissingWhereClause, "两端都不给出时必须拒绝没有范围的删除")
			} else {
				require.NoError(t, err)
			}
			assert.Equal(t, tc.wantDeleted, deleted, "删除的日志条数")
			assert.Equal(t, tc.wantRemaining, remainingLogTimes(t), "留下的日志")
			if tc.wantMissingKey {
				assert.Empty(t, rows.Take(), "没有删除范围时不发出任何删除语句")
			}
		})
	}
}
