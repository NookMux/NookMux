package usedatastore

import (
	"testing"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
)

// TestRankingBucketRowsReadEveryDriverForm 分桶表达式带 FLOOR 时各库返回的形态不同：SQLite 与
// 达梦给整数，MySQL 给十进制文本，PostgreSQL、openGauss、金仓给浮点数。两种扫描行都要把这些
// 形态读成同一个整数桶。
func TestRankingBucketRowsReadEveryDriverForm(t *testing.T) {
	handle, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("打开 SQLite 内存库失败: %v", err)
	}
	sqlDB, err := handle.DB()
	if err != nil {
		t.Fatalf("取连接池失败: %v", err)
	}
	defer sqlDB.Close()

	const bucket = int64(1_793_160_000)
	for _, tc := range []struct {
		name  string
		value any
	}{
		{"整数", bucket},
		{"十进制文本", "1793160000"},
		{"浮点数", float64(bucket)},
	} {
		var quotaRow rankingQuotaBucketRow
		err := handle.Raw("SELECT ? AS model_name, ? AS bucket, ? AS tokens", "model-a", tc.value, int64(74)).Scan(&quotaRow).Error
		if err != nil {
			t.Fatalf("%s：按模型的分桶扫描行读取失败: %v", tc.name, err)
		}
		wantQuota := RankingQuotaBucket{ModelName: "model-a", Bucket: bucket, Tokens: 74}
		if got := quotaRow.toBucket(); got != wantQuota {
			t.Errorf("%s：按模型的分桶结果 = %+v, want %+v", tc.name, got, wantQuota)
		}

		var platformRow rankingPlatformBucketRow
		err = handle.Raw("SELECT ? AS platform, ? AS bucket, ? AS tokens", "web", tc.value, int64(24)).Scan(&platformRow).Error
		if err != nil {
			t.Fatalf("%s：按平台的分桶扫描行读取失败: %v", tc.name, err)
		}
		wantPlatform := RankingPlatformBucket{Platform: "web", Bucket: bucket, Tokens: 24}
		if got := platformRow.toBucket(); got != wantPlatform {
			t.Errorf("%s：按平台的分桶结果 = %+v, want %+v", tc.name, got, wantPlatform)
		}
	}
}
