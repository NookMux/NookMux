package usedatastore_test

import "testing"

// TestLiveSaveQuotaDataCacheMergesDataArrivingDuringFlush 各库上一行落库失败、落库进行期间
// 同一键又有新数据到达时，留待重试的行放回缓存与新数据相加；故障排除后一轮落库，各笔
// 计数一条不丢。
func TestLiveSaveQuotaDataCacheMergesDataArrivingDuringFlush(t *testing.T) {
	bootQuotaDataStore(t)
	assertSaveQuotaDataCacheMergesDataArrivingDuringFlush(t)
}

// TestLiveSaveQuotaDataCacheCountsFailuresAcrossMerges 各库上每一轮落库期间同一键都有新数据
// 到达时，连续失败的轮数仍跟着这个键累加：到重试上限的那一轮丢弃的是此前各轮累计的计数，
// 那一轮落库期间到达的数据留在缓存里、从第一轮重新计数。
func TestLiveSaveQuotaDataCacheCountsFailuresAcrossMerges(t *testing.T) {
	bootQuotaDataStore(t)
	assertSaveQuotaDataCacheCountsFailuresAcrossMerges(t)
}
