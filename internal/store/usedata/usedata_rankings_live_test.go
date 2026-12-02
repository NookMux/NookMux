package usedatastore_test

import (
	"cmp"
	"slices"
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

const (
	// rankingHour 是排行榜分桶用例的时间原点：一个整点（UTC 04:00），是小时桶的边界。
	rankingHour = int64(1_793_160_000)
	// rankingDayBase 是天级分桶用例的时间原点：与 rankingHour 同一时刻、十天之后，
	// 远离小时桶用例的数据。
	rankingDayBase = rankingHour + 10*86400
	// rankingHourlyWindow 是小时桶用例查询的时间区间：两个小时桶。
	rankingHourlyWindow = 2*3600 - 1
	// rankingDayOffset 是天级分桶用例的时区偏移：UTC+8。
	rankingDayOffset = 8 * 3600
)

// rankingRow 是写入主库 quota_data 的一行聚合数据。
type rankingRow struct {
	model     string
	platform  string
	createdAt int64
	tokens    int
}

// bootRankingStore 清空当前库并走生产启动路径建表，日志库与主库同库。
func bootRankingStore(t *testing.T) {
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

// dropRankingLogTables 让 LOG_SQL_DSN 所指的日志库从空库开始：按生产方式打开、
// 删除全部数据表后关闭连接，InitLogDB 随后重新打开它。
func dropRankingLogTables(t *testing.T) {
	t.Helper()

	handle, err := dbstore.ChooseDB("LOG_SQL_DSN", true)
	if err != nil {
		t.Fatalf("按生产方式打开日志库失败: %v", err)
	}
	storetest.DropAllTables(t, handle)
	sqlDB, err := handle.DB()
	if err != nil {
		t.Fatalf("取日志库连接池失败: %v", err)
	}
	if err := sqlDB.Close(); err != nil {
		t.Fatalf("关闭日志库连接失败: %v", err)
	}
}

// seedRankingRows 以 map 行把 rows 写入 handle 所指库的 quota_data，全部记在同一个用户名下。
func seedRankingRows(t *testing.T, handle *gorm.DB, rows []rankingRow) {
	t.Helper()

	for i, row := range rows {
		err := handle.Model(&usedatastore.QuotaData{}).Create(map[string]any{
			"user_id":    1,
			"username":   "ranking",
			"model_name": row.model,
			"platform":   row.platform,
			"created_at": row.createdAt,
			"token_used": row.tokens,
			"count":      1,
			"quota":      1,
			"fail_count": 0,
		}).Error
		require.NoError(t, err, "写入第 %d 行 quota_data", i+1)
	}
}

// seedRankingLogs 以 map 行把日志写入日志库，全部记在用户 1（ranking）名下。
func seedRankingLogs(t *testing.T, rows []map[string]any) {
	t.Helper()

	for i, row := range rows {
		row["user_id"], row["username"] = 1, "ranking"
		err := dbstore.LOG_DB.Model(&logstore.Log{}).Create(row).Error
		require.NoError(t, err, "写入第 %d 行日志", i+1)
	}
}

// consumeLog 是一条消费日志；tokens 是它的 prompt 与 completion token 数。
func consumeLog(model, platform string, createdAt int64, prompt, completion int) map[string]any {
	return map[string]any{
		"type":              logstore.LogTypeConsume,
		"created_at":        createdAt,
		"content":           "live seed",
		"model_name":        model,
		"platform":          platform,
		"quota":             1,
		"prompt_tokens":     prompt,
		"completion_tokens": completion,
	}
}

// errorLog 是一条错误日志：不计入 token 用量。
func errorLog(model, platform string, createdAt int64) map[string]any {
	row := consumeLog(model, platform, createdAt, 100, 100)
	row["type"], row["quota"] = logstore.LogTypeError, 0
	return row
}

// sortQuotaBuckets 把结果按（桶, 模型名）排序。查询只按桶排序，同一桶内的先后由数据库决定。
func sortQuotaBuckets(rows []usedatastore.RankingQuotaBucket) []usedatastore.RankingQuotaBucket {
	slices.SortFunc(rows, func(a, b usedatastore.RankingQuotaBucket) int {
		if a.Bucket != b.Bucket {
			return cmp.Compare(a.Bucket, b.Bucket)
		}
		return cmp.Compare(a.ModelName, b.ModelName)
	})
	return rows
}

// sortPlatformBuckets 把结果按（桶, 平台）排序，理由同 sortQuotaBuckets。
func sortPlatformBuckets(rows []usedatastore.RankingPlatformBucket) []usedatastore.RankingPlatformBucket {
	slices.SortFunc(rows, func(a, b usedatastore.RankingPlatformBucket) int {
		if a.Bucket != b.Bucket {
			return cmp.Compare(a.Bucket, b.Bucket)
		}
		return cmp.Compare(a.Platform, b.Platform)
	})
	return rows
}

// hourlyRankingRows 是小时桶用例写入库的聚合行。模型为空的行只进入平台排行，平台为空的
// 行只进入模型排行；创建时间都不落在桶边界上，分桶必须向零截断才能归入预期的小时桶。
func hourlyRankingRows() []rankingRow {
	return []rankingRow{
		{"model-a", "web", rankingHour + 59, 11},
		{"model-a", "web", rankingHour + 3599, 13},
		{"model-b", "cli", rankingHour + 100, 5},
		{"model-a", "web", rankingHour + 3600, 17},
		{"model-a", "cli", rankingHour + 7199, 19},
		{"", "web", rankingHour + 100, 999},
		{"model-a", "", rankingHour + 100, 50},
		{"model-outside", "web", rankingHour + 7200, 7},
	}
}

// wantHourlyModelBuckets 是小时桶用例预期的模型分桶结果。
var wantHourlyModelBuckets = []usedatastore.RankingQuotaBucket{
	{ModelName: "model-a", Bucket: rankingHour, Tokens: 74},
	{ModelName: "model-b", Bucket: rankingHour, Tokens: 5},
	{ModelName: "model-a", Bucket: rankingHour + 3600, Tokens: 36},
}

// wantHourlyPlatformBuckets 是小时桶用例预期的平台分桶结果。
var wantHourlyPlatformBuckets = []usedatastore.RankingPlatformBucket{
	{Platform: "cli", Bucket: rankingHour, Tokens: 5},
	{Platform: "web", Bucket: rankingHour, Tokens: 1023},
	{Platform: "cli", Bucket: rankingHour + 3600, Tokens: 19},
	{Platform: "web", Bucket: rankingHour + 3600, Tokens: 17},
}

// dayRankingRows 是天级分桶用例写入库的聚合行：两行相隔 1 秒，分处 UTC+8 两个自然日的
// 两侧（23:59:59 与次日 00:00:00），在 UTC 里属于同一天。
func dayRankingRows() []rankingRow {
	return []rankingRow{
		{"model-day", "web", rankingDayBase + 43199, 3},
		{"model-day", "web", rankingDayBase + 43200, 4},
	}
}

// dayWindow 是天级分桶用例查询的时间区间：以 rankingDayBase 所在的整点为中心的前后各一天。
var dayWindow = [2]int64{rankingDayBase - 86400, rankingDayBase + 2*86400}

// assertRankingHourlyBuckets 断言小时桶：按模型、按平台的分桶查询把 token 用量归入向零截断的
// 小时桶，模型为空或平台为空的行不参与对应的排行，时间区间外的行不参与，bucketSize 不大于 0
// 时按 3600 分桶，dayOffset 不影响小时桶。
func assertRankingHourlyBuckets(t *testing.T) {
	t.Helper()

	seedRankingRows(t, dbstore.DB, hourlyRankingRows())

	models, err := usedatastore.GetRankingQuotaBuckets(rankingHour, rankingHour+rankingHourlyWindow, 3600, 0)
	require.NoError(t, err, "GetRankingQuotaBuckets")
	assert.Equal(t, wantHourlyModelBuckets, sortQuotaBuckets(models))

	platforms, err := usedatastore.GetRankingPlatformBuckets(rankingHour, rankingHour+rankingHourlyWindow, 3600, 0)
	require.NoError(t, err, "GetRankingPlatformBuckets")
	assert.Equal(t, wantHourlyPlatformBuckets, sortPlatformBuckets(platforms))

	for _, tc := range []struct {
		name       string
		bucketSize int64
		dayOffset  int64
	}{
		{"bucketSize 不大于 0 时按 3600 分桶", 0, 0},
		{"bucketSize 为负时按 3600 分桶", -1, 0},
		{"小时桶不受 dayOffset 影响", 3600, rankingDayOffset},
	} {
		models, err := usedatastore.GetRankingQuotaBuckets(rankingHour, rankingHour+rankingHourlyWindow, tc.bucketSize, tc.dayOffset)
		require.NoError(t, err, "GetRankingQuotaBuckets（%s）", tc.name)
		assert.Equal(t, wantHourlyModelBuckets, sortQuotaBuckets(models), tc.name)
		platforms, err := usedatastore.GetRankingPlatformBuckets(rankingHour, rankingHour+rankingHourlyWindow, tc.bucketSize, tc.dayOffset)
		require.NoError(t, err, "GetRankingPlatformBuckets（%s）", tc.name)
		assert.Equal(t, wantHourlyPlatformBuckets, sortPlatformBuckets(platforms), tc.name)
	}

	assertRankingHourlyTotals(t)
}

// assertRankingHourlyTotals 断言小时桶用例的数据在查询区间内的总量排行：不分桶的总量查询同样把
// token 用量读成整数，模型为空或平台为空的行不参与对应的排行。
func assertRankingHourlyTotals(t *testing.T) {
	t.Helper()

	models, err := usedatastore.GetRankingQuotaTotals(rankingHour, rankingHour+rankingHourlyWindow)
	require.NoError(t, err, "GetRankingQuotaTotals")
	assert.Equal(t, []usedatastore.RankingQuotaTotal{
		{ModelName: "model-a", TotalTokens: 110},
		{ModelName: "model-b", TotalTokens: 5},
	}, models)

	platforms, err := usedatastore.GetRankingPlatformTotals(rankingHour, rankingHour+rankingHourlyWindow)
	require.NoError(t, err, "GetRankingPlatformTotals")
	assert.Equal(t, []usedatastore.RankingPlatformTotal{
		{Platform: "web", TotalTokens: 1040},
		{Platform: "cli", TotalTokens: 24},
	}, platforms)
}

// assertRankingDayBuckets 断言天级桶：带 dayOffset 时桶边界落在目标时区的自然日零点，
// 不带 dayOffset 时落在 UTC 零点。
func assertRankingDayBuckets(t *testing.T) {
	t.Helper()

	seedRankingRows(t, dbstore.DB, dayRankingRows())

	// UTC+8 的两个自然日：rankingDayBase 的 12 小时之前与之后各是当地一天的零点。
	localDays := []usedatastore.RankingQuotaBucket{
		{ModelName: "model-day", Bucket: rankingDayBase - 43200, Tokens: 3},
		{ModelName: "model-day", Bucket: rankingDayBase + 43200, Tokens: 4},
	}
	// 同两行在 UTC 里属于同一天。
	utcDay := []usedatastore.RankingQuotaBucket{
		{ModelName: "model-day", Bucket: rankingDayBase - 14400, Tokens: 7},
	}

	models, err := usedatastore.GetRankingQuotaBuckets(dayWindow[0], dayWindow[1], 86400, rankingDayOffset)
	require.NoError(t, err, "GetRankingQuotaBuckets（UTC+8 的天）")
	assert.Equal(t, localDays, sortQuotaBuckets(models))
	models, err = usedatastore.GetRankingQuotaBuckets(dayWindow[0], dayWindow[1], 86400, 0)
	require.NoError(t, err, "GetRankingQuotaBuckets（UTC 的天）")
	assert.Equal(t, utcDay, sortQuotaBuckets(models))

	localPlatformDays := []usedatastore.RankingPlatformBucket{
		{Platform: "web", Bucket: rankingDayBase - 43200, Tokens: 3},
		{Platform: "web", Bucket: rankingDayBase + 43200, Tokens: 4},
	}
	platforms, err := usedatastore.GetRankingPlatformBuckets(dayWindow[0], dayWindow[1], 86400, rankingDayOffset)
	require.NoError(t, err, "GetRankingPlatformBuckets（UTC+8 的天）")
	assert.Equal(t, localPlatformDays, sortPlatformBuckets(platforms))
}

// TestLiveRankingBucketsOnMainDB 排行榜的时间分桶与总量查询在当前库上执行并把桶与 token
// 用量读成整数：整数除法不截断的库走 FLOOR 分桶，截断的库直接整除，结果一致。
func TestLiveRankingBucketsOnMainDB(t *testing.T) {
	bootRankingStore(t)
	t.Logf("库：%s，整数除法%s", storetest.Current(t).Kind, truncationLabel(storetest.Current(t).Kind))

	assertRankingHourlyBuckets(t)
	assertRankingDayBuckets(t)
}

// truncationLabel 给出一种数据库的整数除法是否向零截断的文字说明。
func truncationLabel(kind storetest.Kind) string {
	switch kind {
	case storetest.KindMySQL, storetest.KindOpenGauss, storetest.KindKingbase:
		return "不截断（FLOOR 分桶）"
	}
	return "向零截断（直接整除）"
}

// TestLiveRankingBucketsOnMixedLogDB 主库与日志库是不同家族的数据库时，排行榜分桶读取
// 主库 quota_data 的结果与日志库同库时一致：日志先经 RecalculateQuotaData 按日志库自己的
// 方言分桶聚合到主库，再由主库方言的分桶查询读出。
func TestLiveRankingBucketsOnMixedLogDB(t *testing.T) {
	main := storetest.Boot(t)
	logTarget, ok := storetest.PickLogPeer(t)
	if !ok {
		t.Skip("没有与主库不同家族的其它数据库可用，跳过主库与日志库异构的分桶用例")
	}
	logTarget.Apply(t, "LOG_SQL_DSN")
	storetest.RunAsMaster(t)
	dropRankingLogTables(t)

	if err := dbmigrate.InitDB(); err != nil {
		t.Fatalf("InitDB 失败: %v", err)
	}
	if err := dbmigrate.InitLogDB(); err != nil {
		t.Fatalf("InitLogDB 失败: %v", err)
	}
	t.Logf("主库 %s（%s），日志库 %s（%s）", main.Kind, truncationLabel(main.Kind), logTarget.Kind, truncationLabel(logTarget.Kind))

	seedRankingLogs(t, []map[string]any{
		consumeLog("model-m", "web", rankingHour+59, 3, 5),
		errorLog("model-m", "web", rankingHour+70),
		consumeLog("model-n", "cli", rankingHour+100, 2, 2),
		consumeLog("model-m", "web", rankingHour+3601, 1, 1),
	})
	require.NoError(t, usedatastore.RecalculateQuotaData(rankingHour, rankingHour+rankingHourlyWindow))

	models, err := usedatastore.GetRankingQuotaBuckets(rankingHour, rankingHour+rankingHourlyWindow, 3600, 0)
	require.NoError(t, err, "GetRankingQuotaBuckets")
	assert.Equal(t, []usedatastore.RankingQuotaBucket{
		{ModelName: "model-m", Bucket: rankingHour, Tokens: 8},
		{ModelName: "model-n", Bucket: rankingHour, Tokens: 4},
		{ModelName: "model-m", Bucket: rankingHour + 3600, Tokens: 2},
	}, sortQuotaBuckets(models))
	platforms, err := usedatastore.GetRankingPlatformBuckets(rankingHour, rankingHour+rankingHourlyWindow, 3600, 0)
	require.NoError(t, err, "GetRankingPlatformBuckets")
	assert.Equal(t, []usedatastore.RankingPlatformBucket{
		{Platform: "cli", Bucket: rankingHour, Tokens: 4},
		{Platform: "web", Bucket: rankingHour, Tokens: 8},
		{Platform: "web", Bucket: rankingHour + 3600, Tokens: 2},
	}, sortPlatformBuckets(platforms))

	assertRankingDayBuckets(t)
}
