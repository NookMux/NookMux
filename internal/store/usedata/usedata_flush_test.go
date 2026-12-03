package usedatastore_test

import (
	"bytes"
	"fmt"
	"strings"
	"sync"
	"testing"

	dbstore "github.com/NookMux/NookMux/internal/store/db"
	"github.com/NookMux/NookMux/internal/store/storetest"
	usedatastore "github.com/NookMux/NookMux/internal/store/usedata"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

// installQuotaDataRejection 在 kind 指定的语句回调（query、create、update）上挂 reject：语句
// 执行前先交给 reject，由它决定是否让语句失败。返回撤销注入的函数，测试结束时也会撤销。
func installQuotaDataRejection(t *testing.T, kind string, reject func(*gorm.DB)) func() {
	t.Helper()
	const callback = "usedata_test:reject_quota_data"
	callbacks := dbstore.DB.Callback()
	var (
		register func(string, func(*gorm.DB)) error
		remove   func(string) error
	)
	switch kind {
	case "query":
		register, remove = callbacks.Query().Before("gorm:query").Register, callbacks.Query().Remove
	case "create":
		register, remove = callbacks.Create().Before("gorm:create").Register, callbacks.Create().Remove
	case "update":
		register, remove = callbacks.Update().Before("gorm:update").Register, callbacks.Update().Remove
	default:
		t.Fatalf("未知的语句回调类型 %q", kind)
	}
	if err := register(callback, reject); err != nil {
		t.Fatalf("在 %s 回调上注册故障注入失败: %v", kind, err)
	}
	var once sync.Once
	stop := func() {
		once.Do(func() {
			if err := remove(callback); err != nil {
				t.Errorf("撤销 %s 回调上的故障注入失败: %v", kind, err)
			}
		})
	}
	t.Cleanup(stop)
	return stop
}

// rejectQuotaDataStatements 让针对 quota_data 的每条语句（查询、插入、累加）在执行前以
// injectedWriteFailure 失败，相当于数据库整体不可用。返回撤销注入的函数。
func rejectQuotaDataStatements(t *testing.T) func() {
	t.Helper()
	stops := []func(){
		installQuotaDataRejection(t, "query", rejectQuotaDataStatement),
		installQuotaDataRejection(t, "create", rejectQuotaDataStatement),
		installQuotaDataRejection(t, "update", rejectQuotaDataStatement),
	}
	return func() {
		for _, stop := range stops {
			stop()
		}
	}
}

// rejectQuotaDataCreateOfUser 让落库 userId 那一行的插入语句在执行前以 injectedWriteFailure
// 失败：按待插入的行识别，其余行的语句不受影响。库里已有这一行时走的是累加语句，不经
// 这条路径。返回撤销注入的函数。
func rejectQuotaDataCreateOfUser(t *testing.T, userId int) func() {
	t.Helper()
	return installQuotaDataRejection(t, "create", func(tx *gorm.DB) {
		if row, ok := tx.Statement.Dest.(*usedatastore.QuotaData); ok && row.UserID == userId {
			_ = tx.AddError(injectedWriteFailure)
		}
	})
}

// captureQuotaDataSysError 把 common.SysError 的输出接到返回的缓冲区，测试结束后复原。
func captureQuotaDataSysError(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buffer bytes.Buffer
	previous := gin.DefaultErrorWriter
	gin.DefaultErrorWriter = &buffer
	t.Cleanup(func() { gin.DefaultErrorWriter = previous })
	return &buffer
}

// quotaDataRow 是断言用的一行聚合数据：用户 userId 的模型 model 在小时桶 quotaRangeStart 的
// 请求数、token 数、额度与失败数。
func quotaDataRow(userId int, model string, count, tokenUsed, quota, failCount int) usedatastore.QuotaData {
	return usedatastore.QuotaData{
		UserID: userId, Username: fmt.Sprintf("user-%d", userId), ModelName: model, Platform: "web",
		CreatedAt: quotaRangeStart, Count: count, TokenUsed: tokenUsed, Quota: quota, FailCount: failCount,
	}
}

// TestSaveQuotaDataCacheIsolatesFailingRow 一行落库失败不影响其余行：失败的行带着计数留在
// 内存缓存里，下一轮再试；故障排除后它落库，各轮的计数相加、一条不丢。
func TestSaveQuotaDataCacheIsolatesFailingRow(t *testing.T) {
	setupQuotaDataTestDB(t)
	assertSaveQuotaDataCacheIsolatesFailingRow(t)
}

// TestSaveQuotaDataCacheDropsRowAfterRetriesExhausted 同一个键连续失败到重试上限即丢弃：
// 丢弃的那一轮报出丢弃的条数并记一条系统错误日志，之后缓存里不再有它。
func TestSaveQuotaDataCacheDropsRowAfterRetriesExhausted(t *testing.T) {
	setupQuotaDataTestDB(t)
	assertSaveQuotaDataCacheDropsRowAfterRetriesExhausted(t)
}

// TestSaveQuotaDataCachePersistsRetriedRowsAfterRecovery 数据库短暂不可用：连续几轮落库全部
// 失败，恢复后留待重试的行全部落库，计数是各轮之和。
func TestSaveQuotaDataCachePersistsRetriedRowsAfterRecovery(t *testing.T) {
	setupQuotaDataTestDB(t)
	assertSaveQuotaDataCachePersistsRetriedRowsAfterRecovery(t)
}

// assertSaveQuotaDataCacheIsolatesFailingRow 一行落库失败不影响其余行：失败的行带着计数留在
// 内存缓存里，下一轮再试；故障排除后它落库，各轮的计数相加、一条不丢。
func assertSaveQuotaDataCacheIsolatesFailingRow(t *testing.T) {
	t.Helper()
	resetQuotaDataCache(t)
	hour := quotaRangeStart
	// user-401 这一行的插入被拒绝，user-402、user-403 的行照常落库。
	stop := rejectQuotaDataCreateOfUser(t, 401)

	usedatastore.LogQuotaData(401, "user-401", "live-model", "web", 5, hour+60, 3)
	usedatastore.LogQuotaData(402, "user-402", "live-model", "web", 7, hour+60, 4)
	usedatastore.LogQuotaData(403, "user-403", "other-model", "web", 11, hour+60, 6)

	err := usedatastore.SaveQuotaDataCache()
	require.ErrorIs(t, err, injectedWriteFailure)
	assert.ErrorContains(t, err, "已保存 2 条、1 条留待下次落库、0 条丢弃")
	assert.ErrorContains(t, err, "用户 401", "错误里应带上出错的行")
	require.Len(t, quotaRowsOf(t, 402), 1, "排在出错行之后的行必须落库")
	require.Len(t, quotaRowsOf(t, 403), 1, "排在出错行之后的行必须落库")
	assert.Equal(t, quotaDataRow(402, "live-model", 1, 4, 7, 0), stripIds(quotaRowsOf(t, 402)[0]))
	assert.Equal(t, quotaDataRow(403, "other-model", 1, 6, 11, 0), stripIds(quotaRowsOf(t, 403)[0]))
	assert.Empty(t, quotaRowsOf(t, 401), "出错的行没有落库")
	assertCachedCounts(t, 1, 5, 3, 0)

	// 第二轮：出错的行仍落不了库，期间的新数据与它留在缓存里的计数相加；其余行照常。
	usedatastore.LogQuotaData(401, "user-401", "live-model", "web", 1, hour+90, 1)
	usedatastore.LogQuotaData(402, "user-402", "live-model", "web", 2, hour+90, 2)
	err = usedatastore.SaveQuotaDataCache()
	require.ErrorIs(t, err, injectedWriteFailure)
	assert.ErrorContains(t, err, "已保存 1 条、1 条留待下次落库、0 条丢弃")
	assertCachedCounts(t, 2, 6, 4, 0)
	require.Len(t, quotaRowsOf(t, 402), 1, "累加到已有行上，不新增行")
	assert.Equal(t, quotaDataRow(402, "live-model", 2, 6, 9, 0), stripIds(quotaRowsOf(t, 402)[0]))
	assert.Empty(t, quotaRowsOf(t, 401))

	// 故障排除：留待重试的行落库，计数是两轮之和。
	stop()
	require.NoError(t, usedatastore.SaveQuotaDataCache())
	require.Len(t, quotaRowsOf(t, 401), 1, "故障排除后留待重试的行落库")
	assert.Equal(t, quotaDataRow(401, "live-model", 2, 4, 6, 0), stripIds(quotaRowsOf(t, 401)[0]))
	assert.Empty(t, snapshotCache(t))
}

// assertSaveQuotaDataCacheDropsRowAfterRetriesExhausted 同一个键连续失败到 QuotaDataMaxRetries
// 轮即丢弃：此前各轮它都带着累计的计数留在内存缓存里；丢弃的那一轮错误里带丢弃的条数，
// 系统错误日志记下丢弃的行与合计的计数，库与缓存里都不再有它。丢弃之后同一个键重新
// 获得完整的重试机会。
func assertSaveQuotaDataCacheDropsRowAfterRetriesExhausted(t *testing.T) {
	t.Helper()
	resetQuotaDataCache(t)
	hour := quotaRangeStart
	sysError := captureQuotaDataSysError(t)
	stop := rejectQuotaDataCreateOfUser(t, 411)
	defer stop()

	// 每一轮都有一笔新数据落到这个键上，每一轮都落不了库。
	for round := 1; round <= usedatastore.QuotaDataMaxRetries; round++ {
		usedatastore.LogQuotaData(411, "user-411", "live-model", "web", 5, hour+60, 3)
		err := usedatastore.SaveQuotaDataCache()
		require.ErrorIs(t, err, injectedWriteFailure, "第 %d 轮", round)
		assert.Empty(t, quotaRowsOf(t, 411), "第 %d 轮：落不了库的行在库里不产生任何行", round)
		if round < usedatastore.QuotaDataMaxRetries {
			assert.ErrorContains(t, err, "已保存 0 条、1 条留待下次落库、0 条丢弃", "第 %d 轮仍留待重试", round)
			assertCachedCounts(t, round, 5*round, 3*round, 0)
			continue
		}
		assert.ErrorContains(t, err, "已保存 0 条、0 条留待下次落库、1 条丢弃", "连续失败到上限的这一轮丢弃")
		assert.Empty(t, snapshotCache(t), "丢弃之后缓存里不再有这一行")
	}

	// 丢弃只记一条系统错误日志，带丢弃的行、合计的计数与出错的原因。
	logged := sysError.String()
	rounds := usedatastore.QuotaDataMaxRetries
	sample := fmt.Sprintf("用户 411（user-411）的模型 %q、平台 %q、小时桶 %d", "live-model", "web", hour)
	assert.Len(t, linesContaining(logged, "丢弃"), 1, "丢弃只记一条系统错误日志")
	assert.Contains(t, logged, fmt.Sprintf(
		"数据看板数据连续 %d 轮落库失败，丢弃 1 行（请求数 %d、额度 %d、token %d、失败数 0），如 %s；原因: 插入 quota_data 失败: %s（1 行，如 %s）",
		rounds, rounds, 5*rounds, 3*rounds, sample, injectedWriteFailure, sample,
	))

	// 丢弃之后同一个键再来数据：故障还在，从第一轮重新计数。
	usedatastore.LogQuotaData(411, "user-411", "live-model", "web", 2, hour+120, 1)
	err := usedatastore.SaveQuotaDataCache()
	require.ErrorIs(t, err, injectedWriteFailure)
	assert.ErrorContains(t, err, "已保存 0 条、1 条留待下次落库、0 条丢弃", "丢弃之后同一个键从第一轮重新计数")
	assertCachedCounts(t, 1, 2, 1, 0)

	// 故障排除：这一轮的数据落库；此前被丢弃的计数不在其中。
	stop()
	require.NoError(t, usedatastore.SaveQuotaDataCache())
	require.Len(t, quotaRowsOf(t, 411), 1)
	assert.Equal(t, quotaDataRow(411, "live-model", 1, 1, 2, 0), stripIds(quotaRowsOf(t, 411)[0]))
	assert.Empty(t, snapshotCache(t))
}

// linesContaining 返回 text 里含有 part 的各行。
func linesContaining(text, part string) []string {
	var lines []string
	for _, line := range strings.Split(strings.TrimSpace(text), "\n") {
		if strings.Contains(line, part) {
			lines = append(lines, line)
		}
	}
	return lines
}

// assertSaveQuotaDataCachePersistsRetriedRowsAfterRecovery 数据库短暂不可用：连续几轮落库全部
// 失败，期间每个键都有新数据；恢复后留待重试的行全部落库，每个键一行，计数是各轮之和。
// user-421 在库里已有这一小时桶的行，落库走累加；user-422 没有行，走插入。
func assertSaveQuotaDataCachePersistsRetriedRowsAfterRecovery(t *testing.T) {
	t.Helper()
	resetQuotaDataCache(t)
	hour := quotaRangeStart
	storetest.InsertRows(t, dbstore.DB, &usedatastore.QuotaData{}, []map[string]any{{
		"user_id": 421, "username": "user-421", "model_name": "live-model", "platform": "web",
		"created_at": hour, "token_used": 1, "count": 1, "fail_count": 0, "quota": 2,
	}})

	// 数据库整体不可用：查询、插入、累加全部被拒绝，每一轮都有新数据。
	stop := rejectQuotaDataStatements(t)
	const outageRounds = 3
	for round := 1; round <= outageRounds; round++ {
		usedatastore.LogQuotaData(421, "user-421", "live-model", "web", 5, hour+60, 3)
		usedatastore.LogQuotaData(422, "user-422", "other-model", "web", 7, hour+60, 4)
		usedatastore.LogQuotaErrorData(422, "user-422", "other-model", "web", hour+60)
		err := usedatastore.SaveQuotaDataCache()
		require.ErrorIs(t, err, injectedWriteFailure, "第 %d 轮", round)
		assert.ErrorContains(t, err, "已保存 0 条、2 条留待下次落库、0 条丢弃")
		retried := cachedRowOf(t, 421)
		assert.Equal(t, round, retried.Count, "留待重试的行带着到这一轮为止的请求数")
		assert.Equal(t, 5*round, retried.Quota, "留待重试的行带着到这一轮为止的额度")
		assert.Equal(t, 3*round, retried.TokenUsed, "留待重试的行带着到这一轮为止的 token 数")
	}

	// 恢复后一轮落库：留待重试的行全部写进去，计数一条不丢。
	stop()
	require.NoError(t, usedatastore.SaveQuotaDataCache())
	require.Len(t, quotaRowsOf(t, 421), 1, "累加到已有行上，不新增行")
	assert.Equal(t, quotaDataRow(421, "live-model", 1+outageRounds, 1+3*outageRounds, 2+5*outageRounds, 0), stripIds(quotaRowsOf(t, 421)[0]))
	require.Len(t, quotaRowsOf(t, 422), 1)
	assert.Equal(t, quotaDataRow(422, "other-model", outageRounds, 4*outageRounds, 7*outageRounds, outageRounds), stripIds(quotaRowsOf(t, 422)[0]))
	assert.Empty(t, snapshotCache(t))
}

// cachedRowOf 返回内存缓存里 userId 那个键的行，没有时让测试失败。
func cachedRowOf(t *testing.T, userId int) *usedatastore.QuotaData {
	t.Helper()
	key := fmt.Sprintf("%d-user-%d-live-model-web-%d", userId, userId, quotaRangeStart)
	row, ok := snapshotCache(t)[key]
	require.True(t, ok, "内存缓存里应有用户 %d 的行", userId)
	return row
}
