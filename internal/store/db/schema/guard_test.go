package dbschema

import (
	"io"
	"testing"
	"testing/fstest"
	"text/template"
)

// TestGuardsOnSQLite 在临时 SQLite 库上核对四个守卫函数的取值：存在与不存在两种结果，列名按整个名字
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

// TestGuardTemplateFunctionArity 核对四个守卫函数的实参个数在模板执行时同样受约束。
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
