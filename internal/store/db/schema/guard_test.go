package dbschema

import (
	"database/sql"
	"io"
	"strings"
	"testing"
	"testing/fstest"
	"text/template"

	"github.com/NookMux/NookMux/internal/store/dialect"
)

// TestGuardsOnSQLite 在临时 SQLite 库上核对 hasTable、hasColumn、hasIndex 与 columnType 的取值：存在与不存在两种结果，列名按整个名字
// 比较，表里另有以被查列名结尾的列时不算这一列存在。
func TestGuardsOnSQLite(t *testing.T) {
	_, conn := openSQLiteConn(t)
	exec(t, conn, "CREATE TABLE sample_tokens (\n\tid INTEGER PRIMARY KEY,\n\treason VARCHAR(32),\n\texpired_reason TEXT\n)")
	exec(t, conn, "CREATE INDEX sample_tokens_key_idx ON sample_tokens (id)")
	exec(t, conn, "CREATE VIEW sample_tokens_view AS SELECT * FROM sample_tokens")
	g := sqliteGuards(conn)

	check := func(name string, got, want bool, err error) {
		t.Helper()
		if err != nil || got != want {
			t.Errorf("%s = %v, %v, want %v", name, got, err, want)
		}
	}
	table, err := g.HasTable("sample_tokens")
	check("hasTable sample_tokens", table, true, err)
	table, err = g.HasTable("SAMPLE_TOKENS")
	check("hasTable SAMPLE_TOKENS", table, true, err)
	table, err = g.HasTable("sample_tokens_view")
	check("hasTable sample_tokens_view", table, false, err)
	table, err = g.HasTable("nope")
	check("hasTable nope", table, false, err)

	column, err := g.HasColumn("sample_tokens", "reason")
	check("hasColumn reason", column, true, err)
	column, err = g.HasColumn("sample_tokens", "expired_reason")
	check("hasColumn expired_reason", column, true, err)
	column, err = g.HasColumn("sample_tokens", "eason")
	check("hasColumn eason", column, false, err)
	column, err = g.HasColumn("sample_tokens", "nope")
	check("hasColumn nope", column, false, err)
	column, err = g.HasColumn("nope", "reason")
	check("hasColumn nope.reason", column, false, err)

	index, err := g.HasIndex("sample_tokens", "sample_tokens_key_idx")
	check("hasIndex sample_tokens_key_idx", index, true, err)
	index, err = g.HasIndex("sample_tokens", "sample_tokens_old_idx")
	check("hasIndex sample_tokens_old_idx", index, false, err)
	index, err = g.HasIndex("nope", "sample_tokens_key_idx")
	check("hasIndex nope.sample_tokens_key_idx", index, false, err)

	types := []struct {
		table, column, want string
	}{
		{"sample_tokens", "reason", "varchar(32)"},
		{"sample_tokens", "id", "integer"},
		{"sample_tokens", "expired_reason", "text"},
		{"sample_tokens", "nope", ""},
		{"nope", "reason", ""},
	}
	for _, c := range types {
		got, err := g.columnType(c.table, c.column)
		if err != nil || got != c.want {
			t.Errorf("columnType %s.%s = %q, %v, want %q", c.table, c.column, got, err, c.want)
		}
	}
}

// TestGuardErrorsReachTemplate 核对守卫查询出错时渲染报错：守卫在执行语句的连接上求值，错误不被吞掉。
func TestGuardErrorsReachTemplate(t *testing.T) {
	_, conn := openSQLiteConn(t)
	g := sqliteGuards(conn)
	s, err := parseScript(fstest.MapFS{scriptPath("sqlite", TrackMain, 2, "change"): &fstest.MapFile{Data: []byte(script("true",
		"{{- if not (hasColumn \"nope\" \"c\")}}\nALTER TABLE nope ADD COLUMN c int\n{{- end }}"))}}, scriptPath("sqlite", TrackMain, 2, "change"))
	if err != nil {
		t.Fatalf("加载失败: %v", err)
	}
	// 表 nope 不存在时 hasColumn 返回 false，语句下发并在执行时失败：执行器不按守卫掩盖错误。
	if got := mustRender(t, s, 0, g); got != "ALTER TABLE nope ADD COLUMN c int" {
		t.Fatalf("渲染结果 = %q", got)
	}
	// 已关闭的连接上求值守卫时渲染返回带位置的错误。
	_ = conn.Close()
	if _, err := s.render(0, g); err == nil {
		t.Fatalf("守卫查询出错时渲染没有报错")
	}
}

// TestGuardTemplateFunctionArity 核对十个守卫函数的实参个数在模板执行时同样受约束。
func TestGuardTemplateFunctionArity(t *testing.T) {
	_, conn := openSQLiteConn(t)
	g := sqliteGuards(conn)
	cases := []struct {
		name string
		expr string
		want any
	}{
		{"hasTable 两个名字", "{{ hasTable \"a\" \"b\" }}", nil},
		{"hasColumn 一个名字", "{{ hasColumn \"a\" }}", nil},
		{"hasConstraint 一个名字", "{{ hasConstraint \"a\" }}", nil},
		{"columnNullable 一个名字", "{{ columnNullable \"a\" }}", nil},
		{"columnDefault 一个名字", "{{ columnDefault \"a\" }}", nil},
		{"columnCollation 一个名字", "{{ columnCollation \"a\" }}", nil},
		{"primaryKeyName 两个名字", "{{ primaryKeyName \"a\" \"b\" }}", nil},
		{"hasSequence 没有名字", "{{ hasSequence }}", nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			tpl, err := template.New("t").Funcs(g.funcs()).Parse(c.expr)
			if err != nil {
				t.Fatalf("解析模板失败: %v", err)
			}
			if err := tpl.Execute(io.Discard, nil); err == nil {
				t.Fatalf("实参个数不对的守卫调用没有报错")
			}
		})
	}
}

// TestColumnGuardsOnSQLite 在临时 SQLite 库上核对 columnNullable 与 columnDefault 的取值：列允许为空时 columnNullable
// 为 true；columnDefault 返回统一形式的默认值，没有默认值时为空串（写成 DEFAULT NULL 的列同样是没有默认值，默认值是
// 字符串 NULL 的列不是），默认值是空串时是两个单引号。只能在部分数据库上取数的守卫函数在 SQLite 上的结果：
// columnCollation 返回空串，hasConstraint、primaryKeyName、hasSequence 报错。
func TestColumnGuardsOnSQLite(t *testing.T) {
	_, conn := openSQLiteConn(t)
	exec(t, conn, "CREATE TABLE sample_tokens (\n\tid INTEGER PRIMARY KEY,\n\tname VARCHAR(32) NOT NULL,\n\tstatus INT DEFAULT 2,\n\tnote VARCHAR(32) DEFAULT 'Done',\n\tlabel VARCHAR(8) DEFAULT '',\n\tblank VARCHAR(32) DEFAULT NULL,\n\tword VARCHAR(32) DEFAULT 'NULL',\n\treason VARCHAR(32)\n)")
	g := sqliteGuards(conn)

	for _, c := range []struct {
		column string
		want   bool
	}{
		{"name", false}, {"status", true}, {"reason", true}, {"nope", false},
	} {
		if got, err := g.ColumnNullable("sample_tokens", c.column); err != nil || got != c.want {
			t.Errorf("columnNullable sample_tokens.%s = %v, %v, want %v", c.column, got, err, c.want)
		}
	}
	// 默认值去掉字符串两边的引号并转成小写；默认值是空串的列与没有默认值的列返回值不同。
	for _, c := range []struct {
		column string
		want   string
	}{
		{"status", "2"}, {"note", "done"}, {"label", "''"}, {"blank", ""}, {"word", "null"}, {"reason", ""}, {"name", ""}, {"nope", ""},
	} {
		if got, err := g.ColumnDefault("sample_tokens", c.column); err != nil || got != c.want {
			t.Errorf("columnDefault sample_tokens.%s = %q, %v, want %q", c.column, got, err, c.want)
		}
	}
	for _, column := range []string{"note", "nope"} {
		if got, err := g.ColumnCollation("sample_tokens", column); err != nil || got != "" {
			t.Errorf("columnCollation sample_tokens.%s = %q, %v, want 空串", column, got, err)
		}
	}
	for _, c := range []struct {
		name string
		call func() error
	}{
		{"hasConstraint", func() error { _, err := g.HasConstraint("sample_tokens", "c"); return err }},
		{"primaryKeyName", func() error { _, err := g.PrimaryKeyName("sample_tokens"); return err }},
		{"hasSequence", func() error { _, err := g.HasSequence("s"); return err }},
	} {
		err := c.call()
		if err == nil || !strings.Contains(err.Error(), "守卫函数 "+c.name+" 不能在 sqlite 上求值") {
			t.Errorf("%s 在 SQLite 上的结果 = %v, want 报错「守卫函数 %s 不能在 sqlite 上求值」", c.name, err, c.name)
		}
	}
}

// TestNormalizeDefault 是各库数据字典里默认值的原文统一成可以与脚本里的字面量比较的形式：转成小写，PostgreSQL 系
// 去掉末尾的类型转换，去掉字符串两边的引号；没有默认值的列与默认值是 NULL 的列都是空串——达梦上用 MODIFY … DEFAULT NULL
// 去掉默认值之后留下的文本 NULL，SQLite、PostgreSQL 系上 DEFAULT NULL 的列在字典里的文本 NULL（PostgreSQL 系可以带类型
// 转换）；MySQL 的字典里字符串默认值不带引号，文本 NULL 是默认值为字符串 NULL；默认值是空串的列返回两个单引号，与
// 没有默认值的列分得开。原文取自各库的字典视图。
//
// 去默认值的守卫是 columnDefault 的返回值不等于空字符串：默认值是空串的列上成立（要执行去默认值），没有默认值的列上
// 不成立。加空串默认值的守卫是返回值不等于两个单引号，与它相反。六种基本输入连同两个守卫的结果一并列出：
//
//	''::text、''::character varying、''、空值、'x'::text、'0'::integer
func TestNormalizeDefault(t *testing.T) {
	text := func(s string) sql.NullString { return sql.NullString{String: s, Valid: true} }
	cases := []struct {
		kind dialect.Kind
		raw  sql.NullString
		want string
		// dropDefault 是去默认值的守卫在这个输入上的结果，setEmptyDefault 是加空串默认值的守卫的结果。
		dropDefault, setEmptyDefault bool
	}{
		{dialect.PostgreSQL, text("''::text"), "''", true, false},
		{dialect.PostgreSQL, text("''::character varying"), "''", true, false},
		{dialect.Dameng, text("''"), "''", true, false},
		{dialect.PostgreSQL, sql.NullString{}, "", false, true},
		{dialect.PostgreSQL, text("'x'::text"), "x", true, true},
		{dialect.PostgreSQL, text("'0'::integer"), "0", true, true},
		{dialect.PostgreSQL, text("'Done'::pg_catalog.varchar"), "done", true, true},
		{dialect.PostgreSQL, text("''::pg_catalog.varchar"), "''", true, false},
		{dialect.PostgreSQL, text("nextval('tokens_id_seq'::regclass)"), "nextval('tokens_id_seq'::regclass)", true, true},
		{dialect.PostgreSQL, text("2"), "2", true, true},
		{dialect.PostgreSQL, text("FALSE"), "false", true, true},
		{dialect.PostgreSQL, text("NULL"), "", false, true},
		{dialect.PostgreSQL, text("NULL::character varying"), "", false, true},
		{dialect.PostgreSQL, text("'NULL'::text"), "null", true, true},
		{dialect.OpenGauss, text("''::character varying"), "''", true, false},
		{dialect.Kingbase, text("'[]'::pg_catalog.jsonb"), "[]", true, true},
		{dialect.MySQL, text(""), "''", true, false},
		{dialect.MySQL, text("Done"), "done", true, true},
		{dialect.MySQL, text("2"), "2", true, true},
		{dialect.MySQL, text("NULL"), "null", true, true},
		{dialect.MySQL, sql.NullString{}, "", false, true},
		{dialect.Dameng, text("'Done'"), "done", true, true},
		{dialect.Dameng, text("2"), "2", true, true},
		{dialect.Dameng, text("NULL"), "", false, true},
		{dialect.Dameng, text("'NULL'"), "null", true, true},
		{dialect.Dameng, sql.NullString{}, "", false, true},
		{dialect.SQLite, text("'Done'"), "done", true, true},
		{dialect.SQLite, text("''"), "''", true, false},
		{dialect.SQLite, text("NULL"), "", false, true},
		{dialect.SQLite, text("'NULL'"), "null", true, true},
		{dialect.SQLite, text("2"), "2", true, true},
		{dialect.SQLite, sql.NullString{}, "", false, true},
	}
	for _, c := range cases {
		got := normalizeDefault(c.kind, c.raw)
		if got != c.want {
			t.Errorf("normalizeDefault(%s, %q) = %q, want %q", c.kind, c.raw.String, got, c.want)
			continue
		}
		if drop, set := got != "", got != emptyDefault; drop != c.dropDefault || set != c.setEmptyDefault {
			t.Errorf("columnDefault 在 %s 的原文 %q 上的守卫：去默认值 = %v, 加空串默认值 = %v, want %v, %v", c.kind, c.raw.String, drop, set, c.dropDefault, c.setEmptyDefault)
		}
	}
}
