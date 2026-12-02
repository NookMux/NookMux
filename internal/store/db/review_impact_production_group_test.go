package dbstore_test

import (
	"context"
	"path/filepath"
	"testing"

	infradb "github.com/NookMux/NookMux/internal/infra/db"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	"github.com/NookMux/NookMux/internal/store/dialect"
	logstore "github.com/NookMux/NookMux/internal/store/log"
	perfmetricsstore "github.com/NookMux/NookMux/internal/store/perfmetrics"
	usedatastore "github.com/NookMux/NookMux/internal/store/usedata"
	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"
)

// reviewImpactFlags 是一份主库与日志库类型旗标的快照。
type reviewImpactFlags struct {
	sqlite, mysql, postgres, openGauss, kingbase, dameng bool
	logSQLType                                           string
}

// reviewImpactGlobals 把主库与日志库句柄、类型旗标换成一份新建表的 SQLite 库，测试结束复原。
func reviewImpactGlobals(t *testing.T) *dbstore.Handle {
	t.Helper()
	oldDB, oldLogDB := dbstore.DB, dbstore.LOG_DB
	oldFlags := reviewImpactFlags{
		infradb.UsingSQLite, infradb.UsingMySQL, infradb.UsingPostgreSQL,
		infradb.UsingOpenGauss, infradb.UsingKingbase, infradb.UsingDM, infradb.LogSqlType,
	}
	t.Setenv("LOG_SQL_DSN", "")
	t.Cleanup(func() {
		dbstore.DB, dbstore.LOG_DB = oldDB, oldLogDB
		infradb.UsingSQLite, infradb.UsingMySQL, infradb.UsingPostgreSQL = oldFlags.sqlite, oldFlags.mysql, oldFlags.postgres
		infradb.UsingOpenGauss, infradb.UsingKingbase, infradb.UsingDM = oldFlags.openGauss, oldFlags.kingbase, oldFlags.dameng
		infradb.LogSqlType = oldFlags.logSQLType
		if err := dbstore.InitCol(); err != nil {
			t.Errorf("复原类型旗标后重算保留字列的引用形式失败: %v", err)
		}
	})

	gdb, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "review-impact.db")), &gorm.Config{Logger: gormlogger.Discard})
	if err != nil {
		t.Fatalf("打开 SQLite 失败: %v", err)
	}
	handle := dbstore.NewHandle(gdb, dialect.SQLite)
	t.Cleanup(func() {
		if err := handle.Close(); err != nil {
			t.Errorf("关闭 SQLite 连接失败: %v", err)
		}
	})
	if err := gdb.AutoMigrate(&usedatastore.QuotaData{}, &logstore.Log{}, &perfmetricsstore.PerfMetric{}); err != nil {
		t.Fatalf("建表失败: %v", err)
	}
	infradb.UsingSQLite, infradb.UsingMySQL, infradb.UsingPostgreSQL = true, false, false
	infradb.UsingOpenGauss, infradb.UsingKingbase, infradb.UsingDM = false, false, false
	infradb.LogSqlType = infradb.DatabaseTypeSQLite
	if err := dbstore.InitCol(); err != nil {
		t.Fatalf("计算保留字列的引用形式失败: %v", err)
	}
	dbstore.DB, dbstore.LOG_DB = handle, handle
	return handle
}

// TestReviewImpactProductionMultiColumnGroup 让资源包里按多个列分组聚合的生产查询各跑一遍。
// 这些查询的链从全局句柄起步，分组表达式是现有的多列字符串写法；它们必须照常返回聚合结果，
// 不能因为全局句柄换了类型而在运行期报错。
func TestReviewImpactProductionMultiColumnGroup(t *testing.T) {
	const hour = int64(1_699_999_200) // 整点
	start, end := hour, hour+3599
	handle := reviewImpactGlobals(t)

	quotaRows := []*usedatastore.QuotaData{
		{UserID: 1, Username: "alice", ModelName: "m1", Platform: "claude-code", CreatedAt: hour, Count: 2, FailCount: 1, Quota: 20, TokenUsed: 200},
		{UserID: 1, Username: "alice", ModelName: "m1", Platform: "cursor", CreatedAt: hour, Count: 3, FailCount: 2, Quota: 30, TokenUsed: 300},
		{UserID: 2, Username: "bob", ModelName: "m2", Platform: "", CreatedAt: hour, Count: 5, FailCount: 0, Quota: 50, TokenUsed: 500},
		{UserID: 1, Username: "alice", ModelName: "m1", Platform: "", CreatedAt: hour + 7200, Count: 7, FailCount: 0, Quota: 70, TokenUsed: 700},
	}
	metricRows := []*perfmetricsstore.PerfMetric{
		{ModelName: "m", Group: "default", BucketStart: hour, RequestCount: 3, SuccessCount: 3},
		{ModelName: "m", Group: "default", BucketStart: hour + 60, RequestCount: 4, SuccessCount: 1},
		{ModelName: "m", Group: "other", BucketStart: hour, RequestCount: 100, SuccessCount: 100},
		{ModelName: "m", Group: "default", BucketStart: hour + 7200, RequestCount: 100, SuccessCount: 100},
	}
	logRows := []*logstore.Log{
		{UserId: 1, Username: "alice", ModelName: "m1", Platform: "claude-code", CreatedAt: hour + 100, Type: 2, Quota: 10, PromptTokens: 5, CompletionTokens: 7},
		{UserId: 1, Username: "alice", ModelName: "m1", Platform: "claude-code", CreatedAt: hour + 200, Type: 2, Quota: 15, PromptTokens: 1, CompletionTokens: 2},
		{UserId: 1, Username: "alice", ModelName: "m1", Platform: "claude-code", CreatedAt: hour + 300, Type: 5},
		{UserId: 1, Username: "alice", ModelName: "m1", Platform: "claude-code", CreatedAt: hour - 10, Type: 2, Quota: 999, PromptTokens: 999, CompletionTokens: 999},
	}
	for _, rows := range []any{quotaRows, metricRows, logRows} {
		if err := handle.Create(rows).Error; err != nil {
			t.Fatalf("写入准备数据失败: %v", err)
		}
	}

	t.Run("GetQuotaDataByUsername", func(t *testing.T) {
		got, err := usedatastore.GetQuotaDataByUsername("alice", start, end)
		if err != nil {
			t.Fatalf("按用户名查询用量聚合失败: %v", err)
		}
		if len(got) != 1 || got[0].ModelName != "m1" || got[0].CreatedAt != hour || got[0].Count != 5 || got[0].FailCount != 3 || got[0].Quota != 50 || got[0].TokenUsed != 500 {
			t.Fatalf("按用户名查询用量聚合的结果不对: %+v", got)
		}
	})

	t.Run("GetQuotaDataByUserId", func(t *testing.T) {
		got, err := usedatastore.GetQuotaDataByUserId(1, start, end)
		if err != nil {
			t.Fatalf("按用户 ID 查询用量聚合失败: %v", err)
		}
		if len(got) != 1 || got[0].ModelName != "m1" || got[0].CreatedAt != hour || got[0].Count != 5 || got[0].FailCount != 3 || got[0].Quota != 50 || got[0].TokenUsed != 500 {
			t.Fatalf("按用户 ID 查询用量聚合的结果不对: %+v", got)
		}
	})

	t.Run("GetQuotaDataGroupByUser", func(t *testing.T) {
		got, err := usedatastore.GetQuotaDataGroupByUser(start, end)
		if err != nil {
			t.Fatalf("按用户汇总用量失败: %v", err)
		}
		byUser := map[string]int{}
		for _, row := range got {
			byUser[row.Username] += row.Count
		}
		if len(byUser) != 2 || byUser["alice"] != 5 || byUser["bob"] != 5 {
			t.Fatalf("按用户汇总用量的结果不对: %+v", got)
		}
	})

	t.Run("DeleteQuotaDataInRange", func(t *testing.T) {
		deleted, err := usedatastore.DeleteQuotaDataInRange(context.Background(), hour+7200, hour+7200, 10)
		if err != nil || deleted != 1 {
			t.Fatalf("删除区间外的用量聚合行: 删除 %d 行，错误 %v", deleted, err)
		}
	})

	t.Run("GetPerfMetricBuckets", func(t *testing.T) {
		got, err := perfmetricsstore.GetPerfMetricBuckets("m", []string{"default"}, start, end)
		if err != nil {
			t.Fatalf("查询模型性能指标分桶失败: %v", err)
		}
		var requests int64
		for _, row := range got {
			requests += row.RequestCount
		}
		if len(got) != 2 || requests != 7 {
			t.Fatalf("查询模型性能指标分桶的结果不对: %+v", got)
		}
	})

	t.Run("RecalculateQuotaData", func(t *testing.T) {
		trackTokens, byModel, byUser := usedatastore.GetQuotaDataTrackingConfig()
		t.Cleanup(func() { usedatastore.SyncQuotaDataTrackingConfig(trackTokens, byModel, byUser) })
		usedatastore.SyncQuotaDataTrackingConfig(true, true, true)
		if err := usedatastore.RecalculateQuotaData(start, end); err != nil {
			t.Fatalf("从日志重新聚合用量失败: %v", err)
		}
		var rows []*usedatastore.QuotaData
		if err := handle.Where("created_at >= ? AND created_at <= ?", start, end).Find(&rows).Error; err != nil {
			t.Fatalf("读回重新聚合的用量失败: %v", err)
		}
		if len(rows) != 1 {
			t.Fatalf("重新聚合后区间内应有 1 行，得到 %d 行: %+v", len(rows), rows)
		}
		row := rows[0]
		if row.UserID != 1 || row.Username != "alice" || row.ModelName != "m1" || row.CreatedAt != hour || row.Count != 2 || row.FailCount != 1 || row.Quota != 25 || row.TokenUsed != 15 {
			t.Fatalf("重新聚合的结果不对: %+v", row)
		}
	})
}
