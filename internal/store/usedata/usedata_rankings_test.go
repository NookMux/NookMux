package usedatastore_test

import (
	"testing"
)

// TestRankingBucketsOnSQLite 排行榜的分桶与总量查询在 SQLite 上把 token 用量归入整数桶：
// 按模型、按平台的小时桶与天级桶、不分桶的总量排行都与预期一致。
func TestRankingBucketsOnSQLite(t *testing.T) {
	setupQuotaDataTestDB(t)

	assertRankingHourlyBuckets(t)
	assertRankingDayBuckets(t)
}
