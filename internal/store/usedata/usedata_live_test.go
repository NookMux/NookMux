package usedatastore_test

import (
	"errors"
	"fmt"
	"sync"
	"testing"

	dbstore "github.com/NookMux/NookMux/internal/store/db"
	dbmigrate "github.com/NookMux/NookMux/internal/store/db/migrate"
	logstore "github.com/NookMux/NookMux/internal/store/log"
	"github.com/NookMux/NookMux/internal/store/storetest"
	usedatastore "github.com/NookMux/NookMux/internal/store/usedata"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

// quotaRange 是清理用例的时间区间：起点对齐小时桶，跨两个小时桶。quotaBatchSize 是
// 每条语句删除的行数上限。
const (
	quotaRangeStart = int64(1_793_160_000)
	quotaRangeEnd   = quotaRangeStart + 2*3600 - 1
	quotaBatchSize  = 100
)

// injectedWriteFailure 是注入的写入失败，断言时按它识别向上返回的错误。
var injectedWriteFailure = errors.New("live test: quota_data 语句被拒绝")

// bootQuotaDataStore 让本测试面对一个迁移完成的空库：主库与日志库同库。
func bootQuotaDataStore(t *testing.T) {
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

// quotaDataRows 返回 count 条聚合行：user_id 从 firstUserId 起依次递增，created_at 从
// start 起每条加 1 秒。
func quotaDataRows(firstUserId int, start int64, count int) []map[string]any {
	rows := make([]map[string]any, 0, count)
	for i := 0; i < count; i++ {
		rows = append(rows, map[string]any{
			"user_id":    firstUserId + i,
			"username":   fmt.Sprintf("user-%d", firstUserId+i),
			"model_name": "live-model",
			"platform":   "web",
			"created_at": start + int64(i),
			"token_used": 1,
			"count":      1,
			"fail_count": 0,
			"quota":      1,
		})
	}
	return rows
}

// quotaLogRows 返回能聚合成两行 quota_data 的日志：user-1 在第一个小时桶有 10 条消费
// 日志，user-2 在第二个小时桶有 5 条消费日志与 2 条错误日志。
func quotaLogRows() []map[string]any {
	rows := make([]map[string]any, 0, 17)
	log := func(userId int, createdOffset int64, logType int) map[string]any {
		return map[string]any{
			"user_id":           userId,
			"username":          fmt.Sprintf("user-%d", userId),
			"created_at":        quotaRangeStart + createdOffset,
			"type":              logType,
			"content":           "live seed",
			"model_name":        "live-model",
			"platform":          "web",
			"quota":             3,
			"prompt_tokens":     2,
			"completion_tokens": 5,
		}
	}
	for i := 0; i < 10; i++ {
		rows = append(rows, log(1, 60+int64(i), logstore.LogTypeConsume))
	}
	for i := 0; i < 5; i++ {
		rows = append(rows, log(2, 3600+60+int64(i), logstore.LogTypeConsume))
	}
	for i := 0; i < 2; i++ {
		rows = append(rows, log(2, 3600+120+int64(i), logstore.LogTypeError))
	}
	return rows
}

// quotaRowsIn 返回 created_at 落在 [start, end] 的聚合行，按 created_at、user_id 升序。
func quotaRowsIn(t *testing.T, start, end int64) []usedatastore.QuotaData {
	t.Helper()
	var rows []usedatastore.QuotaData
	require.NoError(t, dbstore.DB.Table("quota_data").
		Where("created_at >= ? AND created_at <= ?", start, end).
		Order("created_at, user_id").Find(&rows).Error)
	return rows
}

// countQuotaRowsOutside 返回 created_at 不在 [start, end] 的聚合行数。
func countQuotaRowsOutside(t *testing.T, start, end int64) int64 {
	t.Helper()
	var outside int64
	require.NoError(t, dbstore.DB.Table("quota_data").
		Where("created_at < ? OR created_at > ?", start, end).Count(&outside).Error)
	return outside
}

// TestLiveDeleteQuotaDataInRangeDeletesInBoundedBatches 验证区间清理按主键分批进行：
// 每条语句最多删除 limit 行，区间内的聚合行全部删除，区间外的聚合行原样保留。
func TestLiveDeleteQuotaDataInRangeDeletesInBoundedBatches(t *testing.T) {
	bootQuotaDataStore(t)

	insertRows(t, dbstore.DB, &usedatastore.QuotaData{}, quotaDataRows(1, quotaRangeStart-25, 25))
	insertRows(t, dbstore.DB, &usedatastore.QuotaData{}, quotaDataRows(26, quotaRangeStart, 250))
	insertRows(t, dbstore.DB, &usedatastore.QuotaData{}, quotaDataRows(276, quotaRangeEnd+1, 25))

	rows := recordStatementRows(t, dbstore.DB, "quota_data")

	deleted, err := usedatastore.DeleteQuotaDataInRange(t.Context(), quotaRangeStart, quotaRangeEnd, quotaBatchSize)
	require.NoError(t, err)
	assert.Equal(t, int64(250), deleted)
	assert.Equal(t, []int64{100, 100, 50}, rows.take(), "每条语句最多删除 limit 行")

	assert.Empty(t, quotaRowsIn(t, quotaRangeStart, quotaRangeEnd))
	assert.Equal(t, int64(50), countQuotaRowsOutside(t, quotaRangeStart, quotaRangeEnd), "区间外的聚合行必须原样保留")
}

// TestLiveRecalculateQuotaDataReplacesRangeInBoundedBatches 验证重算在一个事务里
// 按主键分批删除区间内的旧聚合行后写入新聚合结果，区间外的聚合行不受影响。
func TestLiveRecalculateQuotaDataReplacesRangeInBoundedBatches(t *testing.T) {
	bootQuotaDataStore(t)

	insertRows(t, dbstore.DB, &usedatastore.QuotaData{}, quotaDataRows(1, quotaRangeStart-25, 25))
	insertRows(t, dbstore.DB, &usedatastore.QuotaData{}, quotaDataRows(26, quotaRangeStart, 250))
	insertRows(t, dbstore.DB, &usedatastore.QuotaData{}, quotaDataRows(276, quotaRangeEnd+1, 25))
	insertRows(t, dbstore.LOG_DB, &logstore.Log{}, quotaLogRows())

	rows := recordStatementRows(t, dbstore.DB, "quota_data")

	require.NoError(t, usedatastore.RecalculateQuotaData(quotaRangeStart, quotaRangeEnd))
	assert.Equal(t, []int64{100, 100, 50}, rows.take(), "旧聚合行按批删除，每条语句最多 100 行")

	recalculated := quotaRowsIn(t, quotaRangeStart, quotaRangeEnd)
	require.Len(t, recalculated, 2)
	assert.Equal(t, 1, recalculated[0].UserID)
	assert.Equal(t, quotaRangeStart, recalculated[0].CreatedAt)
	assert.Equal(t, 10, recalculated[0].Count)
	assert.Equal(t, 30, recalculated[0].Quota)
	assert.Equal(t, 70, recalculated[0].TokenUsed)
	assert.Equal(t, 2, recalculated[1].UserID)
	assert.Equal(t, quotaRangeStart+3600, recalculated[1].CreatedAt)
	assert.Equal(t, 5, recalculated[1].Count)
	assert.Equal(t, 15, recalculated[1].Quota)
	assert.Equal(t, 2, recalculated[1].FailCount)
	assert.Equal(t, int64(50), countQuotaRowsOutside(t, quotaRangeStart, quotaRangeEnd), "区间外的聚合行必须原样保留")
}

// TestLiveRecalculateQuotaDataKeepsOldRowsWhenInsertFails 验证重算的删除与写入处于
// 同一事务：新聚合行写入失败时，已分批删除的旧聚合行随事务回滚，一行不少。
func TestLiveRecalculateQuotaDataKeepsOldRowsWhenInsertFails(t *testing.T) {
	bootQuotaDataStore(t)

	insertRows(t, dbstore.DB, &usedatastore.QuotaData{}, quotaDataRows(1, quotaRangeStart, 250))
	insertRows(t, dbstore.DB, &usedatastore.QuotaData{}, quotaDataRows(251, quotaRangeEnd+1, 25))
	insertRows(t, dbstore.LOG_DB, &logstore.Log{}, quotaLogRows())

	const reject = "live_test:reject_quota_data_create"
	require.NoError(t, dbstore.DB.Callback().Create().Before("gorm:create").Register(reject, rejectQuotaDataStatement))
	rows := recordStatementRows(t, dbstore.DB, "quota_data")

	require.ErrorIs(t, usedatastore.RecalculateQuotaData(quotaRangeStart, quotaRangeEnd), injectedWriteFailure)
	assert.Equal(t, []int64{100, 100, 50}, rows.take(), "旧聚合行在事务内分批删除")

	assert.Len(t, quotaRowsIn(t, quotaRangeStart, quotaRangeEnd), 250, "事务回滚后旧聚合行必须一行不少")
	assert.Equal(t, int64(25), countQuotaRowsOutside(t, quotaRangeStart, quotaRangeEnd))
}

// TestLiveSaveQuotaDataCacheReportsWriteFailures 验证数据看板聚合行落库时，查询、插入、
// 累加任一步出错都把错误返回给调用方；没能落库的行留在内存缓存里，与随后新写入的
// 数据合在一起，下一次落库补上。逐行独立落库与连续失败的重试上限见
// TestLiveSaveQuotaDataCacheIsolatesFailingRow 等用例。
func TestLiveSaveQuotaDataCacheReportsWriteFailures(t *testing.T) {
	bootQuotaDataStore(t)

	t.Run("查询出错", func(t *testing.T) {
		resetQuotaDataCache(t)
		const reject = "live_test:reject_quota_data_query"
		require.NoError(t, dbstore.DB.Callback().Query().Before("gorm:query").Register(reject, rejectQuotaDataStatement))

		usedatastore.LogQuotaData(301, "user-301", "live-model", "web", 5, quotaRangeStart+60, 3)
		require.ErrorIs(t, usedatastore.SaveQuotaDataCache(), injectedWriteFailure)
		assertCachedCounts(t, 1, 5, 3, 0)

		require.NoError(t, dbstore.DB.Callback().Query().Remove(reject))
		assert.Empty(t, quotaRowsOf(t, 301), "出错的行没有落库")
		require.NoError(t, usedatastore.SaveQuotaDataCache())
		require.Len(t, quotaRowsOf(t, 301), 1, "下一次落库补上")
		assert.Empty(t, snapshotCache(t))
	})

	t.Run("插入出错", func(t *testing.T) {
		resetQuotaDataCache(t)
		// 插入语句一律被拒绝：两行各自落库失败，互不影响，都带着计数留待重试。
		stop := installQuotaDataRejection(t, "create", rejectQuotaDataStatement)
		defer stop()

		usedatastore.LogQuotaData(311, "user-311", "live-model", "web", 5, quotaRangeStart+60, 3)
		usedatastore.LogQuotaData(312, "user-312", "live-model", "web", 7, quotaRangeStart+60, 4)
		err := usedatastore.SaveQuotaDataCache()
		require.ErrorIs(t, err, injectedWriteFailure)
		assert.ErrorContains(t, err, "已保存 0 条、2 条留待下次落库、0 条丢弃")
		assert.Len(t, snapshotCache(t), 2, "落库失败的两行各自带着计数留在内存缓存里")

		// 落库失败期间同一桶又有新数据：与留在缓存里的计数相加。
		usedatastore.LogQuotaData(311, "user-311", "live-model", "web", 1, quotaRangeStart+90, 1)
		stop()
		assert.Empty(t, quotaRowsOf(t, 311))
		assert.Empty(t, quotaRowsOf(t, 312))
		require.NoError(t, usedatastore.SaveQuotaDataCache())
		require.Len(t, quotaRowsOf(t, 311), 1)
		assert.Equal(t, usedatastore.QuotaData{UserID: 311, Username: "user-311", ModelName: "live-model", Platform: "web", CreatedAt: quotaRangeStart, Count: 2, TokenUsed: 4, Quota: 6}, stripIds(quotaRowsOf(t, 311)[0]))
		require.Len(t, quotaRowsOf(t, 312), 1)
		assert.Equal(t, usedatastore.QuotaData{UserID: 312, Username: "user-312", ModelName: "live-model", Platform: "web", CreatedAt: quotaRangeStart, Count: 1, TokenUsed: 4, Quota: 7}, stripIds(quotaRowsOf(t, 312)[0]))
		assert.Empty(t, snapshotCache(t))
	})

	t.Run("累加出错", func(t *testing.T) {
		resetQuotaDataCache(t)
		// 库里已有 user-321 这一小时桶的行，新数据应当累加到这一行上。
		insertRows(t, dbstore.DB, &usedatastore.QuotaData{}, []map[string]any{{
			"user_id": 321, "username": "user-321", "model_name": "live-model", "platform": "web",
			"created_at": quotaRangeStart, "token_used": 1, "count": 1, "fail_count": 0, "quota": 2,
		}})
		const reject = "live_test:reject_quota_data_update"
		require.NoError(t, dbstore.DB.Callback().Update().Before("gorm:update").Register(reject, rejectQuotaDataStatement))

		usedatastore.LogQuotaData(321, "user-321", "live-model", "web", 5, quotaRangeStart+60, 3)
		require.ErrorIs(t, usedatastore.SaveQuotaDataCache(), injectedWriteFailure)
		assertCachedCounts(t, 1, 5, 3, 0)

		require.NoError(t, dbstore.DB.Callback().Update().Remove(reject))
		require.Len(t, quotaRowsOf(t, 321), 1)
		assert.Equal(t, usedatastore.QuotaData{UserID: 321, Username: "user-321", ModelName: "live-model", Platform: "web", CreatedAt: quotaRangeStart, Count: 1, TokenUsed: 1, Quota: 2}, stripIds(quotaRowsOf(t, 321)[0]))
		require.NoError(t, usedatastore.SaveQuotaDataCache())
		require.Len(t, quotaRowsOf(t, 321), 1, "累加到已有行上，不新增行")
		assert.Equal(t, usedatastore.QuotaData{UserID: 321, Username: "user-321", ModelName: "live-model", Platform: "web", CreatedAt: quotaRangeStart, Count: 2, TokenUsed: 4, Quota: 7}, stripIds(quotaRowsOf(t, 321)[0]))
		assert.Empty(t, snapshotCache(t))
	})
}

// TestLiveRecalculateQuotaDataReplacesRangeAcrossInsertBatches 重算的聚合结果超过单条 INSERT 的
// 行数上限（dbstore.MaxInsertRows，达梦上的上限更小）时分多批写入：用户数比上限多 30 个，每个
// 用户各聚合成一行，逐行计数准确，区间内原有的聚合行全部被替换。
func TestLiveRecalculateQuotaDataReplacesRangeAcrossInsertBatches(t *testing.T) {
	bootQuotaDataStore(t)

	users := dbstore.MaxInsertRows + 30
	rows := make([]map[string]any, 0, users*3)
	log := func(userId int, createdOffset int64, logType int) map[string]any {
		return map[string]any{
			"user_id": userId, "username": fmt.Sprintf("user-%d", userId), "created_at": quotaRangeStart + createdOffset,
			"type": logType, "content": "live seed", "model_name": "live-batch-model", "platform": "web", "quota": 3,
			"prompt_tokens": 2, "completion_tokens": 5,
		}
	}
	// 每个用户：两条消费日志（额度 3、token 2+5）与一条错误日志。
	for userId := 1; userId <= users; userId++ {
		rows = append(rows, log(userId, 60, logstore.LogTypeConsume), log(userId, 61, logstore.LogTypeConsume), log(userId, 120, logstore.LogTypeError))
	}
	insertRows(t, dbstore.LOG_DB, &logstore.Log{}, rows)
	insertRows(t, dbstore.DB, &usedatastore.QuotaData{}, quotaDataRows(1, quotaRangeStart, 250))

	require.NoError(t, usedatastore.RecalculateQuotaData(quotaRangeStart, quotaRangeStart+3599))

	recalculated := quotaRowsIn(t, quotaRangeStart, quotaRangeStart+3599)
	require.Len(t, recalculated, users, "每个用户聚合成一行")
	for i, row := range recalculated {
		want := usedatastore.QuotaData{
			UserID: i + 1, Username: fmt.Sprintf("user-%d", i+1), ModelName: "live-batch-model", Platform: "web",
			CreatedAt: quotaRangeStart, Count: 2, FailCount: 1, Quota: 6, TokenUsed: 14,
		}
		if got := stripIds(row); got != want {
			t.Errorf("第 %d 行 = %+v, want %+v", i, got, want)
		}
	}
}

// rejectQuotaDataStatement 是挂在 GORM 回调上的拒绝函数：针对 quota_data 的语句一律以
// injectedWriteFailure 失败。
func rejectQuotaDataStatement(tx *gorm.DB) {
	if tx.Statement.Table == "quota_data" {
		_ = tx.AddError(injectedWriteFailure)
	}
}

// resetQuotaDataCache 把内存缓存换成空表，测试结束后复原。
func resetQuotaDataCache(t *testing.T) {
	t.Helper()
	previous := usedatastore.CacheQuotaData
	usedatastore.CacheQuotaDataLock.Lock()
	usedatastore.CacheQuotaData = make(map[string]*usedatastore.QuotaData)
	usedatastore.CacheQuotaDataLock.Unlock()
	t.Cleanup(func() {
		usedatastore.CacheQuotaDataLock.Lock()
		usedatastore.CacheQuotaData = previous
		usedatastore.CacheQuotaDataLock.Unlock()
	})
}

// assertCachedCounts 断言内存缓存里恰有一行，各计数等于给出的值。
func assertCachedCounts(t *testing.T, count, quota, tokenUsed, failCount int) {
	t.Helper()
	cached := snapshotCache(t)
	require.Len(t, cached, 1, "没能落库的行留在内存缓存里")
	for _, row := range cached {
		assert.Equal(t, count, row.Count)
		assert.Equal(t, quota, row.Quota)
		assert.Equal(t, tokenUsed, row.TokenUsed)
		assert.Equal(t, failCount, row.FailCount)
	}
}

// quotaRowsOf 返回指定用户的全部 quota_data 行，按 created_at 升序。
func quotaRowsOf(t *testing.T, userId int) []usedatastore.QuotaData {
	t.Helper()
	var rows []usedatastore.QuotaData
	require.NoError(t, dbstore.DB.Table("quota_data").Where("user_id = ?", userId).Order("created_at").Find(&rows).Error)
	return rows
}

// stripIds 把行里的数据库自增主键清零，便于按内容比较。
func stripIds(row usedatastore.QuotaData) usedatastore.QuotaData {
	row.Id = 0
	return row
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
