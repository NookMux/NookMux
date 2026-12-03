package storetest_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/NookMux/NookMux/internal/store/storetest"
)

// TestBaselineTextKeepsOrder 基线文件一条语句一行，按给出的先后排列，末尾带换行；读出的语句与写入的一致。
func TestBaselineTextKeepsOrder(t *testing.T) {
	statements := []string{"SELECT 2", "SELECT 1", "SELECT 1"}
	text := baselineText(statements)
	if want := "SELECT 2\nSELECT 1\nSELECT 1\n"; text != want {
		t.Fatalf("基线文件内容 = %q, want %q", text, want)
	}
	if got := baselineStatements([]byte(text)); !slices.Equal(got, statements) {
		t.Errorf("从基线文件读出的语句 = %q, want %q", got, statements)
	}
}

// TestDiffStatementsLocatesChangedLines 差异逐行给出：基线里去掉的行与本次多出的行各占一行，带上所在一侧的行号；
// 两边一致时没有差异。
func TestDiffStatementsLocatesChangedLines(t *testing.T) {
	baseline := []string{"SELECT 1", "SELECT 2", "SELECT 3"}
	tests := []struct {
		name       string
		statements []string
		want       string
	}{
		{"完全一致", baseline, ""},
		{
			"文本不同",
			[]string{"SELECT 1", "SELECT 9", "SELECT 3"},
			"基线 3 条，本次 3 条\n- 基线第 2 行: SELECT 2\n+ 本次第 2 行: SELECT 9",
		},
		{
			"多出一条",
			[]string{"SELECT 1", "SELECT 2", "SELECT 8", "SELECT 3"},
			"基线 3 条，本次 4 条\n+ 本次第 3 行: SELECT 8",
		},
		{
			"少了一条",
			[]string{"SELECT 1", "SELECT 3"},
			"基线 3 条，本次 2 条\n- 基线第 2 行: SELECT 2",
		},
		{
			"先后颠倒",
			[]string{"SELECT 2", "SELECT 1", "SELECT 3"},
			"基线 3 条，本次 3 条\n- 基线第 1 行: SELECT 1\n+ 本次第 2 行: SELECT 1",
		},
		{
			"一条都没有记录到",
			nil,
			"基线 3 条，本次 0 条\n- 基线第 1 行: SELECT 1\n- 基线第 2 行: SELECT 2\n- 基线第 3 行: SELECT 3",
		},
	}
	for _, tt := range tests {
		if got := diffStatements(baseline, tt.statements); got != tt.want {
			t.Errorf("%s: diffStatements 的差异 = %q, want %q", tt.name, got, tt.want)
		}
	}
}

// TestRuleViolations 每条语句按六库通用的写法要求核对；引号里的文本（字符串字面量、引用起来的标识符）里的
// 同样写法不算。
func TestRuleViolations(t *testing.T) {
	tests := []struct {
		name      string
		statement string
		want      []string
	}{
		{"合规", "SELECT COALESCE(a, '') FROM t WHERE n LIKE '%x!%%' ESCAPE '!'", nil},
		{"IFNULL", "SELECT IFNULL(a, 0) FROM t", []string{"空值合并用了 IFNULL、NVL 或 NVL2，六个库通用的写法是 COALESCE"}},
		{"小写 nvl", "select nvl (a, 0) from t", []string{"空值合并用了 IFNULL、NVL 或 NVL2，六个库通用的写法是 COALESCE"}},
		{"NVL2", "SELECT NVL2(a, 1, 0) FROM t", []string{"空值合并用了 IFNULL、NVL 或 NVL2，六个库通用的写法是 COALESCE"}},
		{"双竖线", "SELECT a || b FROM t", []string{"用双竖线拼接字符串，MySQL 里它是逻辑或"}},
		{"LIKE 没有带 ESCAPE", "SELECT * FROM t WHERE n LIKE '%x%'", []string{"LIKE 出现 1 次、ESCAPE 出现 0 次，每个 LIKE 都要带 ESCAPE"}},
		{"两处 LIKE 只有一处带 ESCAPE", "SELECT * FROM t WHERE a LIKE '%x%' ESCAPE '!' AND b LIKE '%y%'", []string{"LIKE 出现 2 次、ESCAPE 出现 1 次，每个 LIKE 都要带 ESCAPE"}},
		{"NOT LIKE 也要带 ESCAPE", "SELECT * FROM t WHERE a LIKE '%x%' ESCAPE '!' AND c NOT LIKE '%y%'", []string{"LIKE 出现 2 次、ESCAPE 出现 1 次，每个 LIKE 都要带 ESCAPE"}},
		{"两处 LIKE 各带 ESCAPE", "SELECT * FROM t WHERE a LIKE '%x%' ESCAPE '!' AND b NOT LIKE '%y%' ESCAPE '!'", nil},
		{
			"多处不合要求",
			"SELECT IFNULL(a || b, 0) FROM t WHERE n LIKE '%x%'",
			[]string{"空值合并用了 IFNULL、NVL 或 NVL2，六个库通用的写法是 COALESCE", "用双竖线拼接字符串，MySQL 里它是逻辑或", "LIKE 出现 1 次、ESCAPE 出现 0 次，每个 LIKE 都要带 ESCAPE"},
		},
		{"字面量里的不算", "SELECT * FROM t WHERE n LIKE '%IFNULL(a) || NVL(b)%' ESCAPE '!' AND k = 'LIKE'", nil},
		{"引用起来的标识符里的不算", "SELECT " + "`IFNULL`" + `, "NVL2 OR a||b" FROM t`, nil},
		{"内嵌引号的字面量", "SELECT * FROM t WHERE n = 'it''s IFNULL(x)' AND m = 'a''||b'", nil},
		{"不是空值合并的同名前缀", "SELECT ifnull_x(a), mynvl(a) FROM t", nil},
		{"不是 LIKE 运算符的单词", "SELECT like_count, unlike_flag FROM t", nil},
	}
	for _, tt := range tests {
		if got := ruleViolations(tt.statement); !slices.Equal(got, tt.want) {
			t.Errorf("%s: ruleViolations(%q) = %q, want %q", tt.name, tt.statement, got, tt.want)
		}
	}
}

// TestSnapshotPath 基线文件按库分目录，文件名是用例名加 .sql。
func TestSnapshotPath(t *testing.T) {
	tests := []struct {
		kind storetest.Kind
		want string
	}{
		{storetest.KindSQLite, "testdata/snapshot/sqlite/channel_select.sql"},
		{storetest.KindDameng, "testdata/snapshot/dameng/channel_select.sql"},
	}
	for _, tt := range tests {
		if got := snapshotPath(tt.kind, "channel_select"); got != tt.want {
			t.Errorf("%s 的基线路径 = %q, want %q", tt.kind, got, tt.want)
		}
	}
	if len(snapshotCases) == 0 {
		t.Fatal("snapshotCases 为空")
	}
	seen := make(map[string]bool, len(snapshotCases))
	for _, c := range snapshotCases {
		if c.name == "" || c.seed == nil || c.query == nil {
			t.Errorf("用例 %+v 缺少名字、准备数据或查询函数", c)
		}
		if seen[c.name] {
			t.Errorf("用例名 %q 重复", c.name)
		}
		seen[c.name] = true
		if strings.Contains(c.name, " ") || strings.Contains(c.name, "/") {
			t.Errorf("用例名 %q 不能含空格或斜杠：它是基线的文件名", c.name)
		}
	}
}
