package dbstore_test

import (
	"strings"
	"testing"

	dbstore "github.com/NookMux/NookMux/internal/store/db"
	"github.com/NookMux/NookMux/internal/store/dialect"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// identifierQuote 是 kind 的方言引用标识符用的符号：MySQL 与 SQLite 用反引号，其余四个用双引号。
func identifierQuote(kind dialect.Kind) string {
	if kind == dialect.MySQL || kind == dialect.SQLite {
		return "`"
	}
	return "\""
}

// quotedName 给出 kind 的方言引用 name 之后的写法。
func quotedName(kind dialect.Kind, name string) string {
	q := identifierQuote(kind)
	return q + name + q
}

// selectStatement 让 tx 上的查询生成语句并返回语句文本。目标是整数列表，语句上没有模型，列名不经过模型
// 字段解析：语句里列名的引用只来自写出这条语句的方法。
func selectStatement(t *testing.T, tx *gorm.DB) string {
	t.Helper()
	result := tx.Find(&[]int64{})
	if result.Error != nil {
		t.Fatalf("生成语句失败: %v", result.Error)
	}
	sql := result.Statement.SQL.String()
	if sql == "" {
		t.Fatal("查询没有生成语句")
	}
	return sql
}

// handleStatement 让句柄上拼好的查询生成语句，写法与 selectStatement 相同。
func handleStatement(t *testing.T, handle *dbstore.Handle) string {
	t.Helper()
	return selectStatement(t, handle.DB)
}

// TestHandleSelectQuotesPlainColumnNames Select 的实参是普通名字时，六种方言生成的查询语句里这些列名都由
// 方言加引号，与列名经 ? 传入生成的语句相同；句柄作子查询时生成的列名同样带引号。
func TestHandleSelectQuotesPlainColumnNames(t *testing.T) {
	const table = "dbstore_handle_rows"
	for _, kind := range handleKinds {
		handle := openDryRunHandle(t, kind)
		want := handleStatement(t, handle.Table(table).Select("?,?", clause.Column{Name: "id"}, clause.Column{Name: "name"}))
		for _, name := range []string{"id", "name", table} {
			if !strings.Contains(want, quotedName(kind, name)) {
				t.Fatalf("%s：列名经 ? 传入生成的语句 %s 里没有带引号的 %s", kind, want, name)
			}
		}
		cases := []struct {
			name  string
			build func() *dbstore.Handle
		}{
			{"多个 string 实参", func() *dbstore.Handle { return handle.Table(table).Select("id", "name") }},
			{"[]string 实参", func() *dbstore.Handle { return handle.Table(table).Select([]string{"id", "name"}) }},
			{"string 与 []string 实参", func() *dbstore.Handle { return handle.Table(table).Select("id", []string{"name"}) }},
		}
		for _, c := range cases {
			t.Run(string(kind)+"/"+c.name, func(t *testing.T) {
				if got := handleStatement(t, c.build()); got != want {
					t.Errorf("生成的语句 = %s, want %s", got, want)
				}
			})
		}

		t.Run(string(kind)+"/作 IN 的子查询", func(t *testing.T) {
			got := handleStatement(t, handle.Model(&handleRow{}).Where("? IN (?)", clause.Column{Name: "at"}, handle.Table(table).Select("id")))
			want := "SELECT * FROM " + quotedName(kind, table) +
				" WHERE " + quotedName(kind, "at") +
				" IN (SELECT " + quotedName(kind, "id") + " FROM " + quotedName(kind, table) + ")" +
				" AND " + quotedName(kind, table) + "." + quotedName(kind, "deleted_at") + " IS NULL"
			if got != want {
				t.Errorf("生成的语句 = %s, want %s", got, want)
			}
		})
	}
}

// TestHandleDistinctQuotesPlainColumnNames Distinct 指定的列是普通名字时，六种方言生成的查询语句里列名由
// 方言加引号；去重与选列的先后不影响语句。
func TestHandleDistinctQuotesPlainColumnNames(t *testing.T) {
	const table = "dbstore_handle_rows"
	for _, kind := range handleKinds {
		handle := openDryRunHandle(t, kind)
		want := handleStatement(t, handle.Table(table).Distinct("?", clause.Column{Name: "key"}))
		for _, name := range []string{"key", table} {
			if !strings.Contains(want, quotedName(kind, name)) || !strings.Contains(want, "SELECT DISTINCT ") {
				t.Fatalf("%s：列名经 ? 传入生成的语句 %s 里没有带引号的 %s 或没有 DISTINCT", kind, want, name)
			}
		}
		cases := []struct {
			name  string
			build func() *dbstore.Handle
		}{
			{"Distinct 带列名", func() *dbstore.Handle { return handle.Table(table).Distinct("key") }},
			{"先 Select 后 Distinct", func() *dbstore.Handle { return handle.Table(table).Select("key").Distinct() }},
			{"先 Distinct 后 Select", func() *dbstore.Handle { return handle.Table(table).Distinct().Select("key") }},
		}
		for _, c := range cases {
			t.Run(string(kind)+"/"+c.name, func(t *testing.T) {
				if got := handleStatement(t, c.build()); got != want {
					t.Errorf("生成的语句 = %s, want %s", got, want)
				}
			})
		}
	}
}

// selectCase 是一组 Select 的实参，以及 Distinct 带着同一组实参的写法。
type selectCase struct {
	name  string
	query any
	args  []any
}

// TestHandleSelectPassesOtherArgumentsToGORM Select 与 Distinct 的实参带 ? 或不是普通名字时，生成的语句与
// GORM 的同名方法生成的相同；Select 之后调用 Count，生成的语句也与 GORM 相同。
func TestHandleSelectPassesOtherArgumentsToGORM(t *testing.T) {
	const table = "dbstore_handle_rows"
	cases := []selectCase{
		{"带 ? 的写法", "?, COUNT(*) AS ?", []any{clause.Column{Name: "id"}, clause.Column{Name: "total"}}},
		{"表达式", "COUNT(*)", nil},
		{"逗号连接的列清单", "id, name", nil},
		{"星号", "*", nil},
	}
	for _, kind := range handleKinds {
		session := openDryRun(t, kind).Session(&gorm.Session{DryRun: true})
		handle := dbstore.NewHandle(session, kind)
		for _, c := range cases {
			t.Run(string(kind)+"/"+c.name, func(t *testing.T) {
				want := selectStatement(t, session.Table(table).Select(c.query, c.args...))
				if got := handleStatement(t, handle.Table(table).Select(c.query, c.args...)); got != want {
					t.Errorf("Select 生成的语句 = %s, want GORM 的 %s", got, want)
				}
				distinctArgs := append([]any{c.query}, c.args...)
				want = selectStatement(t, session.Table(table).Distinct(distinctArgs...))
				if got := handleStatement(t, handle.Table(table).Distinct(distinctArgs...)); got != want {
					t.Errorf("Distinct 生成的语句 = %s, want GORM 的 %s", got, want)
				}
			})
		}
		t.Run(string(kind)+"/Count", func(t *testing.T) {
			var count int64
			want := session.Table(table).Select("id").Count(&count)
			got := handle.Table(table).Select("id").Count(&count)
			if got.Error != nil {
				t.Fatalf("生成语句失败: %v", got.Error)
			}
			if got.Statement.SQL.String() != want.Statement.SQL.String() {
				t.Errorf("Count 生成的语句 = %s, want GORM 的 %s", got.Statement.SQL.String(), want.Statement.SQL.String())
			}
		})
	}
}

// TestHandleSelectModelFieldNames Select 与 Distinct 的实参是模型字段的 Go 名字时，生成的语句与 GORM 的同名方法
// 相同：语句带模型，列名按模型字段解析，六种方言上都由方言加引号。
func TestHandleSelectModelFieldNames(t *testing.T) {
	for _, kind := range handleKinds {
		session := openDryRun(t, kind).Session(&gorm.Session{DryRun: true})
		handle := dbstore.NewHandle(session, kind)
		t.Run(string(kind)+"/Select", func(t *testing.T) {
			want := selectStatement(t, session.Model(&handleRow{}).Select("Key", "Name"))
			for _, name := range []string{"key", "name"} {
				if !strings.Contains(want, quotedName(kind, name)) {
					t.Fatalf("%s：GORM 生成的语句 %s 里没有带引号的列 %s", kind, want, name)
				}
			}
			if got := handleStatement(t, handle.Model(&handleRow{}).Select("Key", "Name")); got != want {
				t.Errorf("Select 生成的语句 = %s, want GORM 的 %s", got, want)
			}
		})
		t.Run(string(kind)+"/Distinct", func(t *testing.T) {
			want := selectStatement(t, session.Model(&handleRow{}).Distinct("Key"))
			if !strings.Contains(want, "SELECT DISTINCT "+quotedName(kind, "key")) {
				t.Fatalf("%s：GORM 生成的语句 %s 里没有带引号的去重列 key", kind, want)
			}
			if got := handleStatement(t, handle.Model(&handleRow{}).Distinct("Key")); got != want {
				t.Errorf("Distinct 生成的语句 = %s, want GORM 的 %s", got, want)
			}
		})
	}
}

// TestHandleSelectExpressionAfterPlainNames 同一条语句上先 Select、再带参数 Select（或反过来）时，后一次
// Select 生效：带参数的表达式写入 SELECT 子句之后不被先写的列清单覆盖，表达式之后重新选列时也不残留。
func TestHandleSelectExpressionAfterPlainNames(t *testing.T) {
	const table = "dbstore_handle_rows"
	for _, kind := range handleKinds {
		session := openDryRun(t, kind).Session(&gorm.Session{DryRun: true})
		handle := dbstore.NewHandle(session, kind)
		t.Run(string(kind)+"/先列清单后表达式", func(t *testing.T) {
			want := selectStatement(t, session.Table(table).Select("id").Select("?, COUNT(*) AS ?", clause.Column{Name: "a"}, clause.Column{Name: "cnt"}))
			if !strings.Contains(want, quotedName(kind, "a")) || strings.Contains(want, quotedName(kind, "id")) {
				t.Fatalf("%s：GORM 生成的语句 %s 里应当只有表达式选出的列", kind, want)
			}
			got := handleStatement(t, handle.Table(table).Select("id").Select("?, COUNT(*) AS ?", clause.Column{Name: "a"}, clause.Column{Name: "cnt"}))
			if got != want {
				t.Errorf("Select 生成的语句 = %s, want GORM 的 %s", got, want)
			}
		})
		t.Run(string(kind)+"/先表达式后列清单", func(t *testing.T) {
			want := handleStatement(t, handle.Table(table).Select("?", clause.Column{Name: "id"}))
			got := handleStatement(t, handle.Table(table).Select("?, COUNT(*) AS ?", clause.Column{Name: "a"}, clause.Column{Name: "cnt"}).Select("id"))
			if got != want {
				t.Errorf("Select 生成的语句 = %s, want GORM 的 %s", got, want)
			}
		})
	}
}

// TestHandleSelectKeepsWrittenColumns Select 指定创建、更新要写入的列时照常生效，实参可以是列名，也可以是模型
// 字段的 Go 名字：只有选中的列被写入。
func TestHandleSelectKeepsWrittenColumns(t *testing.T) {
	handle := openSQLiteHandle(t)
	if err := handle.AutoMigrate(&handleRow{}); err != nil {
		t.Fatalf("建表失败: %v", err)
	}
	name, amount := "n", int64(5)
	if err := handle.Model(&handleRow{}).Select("Key").Create(&handleRow{Key: "k", Name: &name, Amount: &amount}).Error; err != nil {
		t.Fatalf("Select 之后写入失败: %v", err)
	}
	whereKey := clause.Eq{Column: clause.Column{Name: "key"}, Value: "k"}
	readRow := func() handleRow {
		t.Helper()
		var got handleRow
		if err := handle.Model(&handleRow{}).Where(whereKey).Take(&got).Error; err != nil {
			t.Fatalf("读回写入的行失败: %v", err)
		}
		return got
	}
	if got := readRow(); got.Name != nil || got.Amount != nil {
		t.Errorf("Select 只选了 key，写入之后 name = %v, amount = %v, want 都是 NULL", got.Name, got.Amount)
	}
	if err := handle.Model(&handleRow{}).Where(whereKey).Select("Name").Updates(map[string]any{"name": "n2", "amount": 7}).Error; err != nil {
		t.Fatalf("Select 只选了 name，更新失败: %v", err)
	}
	if got := readRow(); got.Name == nil || *got.Name != "n2" || got.Amount != nil {
		t.Errorf("Select 只选了 name，更新之后 name = %v, amount = %v, want n2 与 NULL", got.Name, got.Amount)
	}
	if err := handle.Model(&handleRow{}).Where(whereKey).Select("Amount").Updates(map[string]any{"name": "n3", "amount": 9}).Error; err != nil {
		t.Fatalf("Select 只选了 amount，更新失败: %v", err)
	}
	if got := readRow(); got.Name == nil || *got.Name != "n2" || got.Amount == nil || *got.Amount != 9 {
		t.Errorf("Select 只选了 amount，更新之后 name = %v, amount = %v, want n2 与 9", got.Name, got.Amount)
	}
}
