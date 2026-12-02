package usedatastore_test

import "testing"

// TestLiveSaveQuotaDataCacheIsolatesFailingRow 各库上一行落库失败不影响其余行：失败的行
// 带着计数留在内存缓存里，下一轮再试；故障排除后它落库，各轮的计数相加、一条不丢。
func TestLiveSaveQuotaDataCacheIsolatesFailingRow(t *testing.T) {
	bootQuotaDataStore(t)
	assertSaveQuotaDataCacheIsolatesFailingRow(t)
}

// TestLiveSaveQuotaDataCacheDropsRowAfterRetriesExhausted 各库上同一个键连续失败到重试上限
// 即丢弃：丢弃的那一轮报出丢弃的条数并记一条系统错误日志，之后缓存里不再有它。
func TestLiveSaveQuotaDataCacheDropsRowAfterRetriesExhausted(t *testing.T) {
	bootQuotaDataStore(t)
	assertSaveQuotaDataCacheDropsRowAfterRetriesExhausted(t)
}

// TestLiveSaveQuotaDataCachePersistsRetriedRowsAfterRecovery 各库上数据库短暂不可用：连续
// 几轮落库全部失败，恢复后留待重试的行全部落库，计数是各轮之和。
func TestLiveSaveQuotaDataCachePersistsRetriedRowsAfterRecovery(t *testing.T) {
	bootQuotaDataStore(t)
	assertSaveQuotaDataCachePersistsRetriedRowsAfterRecovery(t)
}
