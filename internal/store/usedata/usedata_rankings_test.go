package usedatastore_test

import (
	"testing"

	infradb "github.com/NookMux/NookMux/internal/infra/db"
)

// useFloorDivision 让分桶表达式按整数除法不截断的方言生成，即 MySQL、openGauss、金仓走的那一支。
func useFloorDivision(t *testing.T) {
	t.Helper()

	previous := infradb.UsingMySQL
	infradb.UsingMySQL = true
	t.Cleanup(func() { infradb.UsingMySQL = previous })
}

// TestRankingBucketsUseFloorExpression 整数除法不截断的方言下分桶表达式带 FLOOR：按模型、
// 按平台的分桶查询给出的整数桶与 token 用量归组，同直接整除时的预期一致。
func TestRankingBucketsUseFloorExpression(t *testing.T) {
	setupQuotaDataTestDB(t)
	useFloorDivision(t)

	assertRankingHourlyBuckets(t)
	assertRankingDayBuckets(t)
}
