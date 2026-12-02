package usedatastore_test

import (
	"fmt"
	"testing"

	usedatastore "github.com/NookMux/NookMux/internal/store/usedata"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

// rejectQuotaDataCreateWhileDataArrives 让落库 userId 那一行的插入语句在执行前以
// injectedWriteFailure 失败，并在这一刻向内存缓存写入同一键的新数据：一笔成功请求
// （请求数 1、额度 2、token 1）与一笔失败请求。此刻这一轮落库正在进行，新数据落在换出
// 待落库快照之后的缓存里，要等留待重试的行放回来时才与它合并。返回撤销注入的函数。
func rejectQuotaDataCreateWhileDataArrives(t *testing.T, userId int) func() {
	t.Helper()
	return installQuotaDataRejection(t, "create", func(tx *gorm.DB) {
		if row, ok := tx.Statement.Dest.(*usedatastore.QuotaData); !ok || row.UserID != userId {
			return
		}
		username := fmt.Sprintf("user-%d", userId)
		usedatastore.LogQuotaData(userId, username, "live-model", "web", 2, quotaRangeStart+120, 1)
		usedatastore.LogQuotaErrorData(userId, username, "live-model", "web", quotaRangeStart+120)
		_ = tx.AddError(injectedWriteFailure)
	})
}

// TestSaveQuotaDataCacheMergesDataArrivingDuringFlush 一行落库失败，落库进行期间同一键又有
// 新数据到达：留待重试的行放回缓存时与新数据相加；故障排除后一轮落库，各笔计数一条不丢。
func TestSaveQuotaDataCacheMergesDataArrivingDuringFlush(t *testing.T) {
	setupQuotaDataTestDB(t)
	assertSaveQuotaDataCacheMergesDataArrivingDuringFlush(t)
}

// TestSaveQuotaDataCacheCountsFailuresAcrossMerges 每一轮落库期间同一键都有新数据到达时，
// 连续失败的轮数仍跟着这个键累加：到重试上限的那一轮丢弃的是此前各轮累计的计数，
// 那一轮落库期间到达的数据留在缓存里、从第一轮重新计数。
func TestSaveQuotaDataCacheCountsFailuresAcrossMerges(t *testing.T) {
	setupQuotaDataTestDB(t)
	assertSaveQuotaDataCacheCountsFailuresAcrossMerges(t)
}

// assertSaveQuotaDataCacheMergesDataArrivingDuringFlush 一行落库失败，落库进行期间同一键又有
// 新数据到达：留待重试的行放回缓存时与新数据相加；故障排除后一轮落库，各笔计数一条不丢。
func assertSaveQuotaDataCacheMergesDataArrivingDuringFlush(t *testing.T) {
	t.Helper()
	resetQuotaDataCache(t)
	hour := quotaRangeStart
	stop := rejectQuotaDataCreateWhileDataArrives(t, 441)

	// 第一轮：落库前记一笔（请求数 1、额度 5、token 3），落库进行中到两笔（成功 1、额度 2、
	// token 1，失败 1）。这一行落库失败，两处的数据合在一行里留在缓存中。
	usedatastore.LogQuotaData(441, "user-441", "live-model", "web", 5, hour+60, 3)
	err := usedatastore.SaveQuotaDataCache()
	require.ErrorIs(t, err, injectedWriteFailure)
	assertCachedCounts(t, 2, 7, 4, 1)

	// 第二轮：缓存里的行又累加了新数据，落库仍失败，落库进行中到的数据再次并入。
	usedatastore.LogQuotaData(441, "user-441", "live-model", "web", 5, hour+90, 3)
	err = usedatastore.SaveQuotaDataCache()
	require.ErrorIs(t, err, injectedWriteFailure)
	assertCachedCounts(t, 4, 14, 8, 2)
	assert.Empty(t, quotaRowsOf(t, 441), "落库失败的行在库里不产生任何行")

	// 故障排除：各笔计数合成一行落库。
	stop()
	require.NoError(t, usedatastore.SaveQuotaDataCache())
	require.Len(t, quotaRowsOf(t, 441), 1, "故障排除后缓存里的行落库")
	assert.Equal(t, quotaDataRow(441, "live-model", 4, 8, 14, 2), stripIds(quotaRowsOf(t, 441)[0]))
	assert.Empty(t, snapshotCache(t))
}

// assertSaveQuotaDataCacheCountsFailuresAcrossMerges 每一轮落库前记一笔（请求数 1、额度 5、
// token 3），落库进行中到两笔（成功 1、额度 2、token 1，失败 1），每一轮都落不了库。
// 留待重试的行每轮都与新到的数据合并，连续失败的轮数照常累加：到 QuotaDataMaxRetries
// 轮时丢弃，丢弃的是此前各轮累计的计数，系统错误日志记下合计；那一轮落库进行中到达的
// 数据留在缓存里，从第一轮重新计数，故障排除后落库。
func assertSaveQuotaDataCacheCountsFailuresAcrossMerges(t *testing.T) {
	t.Helper()
	resetQuotaDataCache(t)
	hour := quotaRangeStart
	sysError := captureQuotaDataSysError(t)
	stop := rejectQuotaDataCreateWhileDataArrives(t, 451)
	defer stop()

	rounds := usedatastore.QuotaDataMaxRetries
	for round := 1; round <= rounds; round++ {
		usedatastore.LogQuotaData(451, "user-451", "live-model", "web", 5, hour+60, 3)
		err := usedatastore.SaveQuotaDataCache()
		require.ErrorIs(t, err, injectedWriteFailure, "第 %d 轮", round)
		assert.Empty(t, quotaRowsOf(t, 451), "第 %d 轮：落不了库的行在库里不产生任何行", round)
		if round == rounds {
			assert.ErrorContains(t, err, "已保存 0 条、0 条留待下次落库、1 条丢弃", "连续失败到上限的这一轮丢弃")
			// 落库进行中到达的数据不随留待重试的行一起丢弃。
			assertCachedCounts(t, 1, 2, 1, 1)
			continue
		}
		assert.ErrorContains(t, err, "已保存 0 条、1 条留待下次落库、0 条丢弃", "第 %d 轮仍留待重试", round)
		// 缓存里是到这一轮为止的全部数据：每轮两笔成功请求与一笔失败请求，两笔成功请求的
		// 额度依次是 5、2，token 依次是 3、1。
		assertCachedCounts(t, 2*round, 7*round, 4*round, round)
	}

	// 丢弃只记一条系统错误日志，带丢弃的合计计数。
	logged := sysError.String()
	assert.Len(t, linesContaining(logged, "丢弃"), 1, "丢弃只记一条系统错误日志")
	// 被丢弃的是落库前记下的 rounds 笔成功请求与前 rounds-1 轮落库期间到达的数据。
	assert.Contains(t, logged, fmt.Sprintf("丢弃 1 行（请求数 %d、额度 %d、token %d、失败数 %d）", 2*rounds-1, 7*(rounds-1)+5, 4*(rounds-1)+3, rounds-1))

	// 故障排除：丢弃那一轮落库进行中到达的数据落库，此前被丢弃的计数不在其中。
	stop()
	require.NoError(t, usedatastore.SaveQuotaDataCache())
	require.Len(t, quotaRowsOf(t, 451), 1, "故障排除后缓存里的行落库")
	assert.Equal(t, quotaDataRow(451, "live-model", 1, 1, 2, 1), stripIds(quotaRowsOf(t, 451)[0]))
	assert.Empty(t, snapshotCache(t))
}
