package dialect

import (
	"strings"
	"testing"
	"time"

	"gorm.io/gorm/clause"
)

// allKinds 按固定顺序列出六个数据库种类。
var allKinds = []Kind{SQLite, MySQL, PostgreSQL, OpenGauss, Kingbase, Dameng}

func TestFor(t *testing.T) {
	families := map[Kind]Family{
		SQLite:     FamilySQLite,
		MySQL:      FamilyMySQL,
		PostgreSQL: FamilyPostgreSQL,
		OpenGauss:  FamilyPostgreSQL,
		Kingbase:   FamilyPostgreSQL,
		Dameng:     FamilyDameng,
	}
	for _, kind := range allKinds {
		d, err := For(kind)
		if err != nil {
			t.Fatalf("For(%q) 返回错误: %v", kind, err)
		}
		if d.Kind() != kind {
			t.Errorf("For(%q).Kind() = %q", kind, d.Kind())
		}
		if d.Family() != families[kind] {
			t.Errorf("For(%q).Family() = %q，应为 %q", kind, d.Family(), families[kind])
		}
	}
	for _, kind := range []Kind{"", "clickhouse", "SQLite", "mysql "} {
		if d, err := For(kind); err == nil {
			t.Errorf("For(%q) 没有报错，返回了 %T", kind, d)
		}
	}
}

func TestQuote(t *testing.T) {
	cases := []struct {
		kind  Kind
		ident string
		want  string
	}{
		{SQLite, "key", "`key`"},
		{MySQL, "group", "`group`"},
		{PostgreSQL, "model", `"model"`},
		{OpenGauss, "key", `"key"`},
		{Kingbase, "group", `"group"`},
		{Dameng, "model", `"model"`},
		{PostgreSQL, `a"b`, `"a""b"`},
		{OpenGauss, `a"b`, `"a""b"`},
		{Kingbase, `a"b`, `"a""b"`},
		{Dameng, `a"b`, `"a""b"`},
		{SQLite, "t.col", "`t.col`"},
		{PostgreSQL, "", `""`},
		{SQLite, "a`b", "`a``b`"},
		{MySQL, "a`b`c", "`a``b``c`"},
	}
	for _, c := range cases {
		d, err := For(c.kind)
		if err != nil {
			t.Fatalf("For(%q) 返回错误: %v", c.kind, err)
		}
		if got := d.Quote(c.ident); got != c.want {
			t.Errorf("%s.Quote(%q) = %q，应为 %q", c.kind, c.ident, got, c.want)
		}
	}
}

func TestMaxInsertRows(t *testing.T) {
	// 达梦的 MERGE 在机器满载时 500 行一批要 1.3–32 秒、100 行 0.1–0.4 秒，上限比其余五个库小
	// 金仓的驱动重写占位符的用时随语句的长度超线性增长，上限是 50 行。
	limits := map[Kind]int{SQLite: 500, MySQL: 500, PostgreSQL: 500, OpenGauss: 500, Kingbase: 50, Dameng: 100}
	for _, kind := range allKinds {
		d, err := For(kind)
		if err != nil {
			t.Fatalf("For(%q) 返回错误: %v", kind, err)
		}
		if got := d.MaxInsertRows(); got != limits[kind] {
			t.Errorf("%s.MaxInsertRows() = %d，应为 %d", kind, got, limits[kind])
		}
	}
}

func TestMaxBindParams(t *testing.T) {
	// 金仓的驱动重写占位符的耗时随语句文本长度的平方增长，上限比其余五个库小
	limits := map[Kind]int{SQLite: 30000, MySQL: 30000, PostgreSQL: 30000, OpenGauss: 30000, Kingbase: 3000, Dameng: 30000}
	for _, kind := range allKinds {
		d, err := For(kind)
		if err != nil {
			t.Fatalf("For(%q) 返回错误: %v", kind, err)
		}
		if got := d.MaxBindParams(); got != limits[kind] {
			t.Errorf("%s.MaxBindParams() = %d，应为 %d", kind, got, limits[kind])
		}
	}
}

// upsertBatchCases 列出自身不成立的按键写入或覆盖的批。每一批只在标出的那一处不成立。
func upsertBatchCases() []struct {
	name  string
	batch UpsertBatch
	want  string
} {
	valid := UpsertBatch{
		Table:   "t",
		Columns: []string{"key", "n", "tag"},
		Rows:    [][]any{{"k", int64(1), "a"}},
		Spec:    UpsertSpec{Key: []string{"key"}, Overwrite: []string{"tag"}},
	}
	with := func(fn func(b *UpsertBatch)) UpsertBatch {
		batch := valid
		fn(&batch)
		return batch
	}
	return []struct {
		name  string
		batch UpsertBatch
		want  string
	}{
		{"缺少表名", with(func(b *UpsertBatch) { b.Table = "" }), "表名"},
		{"没有列", with(func(b *UpsertBatch) { b.Columns = nil }), "没有列"},
		{"没有行", with(func(b *UpsertBatch) { b.Rows = nil }), "没有行"},
		{"空行", with(func(b *UpsertBatch) { b.Rows = [][]any{nil} }), "第 1 行有 0 个值"},
		{"值少于列", with(func(b *UpsertBatch) { b.Rows = [][]any{{"k", int64(1)}} }), "第 1 行有 2 个值"},
		{"值多于列", with(func(b *UpsertBatch) { b.Rows = [][]any{{"k", int64(1), "a", nil}} }), "第 1 行有 4 个值"},
		{"Key 为空", with(func(b *UpsertBatch) { b.Spec.Key = nil }), "Key"},
		{"Key 不在列里", with(func(b *UpsertBatch) { b.Spec.Key = []string{"id"} }), `列 "id"`},
		{"Overwrite 为空", with(func(b *UpsertBatch) { b.Spec.Overwrite = nil }), "要覆盖的列 Overwrite"},
		{"覆盖列不在列里", with(func(b *UpsertBatch) { b.Spec.Overwrite = []string{"name"} }), `列 "name"`},
		{"覆盖列含 Key 的列", with(func(b *UpsertBatch) { b.Spec.Overwrite = []string{"key", "tag"} }), `覆盖列 "key" 同时是唯一键 Key 的列`},
		{"Key 里的列重复", with(func(b *UpsertBatch) { b.Spec.Key = []string{"key", "key"} }), `列 "key" 在 Key 里重复`},
		{"Overwrite 里的列重复", with(func(b *UpsertBatch) { b.Spec.Overwrite = []string{"tag", "tag"} }), `列 "tag" 在 Overwrite 里重复`},
		{"列名为空", with(func(b *UpsertBatch) { b.Columns = []string{"key", "", "tag"} }), "第 2 个列名是空的"},
		{"列名重复", with(func(b *UpsertBatch) { b.Columns = []string{"key", "n", "n"} }), `列 "n" 在批里出现了多次`},
		{"取值是表达式", with(func(b *UpsertBatch) { b.Rows = [][]any{{"k", clause.Expr{SQL: "DEFAULT"}, "a"}} }), "第 1 行第 2 列的取值是表达式，只能绑定值"},
	}
}

func TestUpsertRejectsInvalidBatch(t *testing.T) {
	for _, kind := range allKinds {
		d, err := For(kind)
		if err != nil {
			t.Fatalf("For(%q) 返回错误: %v", kind, err)
		}
		for _, c := range upsertBatchCases() {
			applied, err := d.Upsert(nil, c.batch)
			if err == nil {
				t.Errorf("%s: Upsert 对不成立的批（%s）没有报错", kind, c.name)
				continue
			}
			if applied != 0 {
				t.Errorf("%s: Upsert（%s）出错时返回了 %d 行，应为 0 行", kind, c.name, applied)
			}
			if !strings.Contains(err.Error(), c.want) {
				t.Errorf("%s: Upsert（%s）报错 %q，应包含 %q", kind, c.name, err, c.want)
			}
		}
	}
}

// insertBatchCases 列出自身不成立的插入批。每一批只在标出的那一处不成立。
func insertBatchCases() []struct {
	name  string
	batch InsertBatch
	want  string
} {
	valid := InsertBatch{
		Table:   "t",
		Columns: []string{"key", "n"},
		Rows:    [][]any{{"k", int64(1)}},
		Key:     []string{"key"},
	}
	with := func(fn func(b *InsertBatch)) InsertBatch {
		batch := valid
		fn(&batch)
		return batch
	}
	return []struct {
		name  string
		batch InsertBatch
		want  string
	}{
		{"缺少表名", with(func(b *InsertBatch) { b.Table = "" }), "表名"},
		{"没有列", with(func(b *InsertBatch) { b.Columns = nil }), "没有列"},
		{"没有行", with(func(b *InsertBatch) { b.Rows = [][]any{} }), "没有行"},
		{"空行", with(func(b *InsertBatch) { b.Rows = [][]any{{}, {"k", int64(1)}} }), "第 1 行有 0 个值"},
		{"值少于列", with(func(b *InsertBatch) { b.Rows = [][]any{{"k", int64(1)}, {"k2"}} }), "第 2 行有 1 个值"},
		{"值多于列", with(func(b *InsertBatch) { b.Rows = [][]any{{"k", int64(1), "x"}} }), "第 1 行有 3 个值"},
		{"Key 为空", with(func(b *InsertBatch) { b.Key = nil }), "Key"},
		{"Key 不在列里", with(func(b *InsertBatch) { b.Key = []string{"key", "id"} }), `列 "id"`},
		{"Key 里的列重复", with(func(b *InsertBatch) { b.Key = []string{"key", "key"} }), `列 "key" 在 Key 里重复`},
		{"列名为空", with(func(b *InsertBatch) { b.Columns = []string{"key", ""} }), "第 2 个列名是空的"},
		{"列名重复", with(func(b *InsertBatch) { b.Columns = []string{"key", "key"} }), `列 "key" 在批里出现了多次`},
		{"取值是表达式", with(func(b *InsertBatch) { b.Rows = [][]any{{"k", clause.Expr{SQL: "DEFAULT"}}} }), "第 1 行第 2 列的取值是表达式，只能绑定值"},
	}
}

func TestInsertIgnoreRejectsInvalidBatch(t *testing.T) {
	for _, kind := range allKinds {
		d, err := For(kind)
		if err != nil {
			t.Fatalf("For(%q) 返回错误: %v", kind, err)
		}
		for _, c := range insertBatchCases() {
			err := d.InsertIgnore(nil, c.batch)
			if err == nil {
				t.Errorf("%s: InsertIgnore 对不成立的批（%s）没有报错", kind, c.name)
				continue
			}
			if !strings.Contains(err.Error(), c.want) {
				t.Errorf("%s: InsertIgnore（%s）报错 %q，应包含 %q", kind, c.name, err, c.want)
			}
		}
	}
}

// exprHolder 以指针形态实现 clause.Expression，用来给出「非 nil 接口里装着 nil 指针」的取值。
type exprHolder struct{ clause.Expr }

// TestIsExpression 守住取值算不算表达式的边界：GORM 会写进语句文本的取值算，nil 与可绑定的值不算。
func TestIsExpression(t *testing.T) {
	var nilExpr *exprHolder
	cases := []struct {
		name  string
		value any
		want  bool
	}{
		{"DEFAULT 表达式", clause.Expr{SQL: "DEFAULT"}, true},
		{"列", clause.Column{Name: "key"}, true},
		{"表", clause.Table{Name: "t"}, true},
		{"nil 指针形态的表达式", nilExpr, true},
		{"nil", nil, false},
		{"nil 指针", (*string)(nil), false},
		{"nil 字节串", []byte(nil), false},
		{"字节串", []byte{1}, false},
		{"时间", time.Time{}, false},
		{"字符串", "DEFAULT", false},
	}
	for _, c := range cases {
		if got := isExpression(c.value); got != c.want {
			t.Errorf("%s: isExpression = %v，应为 %v", c.name, got, c.want)
		}
	}
}

func TestTruncateRejectsEmptyTable(t *testing.T) {
	for _, kind := range allKinds {
		d, err := For(kind)
		if err != nil {
			t.Fatalf("For(%q) 返回错误: %v", kind, err)
		}
		if err := d.Truncate(nil, ""); err == nil {
			t.Errorf("%s: Truncate 对空表名没有报错", kind)
		}
	}
}
