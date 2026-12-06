package dbstore_test

import (
	"testing"

	dbstore "github.com/NookMux/NookMux/internal/store/db"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// hourBucket 是整数秒列 at 上的一小时桶。
func hourBucket(h *dbstore.Handle) clause.Column {
	return h.TimeBucket(clause.Column{Name: "at"}, 3600, 0)
}

// dayBucket 是带表名的 at 列上按天分的桶，时区偏移是负的（UTC-5）。
func dayBucket(h *dbstore.Handle) clause.Column {
	return h.TimeBucket(clause.Column{Table: "dbstore_handle_rows", Name: "at"}, 86400, -18000)
}

// handleKeyedBucket 是逐行分桶扫入的行：每行的 key 与它所在桶的起点。
type handleKeyedBucket struct {
	Key         string
	BucketStart int64
}

// statementCase 是一条取语句文本的查询：name 对应 testdata/<库>/<name>.sql 的基线，dest 给出它
// 执行时扫描的目标（纯 Go 测试只生成语句，不扫描）。
type statementCase struct {
	name  string
	build func(h *dbstore.Handle) *gorm.DB
	dest  func() any
}

// statementCases 的每条查询在 testdata/<库>/<用例>.sql 有基线：纯 Go 测试在 DryRun 会话上生成它，
// 真实库测试核对发往数据库的正是这一条。
var statementCases = []statementCase{
	// TimeBucket 的列表达式逐行进 SELECT：列名按本库方言引用，秒数与偏移写成整数字面量。
	{"time_bucket_select", func(h *dbstore.Handle) *gorm.DB {
		return h.Model(&handleRow{}).Select("?, ? AS ?", clause.Column{Name: "key"}, hourBucket(h), clause.Column{Name: "bucket_start"}).DB
	}, func() any { return &[]handleKeyedBucket{} }},
	// TimeBucket 的列表达式进 GROUP BY 与 ORDER BY：带表名的列连同表名一起引用。
	{"time_bucket_group", func(h *dbstore.Handle) *gorm.DB {
		day := dayBucket(h)
		return h.Model(&handleRow{}).Select("? AS ?, COUNT(*) AS ?", day, clause.Column{Name: "bucket_start"}, clause.Column{Name: "total"}).
			Group(day).
			Order(clause.OrderByColumn{Column: day}).
			DB
	}, func() any { return &[]handleBucket{} }},
	// Group 接受的三种形态：列名按方言引用，保留字列与带表名的列用 clause.Column，TimeBucket 的结果原样写出。
	{"group_columns", func(h *dbstore.Handle) *gorm.DB {
		return h.Model(&handleRow{}).
			Select("COUNT(*) AS ?", clause.Column{Name: "total"}).
			Group("model", clause.Column{Name: "group"}, clause.Column{Table: "dbstore_handle_rows", Name: "key"}, h.TimeBucket(clause.Column{Name: "at"}, 86400, 0)).
			DB
	}, func() any { return &[]struct{ Total int64 }{} }},
	// NullsLast 的两个排序项：先按「列 IS NULL」升序，再按列本身降序；列名连同表名按方言引用。
	{"nulls_last_desc", func(h *dbstore.Handle) *gorm.DB {
		return h.Model(&handleRow{}).NullsLast(clause.Column{Name: "amount", Table: "dbstore_handle_rows"}, true).DB
	}, func() any { return &[]handleRow{} }},
	// NullsLast 追加在已有的排序项之后，升序。
	{"nulls_last_asc", func(h *dbstore.Handle) *gorm.DB {
		return h.Model(&handleRow{}).Where(clause.Eq{Column: clause.Column{Name: "key"}, Value: "a"}).
			Order(clause.OrderByColumn{Column: clause.Column{Name: "id"}}).NullsLast(clause.Column{Name: "name"}, false).DB
	}, func() any { return &[]handleRow{} }},
	// TimeBucket 的结果是原始列表达式：NullsLast 原样写出它，不再引用。
	{"nulls_last_bucket", func(h *dbstore.Handle) *gorm.DB {
		return h.Model(&handleRow{}).NullsLast(h.TimeBucket(clause.Column{Name: "at"}, 3600, 28800), false).DB
	}, func() any { return &[]handleRow{} }},
	// Contains 的条件：列连同表名按方言引用，语句带 ESCAPE '!'。
	{"contains", func(h *dbstore.Handle) *gorm.DB {
		return h.Model(&handleRow{}).Where(dbstore.Contains(clause.Column{Name: "name", Table: "dbstore_handle_rows"}, "50%!_off")).DB
	}, func() any { return &[]handleRow{} }},
}

// TestStatementBaselines 各句柄助手与 Group 生成的语句文本逐库与基线一致：标识符的引用形式、
// IS NULL 排序项、ESCAPE 子句与占位符形态都钉在 testdata/<库>/<用例>.sql 里。
func TestStatementBaselines(t *testing.T) {
	for _, kind := range handleKinds {
		for _, c := range statementCases {
			t.Run(string(kind)+"/"+c.name, func(t *testing.T) {
				assertStatementBaseline(t, kind, c.name, c.build)
			})
		}
	}
}

// TestTimeBucketOffsetAppliesToDayBucketsOnly 时区偏移只在桶的秒数能被 86400 整除时生效，其余的桶
// 忽略偏移。
func TestTimeBucketOffsetAppliesToDayBucketsOnly(t *testing.T) {
	handle := openSQLiteHandle(t)
	column := clause.Column{Name: "at"}
	cases := []struct {
		name            string
		seconds, offset int64
		want            string
	}{
		{"一刻钟的桶忽略偏移", 900, 28800, "`at` - ((`at` + 0) % 900)"},
		{"一小时的桶忽略偏移", 3600, 28800, "`at` - ((`at` + 0) % 3600)"},
		{"一天的桶带上偏移", 86400, 28800, "`at` - ((`at` + 28800) % 86400)"},
		{"一天的桶带上负偏移", 86400, -18000, "`at` - ((`at` + -18000) % 86400)"},
		{"一周的桶带上负偏移", 604800, -18000, "`at` - ((`at` + -18000) % 604800)"},
		{"偏移为零", 86400, 0, "`at` - ((`at` + 0) % 86400)"},
	}
	for _, c := range cases {
		got := handle.TimeBucket(column, c.seconds, c.offset)
		if !got.Raw || got.Name != c.want {
			t.Errorf("%s：TimeBucket = %+v, want 原始列 %s", c.name, got, c.want)
		}
	}
}
