package dbschema

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	dbstore "github.com/NookMux/NookMux/internal/store/db"
	"github.com/NookMux/NookMux/internal/store/dialect"
)

// sampleScripts 读取测试数据目录里的示例脚本；读不出来或通不过加载核对时判测试失败。
func sampleScripts(t *testing.T) *Scripts {
	t.Helper()
	scripts, err := LoadScripts(os.DirFS("testdata/scripts"))
	if err != nil {
		t.Fatalf("读取示例脚本失败: %v", err)
	}
	return scripts
}

// scriptPath 给出一个脚本在脚本目录里的路径。
func scriptPath(dir string, track Track, number int, name string) string {
	return fmt.Sprintf("%s/%s/%04d_%s.sql", dir, track, number, name)
}

// script 把 statements 拼成一个脚本：rollbackSafe 是 -- @rollback_safe 声明的值，每条语句前面有一行标记。
func script(rollbackSafe string, statements ...string) string {
	var sb strings.Builder
	if rollbackSafe != "" {
		sb.WriteString("-- @rollback_safe " + rollbackSafe + "\n")
	}
	for _, statement := range statements {
		sb.WriteString("-- @statement\n")
		sb.WriteString(statement)
		sb.WriteString("\n")
	}
	return sb.String()
}

// loadOne 把一个脚本放进 dir 目录的 main 轨道，返回加载它的错误。
func loadOne(dir string, number int, name, body string) error {
	fsys := fstest.MapFS{scriptPath(dir, TrackMain, number, name): &fstest.MapFile{Data: []byte(body)}}
	_, err := LoadScripts(fsys)
	return err
}

// loadErr 同 loadOne，脚本被接受或者报错信息不含 want 时判测试失败。
func loadErr(t *testing.T, dir string, body, want string) {
	t.Helper()
	err := loadOne(dir, 2, "change", body)
	switch {
	case err == nil:
		t.Errorf("目录 %s：脚本被接受，期望报错 %q\n%s", dir, want, body)
	case !strings.Contains(err.Error(), want):
		t.Errorf("目录 %s：报错 %q，期望包含 %q", dir, err, want)
	}
}

// loadOK 同 loadOne，脚本被拒绝时判测试失败。
func loadOK(t *testing.T, dir string, number int, name, body string) {
	t.Helper()
	if err := loadOne(dir, number, name, body); err != nil {
		t.Errorf("%s：脚本被拒绝：%v", name, err)
	}
}

// TestLoadSampleScripts 读取测试数据目录里的示例脚本，核对六个数据库种类、两条轨道上实际执行的脚本序列：
// 种类目录里没有的脚本取方言家族目录里的那一份，种类目录里的同版本脚本覆盖家族目录里的那一份。
func TestLoadSampleScripts(t *testing.T) {
	scripts := sampleScripts(t)
	cases := []struct {
		kind  dialect.Kind
		track Track
		want  []string
	}{
		{dialect.SQLite, TrackMain, []string{"1:sample_init:sqlite", "2:sample_guarded:sqlite"}},
		{dialect.SQLite, TrackLog, []string{"1:sample_init:sqlite"}},
		{dialect.MySQL, TrackMain, []string{"1:sample_init:mysql", "2:sample_guarded:mysql"}},
		{dialect.MySQL, TrackLog, []string{"1:sample_init:mysql"}},
		{dialect.PostgreSQL, TrackMain, []string{"1:sample_init:postgres", "2:sample_guarded:postgres"}},
		{dialect.OpenGauss, TrackMain, []string{"1:sample_init:postgres", "2:sample_guarded:postgres"}},
		// 金仓目录里的版本 2 覆盖 postgres 目录里的版本 2。
		{dialect.Kingbase, TrackMain, []string{"1:sample_init:postgres", "2:sample_guarded:kingbase"}},
		{dialect.PostgreSQL, TrackLog, []string{"1:sample_init:postgres"}},
		{dialect.OpenGauss, TrackLog, []string{"1:sample_init:postgres"}},
		{dialect.Kingbase, TrackLog, []string{"1:sample_init:postgres"}},
		{dialect.Dameng, TrackMain, []string{"1:sample_init:dameng", "2:sample_guarded:dameng"}},
		{dialect.Dameng, TrackLog, []string{"1:sample_init:dameng"}},
	}
	for _, c := range cases {
		var got []string
		for _, s := range scripts.scripts[c.kind][c.track] {
			got = append(got, fmt.Sprintf("%d:%s:%s", s.Version, s.Name, s.Dir))
			// 六个版本 2 的示例脚本都含破坏性语句，其余示例脚本只增加结构。
			if want := !strings.HasSuffix(s.Path, "/main/0002_sample_guarded.sql"); s.RollbackSafe != want {
				t.Errorf("%s：%s 的 rollback_safe = %v, want %v", c.kind, s.Path, s.RollbackSafe, want)
			}
			if !checksumHex.MatchString(s.Checksum) {
				t.Errorf("%s：%s 的校验和不合法", c.kind, s.Path)
			}
		}
		if !slices.Equal(got, c.want) {
			t.Errorf("%s 库的 %s 轨道：脚本序列 = %q, want %q", c.kind, c.track, got, c.want)
		}
	}
}

// TestLoadAcceptsRepeatableStatements 是加载核对接受的写法：带 IF NOT EXISTS 或 IF EXISTS 的语句，整条处在
// 守卫之内的语句，以及首行是注释、else 分支、嵌套守卫、columnType 比较这些正样例。
func TestLoadAcceptsRepeatableStatements(t *testing.T) {
	cases := []struct {
		name string
		dir  string
		body string
	}{
		{"建表带 IF NOT EXISTS", "postgres", script("true", "CREATE TABLE IF NOT EXISTS t (a int)")},
		{"删表带 IF EXISTS", "mysql", script("false", "DROP TABLE IF EXISTS t")},
		{"建索引带 IF NOT EXISTS", "postgres", script("true", "CREATE UNIQUE INDEX IF NOT EXISTS i ON t (a)")},
		{"删索引带 IF EXISTS", "dameng", script("false", "DROP INDEX IF EXISTS i")},
		{"加列带 IF NOT EXISTS", "sqlite", script("true", "ALTER TABLE t ADD COLUMN IF NOT EXISTS c int")},
		{"首行是注释的带修饰语句", "postgres", script("true", "-- 给表 t 加列\nALTER TABLE t ADD COLUMN IF NOT EXISTS c int")},
		{"守卫之内的加列", "sqlite", script("true", "{{- if not (hasColumn \"t\" \"c\")}}\nALTER TABLE t ADD COLUMN c int\n{{- end }}")},
		{"守卫之内的加列前面有注释", "mysql", script("true", "-- 没有加列的 IF NOT EXISTS 写法\n{{- if not (hasColumn \"t\" \"c\")}}\nALTER TABLE t ADD COLUMN c varchar(10)\n{{- end }}")},
		{"守卫之内的删列用肯定形式", "mysql", script("false", "{{- if hasColumn \"t\" \"c\"}}\nALTER TABLE t DROP COLUMN c\n{{- end }}")},
		{"守卫之内的删索引用肯定形式", "mysql", script("false", "{{if hasIndex \"t\" \"i\"}}\nALTER TABLE t DROP INDEX i\n{{end}}")},
		{"守卫之内的建索引", "mysql", script("true", "{{if not (hasIndex \"t\" \"i\")}}\nCREATE INDEX i ON t (c)\n{{end}}")},
		{"守卫之内用 ALTER TABLE 建索引", "mysql", script("true", "{{if not (hasIndex \"t\" \"i\")}}\nALTER TABLE t ADD INDEX i (c)\n{{end}}")},
		{"else 分支里的语句", "postgres", script("false", "{{if hasColumn \"t\" \"c\"}}\nALTER TABLE t DROP COLUMN c\n{{else}}\nALTER TABLE t ADD COLUMN c int\n{{end}}")},
		{"else if 分支里的语句", "postgres", script("false", "{{if hasColumn \"t\" \"c\"}}\nALTER TABLE t DROP COLUMN c\n{{else if hasTable \"t\"}}\nALTER TABLE t ADD COLUMN c int\n{{end}}")},
		{"嵌套的守卫", "postgres", script("true", "{{- if hasTable \"t\"}}\n{{- if not (hasColumn \"t\" \"c\")}}\nALTER TABLE t ADD COLUMN c int\n{{- end }}\n{{- end }}")},
		{"columnType 的 eq 比较", "postgres", script("false", "{{- if eq (columnType \"t\" \"c\") \"character varying(32)\"}}\nALTER TABLE t ALTER COLUMN c TYPE varchar(64)\n{{- end }}")},
		{"columnType 的 ne 比较", "postgres", script("false", "{{- if ne (columnType \"t\" \"c\") \"text\"}}\nALTER TABLE t ALTER COLUMN c TYPE text\n{{- end }}")},
		{"columnType 比较的实参顺序颠倒", "postgres", script("false", "{{- if eq \"varchar(32)\" (columnType \"t\" \"c\")}}\nALTER TABLE t ALTER COLUMN c TYPE varchar(64)\n{{- end }}")},
		{"带 not 的 columnType 比较", "postgres", script("false", "{{- if not (eq (columnType \"t\" \"c\") \"text\")}}\nALTER TABLE t ALTER COLUMN c TYPE text\n{{- end }}")},
		{"达梦的改列类型语句", "dameng", script("false", "{{- if eq (columnType \"t\" \"c\") \"varchar(32)\"}}\nALTER TABLE t MODIFY c varchar(64)\n{{- end }}")},
		{"MySQL 的 CHANGE COLUMN 改列名用旧列名的肯定形式", "mysql", script("false", "{{- if hasColumn \"t\" \"old\"}}\nALTER TABLE t CHANGE COLUMN old new varchar(20)\n{{- end }}")},
		{"守卫之内的改表名", "mysql", script("false", "{{if hasTable \"t\"}}\nALTER TABLE t RENAME TO t2\n{{end}}")},
		{"守卫之内的改列名", "postgres", script("false", "{{if hasColumn \"t\" \"a\"}}\nALTER TABLE t RENAME COLUMN a TO b\n{{end}}")},
		{"用 and 连接的两个条件", "postgres", script("false", "{{if and (hasTable \"t\") (hasColumn \"t\" \"c\")}}\nALTER TABLE t DROP COLUMN c\n{{end}}")},
		{"表存在时才加列", "sqlite", script("true", "{{- if hasTable \"t\"}}\n{{- if not (hasColumn \"t\" \"c\")}}\nALTER TABLE t ADD COLUMN c int\n{{- end }}\n{{- end }}")},
		{"列存在时才建索引", "mysql", script("true", "{{- if hasColumn \"t\" \"c\"}}\n{{- if not (hasIndex \"t\" \"i\")}}\nCREATE INDEX i ON t (c)\n{{- end }}\n{{- end }}")},
		{"按另一列的类型决定是否加列", "sqlite", script("true", "{{- if eq (columnType \"t\" \"old\") \"varchar(32)\"}}\n{{- if not (hasColumn \"t\" \"new\")}}\nALTER TABLE t ADD COLUMN new varchar(64)\n{{- end }}\n{{- end }}")},
		{"MySQL 的 ADD UNIQUE INDEX", "mysql", script("true", "{{- if not (hasIndex \"t\" \"i\")}}\nALTER TABLE t ADD UNIQUE INDEX i (c)\n{{- end }}")},
		{"守卫之内的删表", "postgres", script("false", "{{- if hasTable \"t\"}}\nDROP TABLE t\n{{- end }}")},
		{"带 IF EXISTS 的删列", "postgres", script("false", "ALTER TABLE t DROP COLUMN IF EXISTS c")},
		{"hasTable 守卫之内的建表", "sqlite", script("true", "{{if not (hasTable \"t\")}}\nCREATE TABLE t (a int, b varchar(10))\n{{end}}")},
		{"语句里带引用符的标识符", "postgres", script("true", "{{- if not (hasColumn \"t\" \"c\")}}\nALTER TABLE \"t\" ADD COLUMN \"c\" int\n{{- end }}")},
		{"语句里带限定的表名", "postgres", script("true", "{{- if not (hasColumn \"t\" \"c\")}}\nALTER TABLE public.t ADD COLUMN c int\n{{- end }}")},
		{"字符串字面量里有分号与两个短横线", "postgres", script("true", "{{- if not (hasColumn \"t\" \"c\")}}\nALTER TABLE t ADD COLUMN c varchar(10) DEFAULT 'a;b--c'\n{{- end }}")},
		{"块注释与含分号的行注释", "postgres", script("true", "/* 块注释 ; */\n-- 行注释 ;\nCREATE TABLE IF NOT EXISTS t (a int)")},
		{"MySQL 的 DROP INDEX 带表名", "mysql", script("false", "{{if hasIndex \"t\" \"i\"}}\nDROP INDEX i ON t\n{{end}}")},
		{"MySQL 的建表语句带表选项", "mysql", script("true", "CREATE TABLE IF NOT EXISTS t (a int) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4")},
		{"PostgreSQL 的删表语句带 CASCADE", "postgres", script("false", "DROP TABLE IF EXISTS t CASCADE")},
		{"PostgreSQL 的部分索引", "postgres", script("true", "CREATE INDEX IF NOT EXISTS i ON t (a) WHERE b IS NULL")},
		{"PostgreSQL 的建索引语句指定访问方法", "postgres", script("true", "CREATE INDEX IF NOT EXISTS i ON t USING gin (a)")},
		{"守卫之内的建索引语句指定访问方法", "postgres", script("true", "{{- if not (hasIndex \"t\" \"i\")}}\nCREATE INDEX i ON t USING gist (a)\n{{- end }}")},
		{"指定访问方法与运算符类的部分索引", "postgres", script("true", "CREATE INDEX IF NOT EXISTS i ON t USING gin (a jsonb_path_ops) WHERE b IS NULL")},
		{"表名与访问方法写成带引用符的标识符", "postgres", script("true", "CREATE INDEX IF NOT EXISTS i ON \"t\" USING \"gin\" (a)")},
		{"MySQL 的加列语句带默认值与注释", "mysql", script("true", "{{- if not (hasColumn \"t\" \"c\")}}\nALTER TABLE t ADD COLUMN c varchar(10) DEFAULT 'DROP TABLE' COMMENT '改列'\n{{- end }}")},
		{"columnType 守卫之内的改类型语句", "mysql", script("false", "{{if eq (columnType \"t\" \"c\") \"varchar(32)\"}}\nALTER TABLE t MODIFY COLUMN c varchar(64)\n{{end}}")},
		{"if 与 else 分支各有一条语句", "postgres", script("false", "{{if hasColumn \"t\" \"c\"}}\nALTER TABLE t DROP COLUMN c\n{{else}}\nALTER TABLE t ADD COLUMN c int\n{{end}}")},
		{"else if 的两个分支各有一条语句", "postgres", script("false", "{{if hasColumn \"t\" \"c\"}}\nALTER TABLE t DROP COLUMN c\n{{else if hasTable \"t\"}}\nALTER TABLE t ADD COLUMN c int\n{{end}}")},
		{"建表语句的默认值是分号", "postgres", script("true", "CREATE TABLE IF NOT EXISTS t (a varchar(10) DEFAULT ';')")},
		{"建表语句的默认值是左括号", "postgres", script("true", "CREATE TABLE IF NOT EXISTS t (a varchar(10) DEFAULT '(')")},
		{"建表语句的默认值是右括号与逗号", "postgres", script("true", "CREATE TABLE IF NOT EXISTS t (a varchar(10) DEFAULT ')', b varchar(10) DEFAULT ',')")},
		{"加列语句的默认值是括号", "mysql", script("true", "{{- if not (hasColumn \"t\" \"c\")}}\nALTER TABLE t ADD COLUMN c varchar(10) DEFAULT '('\n{{- end }}")},
		{"条件外面带括号", "postgres", script("false", "{{- if (hasColumn \"t\" \"c\")}}\nALTER TABLE t DROP COLUMN c\n{{- end }}")},
		{"not 与条件外面都带括号", "mysql", script("true", "{{- if (not (hasColumn \"t\" \"c\"))}}\nALTER TABLE t ADD COLUMN c int\n{{- end }}")},
		{"MySQL 的建表语句带等号两侧有空格的表选项", "mysql", script("true", "CREATE TABLE IF NOT EXISTS t (a int) ENGINE = InnoDB AUTO_INCREMENT = 3")},
		{"PostgreSQL 的建表语句带存储参数", "postgres", script("true", "CREATE TABLE IF NOT EXISTS t (a int) WITH (fillfactor = 70)")},
		{"PostgreSQL 的建表语句带 ON COMMIT DROP", "postgres", script("true", "CREATE TABLE IF NOT EXISTS t (a int) ON COMMIT DROP")},
		{"守卫之内的建表语句带 ON COMMIT PRESERVE ROWS", "postgres", script("true", "{{- if not (hasTable \"t\")}}\nCREATE TABLE t (a int) ON COMMIT PRESERVE ROWS\n{{- end }}")},
		{"PostgreSQL 的建索引语句带存储参数与条件", "postgres", script("true", "CREATE INDEX IF NOT EXISTS i ON t USING gin (a) WITH (fastupdate = off) WHERE b IS NULL")},
		{"PostgreSQL 的删表语句带 RESTRICT", "postgres", script("false", "DROP TABLE IF EXISTS t RESTRICT")},
		{"PostgreSQL 的删索引语句带 CASCADE", "postgres", script("false", "DROP INDEX IF EXISTS i CASCADE")},
		{"加列语句的类型带长度与小数位、默认值带括号", "postgres", script("true", "ALTER TABLE t ADD COLUMN IF NOT EXISTS c numeric(10, 2) DEFAULT (0)")},
		{"行尾只有 -- 的注释", "postgres", "-- @rollback_safe true\n--\n-- @statement\n--\nCREATE TABLE IF NOT EXISTS t (a int) -- 说明 --\n--"},
		{"头部的行注释后面是制表符", "postgres", "-- @rollback_safe true\n--\t说明：-- 的后面是制表符\n-- @statement\nCREATE TABLE IF NOT EXISTS t (a int)"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) { loadOK(t, c.dir, 2, "change", c.body) })
	}
}

// TestLoadRejectsNonRepeatableStatements 是加载核对拒绝的写法：版本 2 起的语句块必须可以重复执行，首词
// 只能是 CREATE、ALTER、DROP，守卫之外不得夹带语句，mysql 与 dameng 目录另有各自的限制。
func TestLoadRejectsNonRepeatableStatements(t *testing.T) {
	cases := []struct {
		name string
		dir  string
		body string
		want string
	}{
		{"既不处在守卫之内也不带修饰的建表", "postgres", script("true", "CREATE TABLE t (a int)"), "既不处在守卫之内，也不带 IF NOT EXISTS 或 IF EXISTS"},
		{"既不处在守卫之内也不带修饰的加列", "sqlite", script("true", "ALTER TABLE t ADD COLUMN c int"), "既不处在守卫之内，也不带 IF NOT EXISTS 或 IF EXISTS"},
		{"既不处在守卫之内也不带修饰的删表", "postgres", script("true", "DROP TABLE t"), "既不处在守卫之内，也不带 IF NOT EXISTS 或 IF EXISTS"},
		{"既不处在守卫之内也不带修饰的删索引", "postgres", script("true", "DROP INDEX i"), "既不处在守卫之内，也不带 IF NOT EXISTS 或 IF EXISTS"},
		{"守卫之外夹带语句", "postgres", script("true", "{{- if not (hasColumn \"t\" \"c\")}}\nALTER TABLE t ADD COLUMN c int\n{{- end }}\nCREATE INDEX IF NOT EXISTS i ON t (c)"), "守卫之外不得再出现语句"},
		{"守卫之前夹带语句", "postgres", script("true", "CREATE INDEX IF NOT EXISTS i ON t (c)\n{{- if hasIndex \"t\" \"i\"}}\nDROP INDEX i\n{{- end }}"), "守卫之外不得再出现语句"},
		{"mysql 目录里不带守卫的 RENAME TABLE", "mysql", script("true", "RENAME TABLE t TO t2"), "必须整条写在守卫之内"},
		{"postgres 目录里的搬运数据语句", "postgres", script("false", "INSERT INTO t (a) SELECT b FROM u"), "只能写在 sqlite 目录的脚本里"},
		{"postgres 目录里的保留自增计数语句", "postgres", script("false", "UPDATE sqlite_sequence SET seq = 10 WHERE name = 't'"), "只能写在 sqlite 目录的脚本里"},
		{"首词是 DELETE", "postgres", script("true", "DELETE FROM t"), "首词只能是 CREATE、ALTER、DROP"},
		{"首词是 TRUNCATE", "postgres", script("true", "TRUNCATE t"), "首词只能是 CREATE、ALTER、DROP"},
		{"首行是注释的 RENAME TABLE 也不带守卫", "mysql", script("true", "-- 改名\nRENAME TABLE t TO t2"), "必须整条写在守卫之内"},
		{"首行是注释、语句不处在守卫之内", "postgres", script("true", "-- 建表\nCREATE TABLE t (a int)"), "既不处在守卫之内，也不带 IF NOT EXISTS 或 IF EXISTS"},
		{"mysql 目录里的 DROP INDEX IF EXISTS", "mysql", script("true", "DROP INDEX IF EXISTS i ON t"), "必须整条写在守卫之内"},
		{"mysql 目录里不带守卫的加列", "mysql", script("true", "ALTER TABLE t ADD COLUMN IF NOT EXISTS c int"), "必须整条写在守卫之内"},
		{"mysql 目录里不带守卫的建索引", "mysql", script("true", "CREATE INDEX IF NOT EXISTS i ON t (c)"), "必须整条写在守卫之内"},
		{"mysql 目录里不带守卫的 DROP INDEX", "mysql", script("true", "DROP INDEX i ON t"), "必须整条写在守卫之内"},
		{"mysql 目录里不带守卫的加约束语句", "mysql", script("true", "ALTER TABLE t ADD CONSTRAINT uq UNIQUE (a)"), "必须整条写在守卫之内"},
		{"守卫之内的设置非空", "postgres", script("false", "{{if hasColumn \"t\" \"c\"}}\nALTER TABLE t ALTER COLUMN c SET NOT NULL\n{{end}}"), "守卫没有判断它操作的对象"},
		{"不带 TYPE 的 ALTER COLUMN", "postgres", script("true", "ALTER TABLE t ALTER COLUMN c SET DEFAULT 1"), "既不处在守卫之内，也不带 IF NOT EXISTS 或 IF EXISTS"},
		{"多子句改表语句的守卫只判断表", "mysql", script("false", "{{if hasTable \"t\"}}\nALTER TABLE t ADD COLUMN a int, ADD COLUMN b int\n{{end}}"), "守卫没有判断它操作的对象"},
		{"postgres 目录里的多子句改表语句", "postgres", script("false", "{{if hasTable \"t\"}}\nALTER TABLE t ADD COLUMN a int, ADD COLUMN b int\n{{end}}"), "只能写在 mysql 目录的脚本里"},
		{"dameng 目录里的多子句改表语句", "dameng", script("false", "{{if hasTable \"t\"}}\nALTER TABLE t MODIFY a varchar(64), ADD COLUMN b int\n{{end}}"), "只能写在 mysql 目录的脚本里"},
		{"删索引语句带两个索引", "postgres", script("true", "DROP INDEX IF EXISTS a, b"), "一条语句只带一个子句"},
		{"dameng 目录里的 ALTER TABLE DROP INDEX", "dameng", script("true", "{{if hasIndex \"t\" \"i\"}}\nALTER TABLE t DROP INDEX i\n{{end}}"), "达梦上 ALTER TABLE … DROP INDEX 是语法错误"},
		{"dameng 目录里的 ALTER TABLE DROP INDEX IF EXISTS", "dameng", script("true", "ALTER TABLE t DROP INDEX IF EXISTS i"), "达梦上 ALTER TABLE … DROP INDEX 是语法错误"},
		{"不认识的 CREATE 形式", "postgres", script("true", "CREATE VIEW v AS SELECT 1"), "不认识 CREATE VIEW"},
		{"不认识的 DROP 形式", "postgres", script("true", "DROP VIEW IF EXISTS v"), "不认识 DROP VIEW"},
		{"不认识的 ALTER 形式", "postgres", script("true", "ALTER INDEX i REBUILD"), "只认识 ALTER TABLE 与 ALTER SEQUENCE 语句"},
		{"语句带末尾分号", "postgres", script("true", "CREATE TABLE IF NOT EXISTS t (a int);"), "脚本里的语句不带分号"},
		{"语句块里没有语句", "postgres", script("true", "-- 只有注释"), "语句块里没有语句"},
		{"语句被模板写法拆开", "postgres", script("true", "ALTER TABLE t ADD {{if hasTable \"t\"}}COLUMN{{end}} c int"), "ADD 子句没有对象"},
		{"一个语句块里有两条建表语句", "mysql", script("true", "CREATE TABLE IF NOT EXISTS t2 (a int) CREATE TABLE IF NOT EXISTS t3 (b int)"), "一个语句块里只能有一条语句"},
		{"一个语句块里有两条删表语句", "postgres", script("true", "DROP TABLE IF EXISTS t2 DROP TABLE IF EXISTS t3"), "一个语句块里只能有一条语句"},
		{"建表语句后面跟着改表语句", "mysql", script("true", "CREATE TABLE IF NOT EXISTS t2 (a int) ALTER TABLE t2 ADD COLUMN b int"), "一个语句块里只能有一条语句"},
		{"建索引语句后面跟着第二条建索引语句", "postgres", script("true", "CREATE INDEX IF NOT EXISTS a ON t (c) CREATE INDEX IF NOT EXISTS b ON t (c)"), "一个语句块里只能有一条语句"},
		{"删索引语句后面跟着删表语句", "postgres", script("true", "DROP INDEX IF EXISTS a DROP TABLE IF EXISTS t"), "一个语句块里只能有一条语句"},
		{"改表语句带两个子句、中间没有逗号", "mysql", script("true", "{{if hasTable \"t\"}}\nALTER TABLE t ADD COLUMN a int DROP COLUMN b int\n{{end}}"), "一个语句块里只能有一条语句"},
		{"守卫之内的两条语句", "mysql", script("true", "{{- if not (hasColumn \"t\" \"a\")}}\nALTER TABLE t ADD COLUMN a int\nALTER TABLE t ADD COLUMN b int\n{{- end }}"), "一个语句块里只能有一条语句"},
		{"建表语句的左括号没有闭合", "postgres", script("true", "CREATE TABLE IF NOT EXISTS t (a int"), "括号不配对"},
		{"建表语句没有列清单", "postgres", script("true", "CREATE TABLE IF NOT EXISTS t"), "建表语句在表名后面没有列清单的左括号"},
		{"建索引语句没有列清单", "postgres", script("true", "CREATE INDEX IF NOT EXISTS i ON t USING gin"), "建索引语句在表名后面没有列清单的左括号"},
		{"建索引语句在表名后面直接写访问方法", "postgres", script("true", "CREATE INDEX IF NOT EXISTS i ON t gin (a)"), "建索引语句在表名后面没有列清单的左括号：表名后面只能再写 USING <访问方法>"},
		{"USING 后面没有访问方法", "postgres", script("true", "CREATE INDEX IF NOT EXISTS i ON t USING (a)"), "USING 后面缺少访问方法的名字"},
		{"USING 后面的访问方法是字符串字面量", "postgres", script("true", "CREATE INDEX IF NOT EXISTS i ON t USING 'gin' (a)"), "USING 后面缺少访问方法的名字"},
		{"建表语句多一个右括号", "postgres", script("true", "CREATE TABLE IF NOT EXISTS t (a int))"), "括号不配对"},
		{"改列类型语句的括号没有闭合", "postgres", script("true", "{{- if ne (columnType \"t\" \"c\") \"text\"}}\nALTER TABLE t ALTER COLUMN c TYPE numeric(10,2\n{{- end }}"), "括号不配对"},
		{"默认值后面的逗号带出第二个子句", "mysql", script("false", "{{if hasTable \"t\"}}\nALTER TABLE t ADD COLUMN c varchar(10) DEFAULT '(', ADD COLUMN d int\n{{end}}"), "守卫没有判断它操作的对象"},
		{"以字符串字面量写出的首词", "postgres", script("true", "'CREATE' TABLE t (a int)"), "首词只能是 CREATE、ALTER、DROP"},
		{"关键字的位置是字符串字面量", "postgres", script("true", "CREATE 'TABLE' t (a int)"), "加载核对不认识 CREATE"},
		{"关键字的位置是带引用符的标识符", "postgres", script("true", "CREATE \"TABLE\" t (a int)"), "加载核对不认识 CREATE"},
		{"并列的两个守卫各有一条语句", "mysql", script("true", "{{if not (hasColumn \"t\" \"c\")}}\nALTER TABLE t ADD COLUMN c int\n{{end}}{{if not (hasIndex \"t\" \"i\")}}\nCREATE INDEX i ON t (c)\n{{end}}"), "一个语句块里只能有一条语句"},
		{"条件相同的两个守卫各有一条语句", "sqlite", script("true", "{{if not (hasColumn \"t\" \"c\")}}\nALTER TABLE t ADD COLUMN c int\n{{end}}{{if not (hasColumn \"t\" \"c\")}}\nALTER TABLE t ADD COLUMN c int\n{{end}}"), "一个语句块里只能有一条语句"},
		{"嵌套守卫的内外各有一条语句", "sqlite", script("true", "{{if hasTable \"t\"}}\n{{if not (hasColumn \"t\" \"c\")}}\nALTER TABLE t ADD COLUMN c int\n{{end}}\nDROP TABLE t\n{{end}}"), "一个语句块里只能有一条语句"},
		{"外层守卫之内并列的两条语句", "postgres", script("true", "{{if hasTable \"t\"}}\n{{if not (hasColumn \"t\" \"a\")}}\nALTER TABLE t ADD COLUMN a int\n{{end}}\n{{if not (hasColumn \"t\" \"b\")}}\nALTER TABLE t ADD COLUMN b int\n{{end}}\n{{end}}"), "一个语句块里只能有一条语句"},
		{"建表语句的表选项后面跟着第二条语句", "mysql", script("true", "CREATE TABLE IF NOT EXISTS t (a int) ENGINE=InnoDB ALTER TABLE t ADD COLUMN b int"), "一个语句块里只能有一条语句"},
		{"建表语句的表选项与第二条语句之间隔着注释", "mysql", script("true", "CREATE TABLE IF NOT EXISTS t (a int) ENGINE = InnoDB\n-- 注释\nDROP TABLE t"), "一个语句块里只能有一条语句"},
		{"建表语句的存储参数后面跟着第二条语句", "postgres", script("true", "CREATE TABLE IF NOT EXISTS t (a int) WITH (fillfactor = 70) ALTER TABLE t ADD COLUMN b int"), "一个语句块里只能有一条语句"},
		{"建表语句的 ON COMMIT DROP 后面跟着第二条语句", "postgres", script("true", "CREATE TABLE IF NOT EXISTS t (a int) ON COMMIT DROP DROP TABLE t"), "一个语句块里只能有一条语句"},
		{"带 CASCADE 的删表语句后面跟着第二条语句", "postgres", script("true", "DROP TABLE IF EXISTS t CASCADE CREATE INDEX IF NOT EXISTS i ON u (c)"), "一个语句块里只能有一条语句"},
		{"带 CASCADE 的删索引语句后面跟着第二条语句", "postgres", script("true", "DROP INDEX IF EXISTS i CASCADE ALTER TABLE t ADD COLUMN IF NOT EXISTS c int"), "一个语句块里只能有一条语句"},
		{"部分索引的条件后面跟着第二条语句", "postgres", script("true", "CREATE INDEX IF NOT EXISTS i ON t (a) WHERE b IS NULL DROP TABLE t"), "一个语句块里只能有一条语句"},
		{"建索引语句的存储参数后面跟着第二条语句", "postgres", script("true", "CREATE INDEX IF NOT EXISTS i ON t USING gin (a) WITH (fastupdate = off) DROP INDEX j"), "一个语句块里只能有一条语句"},
		{"守卫之内的建表语句在表选项后面跟着第二条语句", "mysql", script("true", "{{- if not (hasTable \"t\")}}\nCREATE TABLE t (a int) ENGINE=InnoDB DROP TABLE t\n{{- end }}"), "一个语句块里只能有一条语句"},
		{"守卫之内的加列语句在类型后面跟着第二条语句", "mysql", script("true", "{{- if not (hasColumn \"t\" \"c\")}}\nALTER TABLE t ADD COLUMN c int DROP TABLE t\n{{- end }}"), "一个语句块里只能有一条语句"},
		{"守卫之内的删表语句在 CASCADE 后面跟着第二条语句", "postgres", script("true", "{{- if hasTable \"t\"}}\nDROP TABLE t CASCADE DROP TABLE u\n{{- end }}"), "一个语句块里只能有一条语句"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			loadErr(t, c.dir, c.body, c.want)
		})
	}
}

// TestLoadRejectsGuardObjectMismatch 是守卫判断的对象与语句的对象不一致的反例：守卫里的表名必须与语句里的
// 表名相同，加列与删列的语句里判断列的守卫要求列名相同，建索引与删索引的语句里判断索引的守卫要求索引名
// 相同。
func TestLoadRejectsGuardObjectMismatch(t *testing.T) {
	cases := []struct {
		name string
		dir  string
		body string
	}{
		{"守卫判断另一列", "mysql", script("true", "{{- if not (hasColumn \"t\" \"another\")}}\nALTER TABLE t ADD COLUMN c int\n{{- end }}")},
		{"守卫判断另一张表的列", "mysql", script("true", "{{- if not (hasColumn \"another\" \"c\")}}\nALTER TABLE t ADD COLUMN c int\n{{- end }}")},
		{"守卫判断另一张表", "sqlite", script("true", "{{- if hasTable \"another\"}}\nALTER TABLE t DROP COLUMN c\n{{- end }}")},
		{"hasColumn 守卫之内的删列换了列", "mysql", script("false", "{{- if hasColumn \"t\" \"c\"}}\nALTER TABLE t DROP COLUMN d\n{{- end }}")},
		{"hasIndex 守卫之内的删索引换了索引", "mysql", script("false", "{{- if hasIndex \"t\" \"i\"}}\nDROP INDEX j ON t\n{{end}}")},
		{"hasIndex 守卫之内的删索引换了表", "mysql", script("false", "{{- if hasIndex \"t\" \"i\"}}\nDROP INDEX i ON u\n{{end}}")},
		{"hasIndex 守卫之内的建索引换了索引", "mysql", script("true", "{{- if not (hasIndex \"t\" \"i\")}}\nCREATE INDEX j ON t (c)\n{{end}}")},
		{"hasIndex 守卫之内的建索引换了表", "mysql", script("true", "{{- if not (hasIndex \"t\" \"i\")}}\nCREATE INDEX i ON u (c)\n{{end}}")},
		{"columnType 守卫之内的改类型换了列", "postgres", script("false", "{{- if eq (columnType \"t\" \"c\") \"text\"}}\nALTER TABLE t ALTER COLUMN d TYPE varchar(64)\n{{- end }}")},
		{"MySQL 改列名的守卫判断新列名", "mysql", script("false", "{{- if not (hasColumn \"t\" \"new\")}}\nALTER TABLE t CHANGE COLUMN old new varchar(10)\n{{- end }}")},
		{"else 分支里的语句换了表", "mysql", script("false", "{{- if hasColumn \"t\" \"c\"}}\nALTER TABLE t DROP COLUMN c\n{{else}}\nALTER TABLE u ADD COLUMN c int\n{{end}}")},
		{"嵌套的外层守卫换了表", "mysql", script("false", "{{- if hasTable \"u\"}}\n{{- if not (hasColumn \"t\" \"c\")}}\nALTER TABLE t ADD COLUMN c int\n{{- end }}\n{{- end }}")},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			loadErr(t, c.dir, c.body, "守卫判断的对象与语句的对象不一致")
		})
	}
}

// TestLoadRejectsMissingObjectGuard 是处在守卫之内的语句没有判断它操作的对象的反例：守卫判断的表必须与
// 语句的表一致，此外还要有判断它操作的列、索引或类型的那个守卫。
func TestLoadRejectsMissingObjectGuard(t *testing.T) {
	cases := []struct {
		name string
		dir  string
		body string
	}{
		{"只用 hasTable 作加列的守卫", "mysql", script("true", "{{- if hasTable \"t\"}}\nALTER TABLE t ADD COLUMN c int\n{{- end }}")},
		{"只用 hasIndex 作加列的守卫", "mysql", script("true", "{{- if not (hasIndex \"t\" \"i\")}}\nALTER TABLE t ADD COLUMN c int\n{{end}}")},
		{"只用 hasTable 作删列的守卫", "mysql", script("true", "{{- if hasTable \"t\"}}\nALTER TABLE t DROP COLUMN c\n{{- end }}")},
		{"只用 hasTable 作建索引的守卫", "mysql", script("true", "{{- if hasTable \"t\"}}\nCREATE INDEX i ON t (c)\n{{- end }}")},
		{"只用 hasColumn 作删索引的守卫", "mysql", script("true", "{{- if hasColumn \"t\" \"c\"}}\nDROP INDEX i ON t\n{{end}}")},
		{"只用 hasTable 作删索引的守卫", "mysql", script("true", "{{- if hasTable \"t\"}}\nDROP INDEX i ON t\n{{- end }}")},
		{"只用 hasColumn 作改列类型的守卫", "postgres", script("true", "{{- if hasColumn \"t\" \"c\"}}\nALTER TABLE t ALTER COLUMN c TYPE varchar(64)\n{{- end }}")},
		{"只用 hasColumn 作改列类型的守卫（达梦）", "dameng", script("false", "{{- if hasColumn \"t\" \"c\"}}\nALTER TABLE t MODIFY c varchar(64)\n{{- end }}")},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			loadErr(t, c.dir, c.body, "守卫没有判断它操作的对象")
		})
	}
}

// TestLoadRejectsGuardDirection 是守卫方向与语句不一致的反例：加列、建索引、建表用否定形式，删列、删索引、
// 删表用肯定形式，else 分支里的语句按取反之后的条件判断方向。
func TestLoadRejectsGuardDirection(t *testing.T) {
	cases := []struct {
		name string
		dir  string
		body string
	}{
		{"加列的守卫用肯定形式", "sqlite", script("true", "{{- if hasColumn \"t\" \"c\"}}\nALTER TABLE t ADD COLUMN c int\n{{- end }}")},
		{"删列的守卫用否定形式", "mysql", script("false", "{{- if not (hasColumn \"t\" \"c\")}}\nALTER TABLE t DROP COLUMN c\n{{- end }}")},
		{"建索引的守卫用肯定形式", "mysql", script("true", "{{if hasIndex \"t\" \"i\"}}\nCREATE INDEX i ON t (c)\n{{end}}")},
		{"删索引的守卫用否定形式", "mysql", script("false", "{{if not (hasIndex \"t\" \"i\")}}\nDROP INDEX i ON t\n{{end}}")},
		{"建表的守卫用肯定形式", "sqlite", script("true", "{{if hasTable \"t\"}}\nCREATE TABLE t (a int)\n{{end}}")},
		{"删表的守卫用否定形式", "postgres", script("false", "{{if not (hasTable \"t\")}}\nDROP TABLE t\n{{end}}")},
		{"else 分支里加列的守卫用肯定形式", "postgres", script("false", "{{if not (hasColumn \"t\" \"c\")}}\nALTER TABLE t DROP COLUMN c\n{{else}}\nALTER TABLE t ADD COLUMN c int\n{{end}}")},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			loadErr(t, c.dir, c.body, "守卫方向与语句不一致")
		})
	}
}

// TestLoadRejectsTemplateSyntax 是模板写法的白名单的反例：语句块里只允许 if、else、end 与四个守卫函数，
// 实参必须是字符串字面量，columnType 只能出现在比较里，语句正文里不得出现模板写法。
func TestLoadRejectsTemplateSyntax(t *testing.T) {
	cases := []struct {
		name string
		body string
		want string
	}{
		{"单独的守卫调用", script("true", "{{ hasTable \"t\" }}\nCREATE TABLE IF NOT EXISTS t (a int)"), "只能用 if、else、end"},
		{"range", script("true", "{{range .}}\nCREATE TABLE IF NOT EXISTS t (a int)\n{{end}}"), "只能用 if、else、end"},
		{"with", script("true", "{{with .}}\nCREATE TABLE IF NOT EXISTS t (a int)\n{{end}}"), "只能用 if、else、end"},
		{"变量声明", script("true", "{{ $x := \"a\" }}\nCREATE TABLE IF NOT EXISTS t (a int)"), "只能用 if、else、end"},
		{"变量", script("true", "{{ $.x }}\nCREATE TABLE IF NOT EXISTS t (a int)"), "只能用 if、else、end"},
		{"template 与 define", script("true", "{{define \"x\"}}CREATE TABLE IF NOT EXISTS t (a int){{template \"x\"}}"), "只能用 if、else、end"},
		{"模板注释", script("true", "{{/* 说明 */}}\nCREATE TABLE IF NOT EXISTS t (a int)"), "只能用 if、else、end"},
		{"条件带管道", script("true", "{{if hasTable \"t\" | not}}\nCREATE TABLE t (a int)\n{{end}}"), "条件只能是"},
		{"eq 的另一个实参不是字符串字面量", script("true", "{{if eq (hasColumn \"t\" \"c\") true}}\nALTER TABLE t DROP COLUMN c\n{{end}}"), "条件只能是"},
		{"eq 里放的是 hasColumn", script("true", "{{if eq (hasColumn \"t\" \"c\") \"x\"}}\nALTER TABLE t DROP COLUMN c\n{{end}}"), "只能是 columnType、columnDefault、columnCollation、primaryKeyName 的调用"},
		{"eq 的两个实参都是 columnType", script("true", "{{if eq (columnType \"t\" \"c\") (columnType \"t\" \"d\")}}\nALTER TABLE t DROP COLUMN c\n{{end}}"), "条件只能是"},
		{"columnType 单独作条件", script("true", "{{if columnType \"t\" \"c\"}}\nALTER TABLE t DROP COLUMN c\n{{end}}"), "只能出现在"},
		{"hasTable 给了两个实参", script("true", "{{if hasTable \"t\" \"u\"}}\nALTER TABLE t DROP COLUMN c\n{{end}}"), "需要 1 个"},
		{"hasColumn 少一个实参", script("true", "{{if hasColumn \"t\"}}\nALTER TABLE t ADD COLUMN c int\n{{end}}"), "需要 2 个"},
		{"实参不是字符串字面量", script("true", "{{if hasColumn \"t\" c}}\nALTER TABLE t ADD COLUMN c int\n{{end}}"), "不是合法的模板"},
		{"eq 比较里 columnType 的实参不是字符串字面量", script("true", "{{if eq (columnType \"t\" c) \"text\"}}\nALTER TABLE t DROP COLUMN c\n{{end}}"), "不是合法的模板"},
		{"没有登记的守卫函数", script("true", "{{if hasView \"t\"}}\nALTER TABLE t DROP COLUMN c\n{{end}}"), "不是合法的模板"},
		{"多余的 end", script("true", "CREATE TABLE IF NOT EXISTS t (a int)\n{{end}}"), "不是合法的模板"},
		{"if 没有结束", script("true", "{{if hasTable \"t\"}}\nALTER TABLE t DROP COLUMN c"), "不是合法的模板"},
		{"else 没有对应的 if", script("true", "{{else}}\nALTER TABLE t DROP COLUMN c\n{{end}}"), "不是合法的模板"},
		{"语句正文里的两个左花括号", script("true", "CREATE TABLE IF NOT EXISTS t (a varchar(10) DEFAULT '{{')"), "没有结束的模板写法"},
		{"语句正文里的两个左花括号后面是模板的结束", script("true", "{{- if not (hasColumn \"t\" \"c\")}}\nALTER TABLE t ADD COLUMN c varchar(10) DEFAULT '{{'\n{{- end }}"), "只能用 if、else、end"},
		{"语句正文里的模板动作", script("true", "{{- if not (hasColumn \"t\" \"c\")}}\nALTER TABLE t ADD COLUMN c varchar(10) DEFAULT '{{\"a\" : 1}}'\n{{- end }}"), "只能用 if、else、end"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) { loadErr(t, "postgres", c.body, c.want) })
	}
}

// TestLoadAcceptsBracesInLiterals 是语句的字符串字面量里可以出现单个花括号。
func TestLoadAcceptsBracesInLiterals(t *testing.T) {
	loadOK(t, "postgres", 2, "change", script("true",
		"CREATE TABLE IF NOT EXISTS t (a varchar(10) DEFAULT '{\"a\": 1}')",
		"{{- if not (hasColumn \"t\" \"b\")}}\nALTER TABLE t ADD COLUMN b varchar(10) DEFAULT '{}'\n{{- end }}"))
}

// TestLoadRejectsMalformedFiles 是脚本文件格式与目录结构的反例：回车字符、rollback_safe 声明、行注释的写法、
// 文件名、同一目录下的版本号、各目录之间同一版本的名称。
func TestLoadRejectsMalformedFiles(t *testing.T) {
	cases := []struct {
		name  string
		files map[string]string
		want  string
	}{
		{"回车字符", map[string]string{scriptPath("sqlite", TrackMain, 2, "change"): "-- @rollback_safe true\r\n-- @statement\r\nCREATE TABLE IF NOT EXISTS t (a int)\r\n"}, "回车字符"},
		{"没有声明 rollback_safe", map[string]string{scriptPath("sqlite", TrackMain, 2, "change"): "-- 说明\n-- @statement\nCREATE TABLE IF NOT EXISTS t (a int)\n"}, "没有声明 rollback_safe"},
		{"rollback_safe 的取值无效", map[string]string{scriptPath("sqlite", TrackMain, 2, "change"): "-- @rollback_safe yes\n-- @statement\nCREATE TABLE IF NOT EXISTS t (a int)\n"}, "取 true 或 false"},
		{"rollback_safe 缺少取值", map[string]string{scriptPath("sqlite", TrackMain, 2, "change"): "-- @rollback_safe\n-- @statement\nCREATE TABLE IF NOT EXISTS t (a int)\n"}, "无法识别"},
		{"rollback_safe 重复声明", map[string]string{scriptPath("sqlite", TrackMain, 2, "change"): "-- @rollback_safe true\n-- @rollback_safe false\n"}, "重复声明了 rollback_safe"},
		{"没有登记的声明", map[string]string{scriptPath("sqlite", TrackMain, 2, "change"): "-- @legacy_only true\n-- @rollback_safe true\n-- @statement\nCREATE TABLE IF NOT EXISTS t (a int)\n"}, "无法识别"},
		{"声明与短横线之间没有空白", map[string]string{scriptPath("sqlite", TrackMain, 2, "change"): "--@rollback_safe true\n"}, "行注释 -- 的后面必须跟空白或是行尾"},
		{"头部的行注释后面直接接文字", map[string]string{scriptPath("sqlite", TrackMain, 2, "change"): "-- 说明\n--注释\n-- @rollback_safe true\n-- @statement\nCREATE TABLE IF NOT EXISTS t (a int)\n"}, "第一个标记行之前的注释 \"--注释\"：行注释 -- 的后面必须跟空白或是行尾"},
		{"声明写在标记行之后", map[string]string{scriptPath("sqlite", TrackMain, 2, "change"): "-- @rollback_safe true\n-- @statement\nCREATE TABLE IF NOT EXISTS t (a int)\n-- @rollback_safe false\n"}, "声明只能写在第一个标记行之前"},
		{"标记行之前有语句", map[string]string{scriptPath("sqlite", TrackMain, 2, "change"): "-- @rollback_safe true\nSELECT 1\n-- @statement\nCREATE TABLE IF NOT EXISTS t (a int)\n"}, "只能有注释与声明"},
		{"行注释后面不跟空白", map[string]string{scriptPath("sqlite", TrackMain, 2, "change"): script("true", "--注释\nCREATE TABLE IF NOT EXISTS t (a int)")}, "-- 的后面必须跟空白"},
		{"行注释后面直接接文字", map[string]string{scriptPath("sqlite", TrackMain, 2, "change"): script("true", "CREATE TABLE IF NOT EXISTS t (a int) --cmt")}, "-- 的后面必须跟空白"},
		{"块注释没有结束", map[string]string{scriptPath("sqlite", TrackMain, 2, "change"): script("true", "/* 说明\nCREATE TABLE IF NOT EXISTS t (a int)")}, "没有结束"},
		{"不是 UTF-8 文本", map[string]string{scriptPath("sqlite", TrackMain, 2, "change"): "-- @rollback_safe true\n-- \xff\n-- @statement\nCREATE TABLE IF NOT EXISTS t (a int)\n"}, "不是合法的 UTF-8"},
		{"文件名缺少下划线", map[string]string{"sqlite/main/0002-change.sql": script("true", "CREATE TABLE IF NOT EXISTS t (a int)")}, "路径不符合"},
		{"版本号不是四位", map[string]string{"sqlite/main/2_change.sql": script("true", "CREATE TABLE IF NOT EXISTS t (a int)")}, "路径不符合"},
		{"名称有大写字母", map[string]string{"sqlite/main/0002_Change.sql": script("true", "CREATE TABLE IF NOT EXISTS t (a int)")}, "路径不符合"},
		{"多了一层目录", map[string]string{"sqlite/main/sub/0002_change.sql": script("true", "CREATE TABLE IF NOT EXISTS t (a int)")}, "路径不符合"},
		{"目录直接放在根下", map[string]string{"sqlite/0002_change.sql": script("true", "CREATE TABLE IF NOT EXISTS t (a int)")}, "路径不符合"},
		{"没有登记的数据库种类目录", map[string]string{"oracle/main/0002_change.sql": script("true", "CREATE TABLE IF NOT EXISTS t (a int)")}, "路径不符合"},
		{"没有登记的轨道目录", map[string]string{"sqlite/main2/0002_change.sql": script("true", "CREATE TABLE IF NOT EXISTS t (a int)")}, "路径不符合"},
		{"版本号是 0", map[string]string{"sqlite/main/0000_init.sql": script("true", "CREATE TABLE t (a int)")}, "版本号必须从 1 起"},
		{"同一目录下版本号重复", map[string]string{
			scriptPath("sqlite", TrackMain, 2, "a"): script("true", "CREATE TABLE IF NOT EXISTS a (x int)"),
			scriptPath("sqlite", TrackMain, 2, "b"): script("true", "CREATE TABLE IF NOT EXISTS b (x int)"),
		}, "有两个脚本"},
		{"各数据库上同一版本的名称不同", map[string]string{
			scriptPath("sqlite", TrackMain, 3, "rename_col"):   script("true", "CREATE TABLE IF NOT EXISTS t (a int)"),
			scriptPath("mysql", TrackMain, 3, "rename_column"): script("true", "CREATE TABLE IF NOT EXISTS t (a int)"),
		}, "名称不同"},
		{"种类目录覆盖时的名称不同", map[string]string{
			scriptPath("postgres", TrackMain, 2, "change"): script("true", "CREATE TABLE IF NOT EXISTS t (a int)"),
			scriptPath("opengauss", TrackMain, 2, "other"): script("true", "CREATE TABLE IF NOT EXISTS t (a int)"),
		}, "名称不同"},
		{"两个轨道上同一版本的名称不同", map[string]string{
			scriptPath("sqlite", TrackMain, 3, "rename_col"):   script("true", "CREATE TABLE IF NOT EXISTS t (a int)"),
			scriptPath("sqlite", TrackLog, 3, "rename_column"): script("true", "CREATE TABLE IF NOT EXISTS t (a int)"),
		}, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			files := fstest.MapFS{}
			for p, body := range c.files {
				files[p] = &fstest.MapFile{Data: []byte(body)}
			}
			_, err := LoadScripts(files)
			switch {
			case c.want == "" && err != nil:
				t.Fatalf("脚本被拒绝：%v", err)
			case c.want != "" && err == nil:
				t.Fatalf("脚本被接受，期望报错 %q", c.want)
			case c.want != "" && !strings.Contains(err.Error(), c.want):
				t.Fatalf("报错 %q，期望包含 %q", err, c.want)
			}
		})
	}
}

// TestLoadExemptsVersionOne 是版本 1 不参加可重复执行的核对：初始建表脚本的语句不带守卫也没有 IF NOT EXISTS，
// 也不受守卫方向的约束。
func TestLoadExemptsVersionOne(t *testing.T) {
	body := script("true", "CREATE TABLE t (a int)", "CREATE INDEX i ON t (a)", "DROP INDEX i")
	loadOK(t, "mysql", 1, "init", body)
	// 同样的语句作为版本 2 必须被拒绝。
	loadErr(t, "mysql", body, "既不处在守卫之内")
	loadOK(t, "mysql", 1, "init", script("true",
		"{{- if hasColumn \"t\" \"a\"}}\nCREATE TABLE t (a int)\n{{- end }}",
		"{{- if not (hasTable \"u\")}}\nCREATE TABLE u (b int)\n{{- end }}"))
}

// TestLoadChecksTemplateSyntaxInVersionOne 是版本 1 的语句块同样是模板，模板写法的白名单对它照样生效。
func TestLoadChecksTemplateSyntaxInVersionOne(t *testing.T) {
	cases := []struct {
		name  string
		block string
		want  string
	}{
		{"输出守卫函数的结果", "{{ hasTable \"t\" }}\nCREATE TABLE t (a int)", "只能用 if、else、end"},
		{"模板注释", "{{/* 说明 */}}\nCREATE TABLE t (a int)", "只能用 if、else、end"},
		{"条件是常量", "{{- if true}}\nCREATE TABLE t (a int)\n{{- end }}", "条件只能是"},
		{"条件是 eq 比较", "{{- if eq 1 1}}\nCREATE TABLE t (a int)\n{{- end }}", "条件只能是"},
		{"条件是字段", "{{- if .X}}\nCREATE TABLE t (a int)\n{{- end }}", "条件只能是"},
		{"守卫函数少一个实参", "{{- if hasColumn \"t\"}}\nCREATE TABLE t (a int)\n{{- end }}", "需要 2 个"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := loadOne("mysql", 1, "init", script("true", c.block))
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("版本 1 的语句块 %q：报错 = %v, want 含 %q", c.block, err, c.want)
			}
		})
	}
}

// TestLoadRecordsRollbackSafe 核对 rollback_safe 的两种声明都记在脚本上。
func TestLoadRecordsRollbackSafe(t *testing.T) {
	for _, want := range []string{"true", "false"} {
		scripts, err := LoadScripts(fstest.MapFS{
			scriptPath("sqlite", TrackLog, 1, "init"): &fstest.MapFile{Data: []byte(script(want, "CREATE TABLE t (a int)"))},
		})
		if err != nil {
			t.Fatalf("rollback_safe %s：%v", want, err)
		}
		if got := scripts.Script(dialect.SQLite, TrackLog, 1).RollbackSafe; got != (want == "true") {
			t.Errorf("rollback_safe %s：脚本上记的是 %v", want, got)
		}
	}
}

// openSQLiteHandle 打开一个临时文件上的 SQLite 库，测试结束时关闭。
func openSQLiteHandle(t *testing.T) *dbstore.Handle {
	t.Helper()
	handle, err := dbstore.Open(dialect.SQLite, filepath.Join(t.TempDir(), "schema.db"))
	if err != nil {
		t.Fatalf("打开 SQLite 库失败: %v", err)
	}
	t.Cleanup(func() { _ = handle.Close() })
	return handle
}

// openSQLiteConn 打开一个临时 SQLite 库并取出一条专用连接，测试结束时归还并关闭。
func openSQLiteConn(t *testing.T) (*dbstore.Handle, *sql.Conn) {
	t.Helper()
	handle := openSQLiteHandle(t)
	pool, err := handle.SQLDB()
	if err != nil {
		t.Fatalf("取出连接池失败: %v", err)
	}
	conn, err := pool.Conn(context.Background())
	if err != nil {
		t.Fatalf("取出连接失败: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return handle, conn
}

// sqliteGuards 给出在 conn 上求值的 SQLite 守卫。
func sqliteGuards(conn *sql.Conn) *guardQueries {
	return &guardQueries{kind: dialect.SQLite, q: conn, ctx: context.Background()}
}

// exec 执行一条 SQLite 语句。
func exec(t *testing.T, conn *sql.Conn, statement string) {
	t.Helper()
	if _, err := conn.ExecContext(context.Background(), statement); err != nil {
		t.Fatalf("执行 %q 失败: %v", statement, err)
	}
}

// mustRender 渲染脚本的一个语句块。
func mustRender(t *testing.T, s *Script, index int, guards *guardQueries) string {
	t.Helper()
	text, err := s.render(index, guards)
	if err != nil {
		t.Fatalf("渲染 %s 的第 %d 个语句块失败: %v", s.Path, index+1, err)
	}
	return text
}

// renderAll 把一个脚本的全部语句块按 guards 的当前取值渲染出来。
func renderAll(t *testing.T, s *Script, guards *guardQueries) []string {
	t.Helper()
	out := make([]string, s.Statements())
	for i := range out {
		out[i] = mustRender(t, s, i, guards)
	}
	return out
}

// TestRenderEvaluatesGuardsPerStatement 是脚本切分与逐块渲染：每个语句块单独渲染，守卫在语句执行之前求值，
// 前面的语句对后面的守卫可见，处在守卫之内而不需要执行的语句渲染成空串。
func TestRenderEvaluatesGuardsPerStatement(t *testing.T) {
	_, conn := openSQLiteConn(t)
	guards := sqliteGuards(conn)
	sample := sampleScripts(t)
	init, change := sample.Script(dialect.SQLite, TrackMain, 1), sample.Script(dialect.SQLite, TrackMain, 2)

	if got, want := renderAll(t, init, guards), []string{
		"CREATE TABLE sample_tokens (\n\tid INTEGER PRIMARY KEY,\n\tkey TEXT NOT NULL,\n\tname VARCHAR(64),\n\treason VARCHAR(32)\n)",
		"CREATE INDEX sample_tokens_old_idx ON sample_tokens (name)",
		"CREATE TABLE sample_logs (\n\tid INTEGER PRIMARY KEY,\n\tmessage TEXT\n)",
	}; !slices.Equal(got, want) {
		t.Fatalf("版本 1 的渲染结果 = %q, want %q", got, want)
	}
	for _, text := range renderAll(t, init, guards) {
		exec(t, conn, text)
	}
	// 表已建出、还没有新列：四条语句都下发。
	if got, want := renderAll(t, change, guards), []string{
		"ALTER TABLE sample_tokens ADD COLUMN expired_at DATETIME",
		"CREATE INDEX IF NOT EXISTS sample_tokens_key_idx ON sample_tokens (key)",
		"DROP INDEX sample_tokens_old_idx",
		"ALTER TABLE sample_tokens ADD COLUMN reason_wide VARCHAR(64)",
	}; !slices.Equal(got, want) {
		t.Fatalf("建表之后的渲染结果 = %q, want %q", got, want)
	}
	for _, text := range renderAll(t, change, guards) {
		exec(t, conn, text)
	}
	// 第二遍：处在守卫之内的三条语句都不再下发，带 IF NOT EXISTS 的语句照常下发；按 columnType 判断的
	// 那条语句因为新列已经存在也不再下发。
	if got, want := renderAll(t, change, guards), []string{
		"",
		"CREATE INDEX IF NOT EXISTS sample_tokens_key_idx ON sample_tokens (key)",
		"",
		"",
	}; !slices.Equal(got, want) {
		t.Fatalf("第二遍的渲染结果 = %q, want %q", got, want)
	}
}

// TestSplitThenRenderPerBlock 是注释、空白、模板与标记行的交互：先按标记行切分，再把每个语句块单独当作
// 模板渲染。一个语句块里的模板动作不能跨到另一个语句块，有缩进的 -- @statement 是语句的一部分。
func TestSplitThenRenderPerBlock(t *testing.T) {
	text := "-- @rollback_safe false\n\n-- 说明\n-- @statement \n{{- if hasColumn \"t\" \"c\"}}\n-- 注释\n\nALTER TABLE t DROP COLUMN c\n{{- end }}\n-- @statement\n{{- if not (hasColumn \"t\" \"d\")}}\nALTER TABLE t ADD COLUMN d int\n{{- end }}\n"
	_, blocks, err := splitScript(text, "x")
	if err != nil {
		t.Fatalf("切分失败: %v", err)
	}
	if len(blocks) != 2 {
		t.Fatalf("语句块 = %d 个, want 2", len(blocks))
	}
	if !strings.Contains(blocks[0], "-- 注释") || strings.Contains(blocks[0], "-- 说明") {
		t.Fatalf("第一个语句块的原文 = %q：注释 -- 注释属于它，文件头里的 -- 说明 不属于它", blocks[0])
	}

	_, conn := openSQLiteConn(t)
	exec(t, conn, "CREATE TABLE t (c int, d int)")
	guards := sqliteGuards(conn)
	path := scriptPath("sqlite", TrackMain, 2, "change")
	s, err := parseScript(fstest.MapFS{path: &fstest.MapFile{Data: []byte(text)}}, path)
	if err != nil {
		t.Fatalf("加载失败: %v", err)
	}
	// 表 t 存在：删列的语句下发；列 d 已存在：加列的语句不下发。渲染结果里没有注释与多余的空白。
	if got, want := renderAll(t, s, guards), []string{"ALTER TABLE t DROP COLUMN c", ""}; !slices.Equal(got, want) {
		t.Fatalf("渲染结果 = %q, want %q", got, want)
	}

	// 模板动作不能跨语句块：第一个语句块里的 if 没有结束、第二个语句块里只有 end，两个语句块都不是合法的模板。
	_, err = LoadScripts(fstest.MapFS{path: &fstest.MapFile{Data: []byte(
		script("true", "{{- if hasTable \"t\"}}\nALTER TABLE t DROP COLUMN c", "{{- end }}"))}})
	if err == nil || !strings.Contains(err.Error(), "不是合法的模板") {
		t.Fatalf("跨语句块的模板动作：报错 = %v, want 含「不是合法的模板」", err)
	}

	// 语句中间单独成行、但前面有缩进的 -- @statement 是语句的一部分，不是标记。
	indented, err := LoadScripts(fstest.MapFS{scriptPath("sqlite", TrackMain, 1, "init"): &fstest.MapFile{Data: []byte(
		script("true", "CREATE TABLE t (\n\tc int,\n\t-- @statement\n\td int\n)"))}})
	if err != nil {
		t.Fatalf("带缩进的 -- @statement 被当成了标记：%v", err)
	}
	if got := indented.Script(dialect.SQLite, TrackMain, 1).Statements(); got != 1 {
		t.Fatalf("语句块 = %d 个, want 1", got)
	}
}

// TestDashCommentsSameRuleInHeaderAndBlocks 是行注释写法的核对在文件头与语句块里完全一致，判断都落在裁剪空白之前的文本上：
// -- 的后面是不换行空格（U+00A0）或者全角空格（U+3000）时，它不是空白，-- 的后面直接接着文字。两种写法的核对时机不同：
//   - 文件头里的行注释在加载时核对，所有版本都拒绝；
//   - 语句块里的行注释在版本 2 起的加载核对里拒绝；版本 1 的语句块加载时不核对，渲染时核对，这条语句不下发。
//
// 这两种空格出现在行首（注释前面）时不是 -- 后面的文字：文件头接受，版本 1 的语句块渲染之后不带着它们。
func TestDashCommentsSameRuleInHeaderAndBlocks(t *testing.T) {
	const (
		statement = "CREATE TABLE IF NOT EXISTS t (a int)"
		change    = "postgres/main/0002_change.sql"
		init      = "postgres/main/0001_init.sql"
	)
	for _, space := range []struct{ name, text string }{{"不换行空格", "\u00a0"}, {"全角空格", "\u3000"}} {
		t.Run(space.name, func(t *testing.T) {
			load := func(path, body string) (*Scripts, error) {
				return LoadScripts(fstest.MapFS{path: &fstest.MapFile{Data: []byte(body)}})
			}
			rejected := func(err error, want ...string) {
				t.Helper()
				if err == nil {
					t.Fatalf("脚本被接受，期望拒绝")
				}
				for _, note := range want {
					if !strings.Contains(err.Error(), note) {
						t.Errorf("报错 %v 里没有 %q", err, note)
					}
				}
			}
			// 文件头：所有版本都在加载时拒绝。
			header := "-- @rollback_safe true\n--" + space.text + "\n-- @statement\n" + statement + "\n"
			_, err := load(change, header)
			rejected(err, "第一个标记行之前的注释", errDashComment.Error())
			_, err = load(init, header)
			rejected(err, "第一个标记行之前的注释", errDashComment.Error())

			// 语句块：版本 2 起在加载时拒绝，与文件头的报错是同一个错误。
			_, err = load(change, script("true", "--"+space.text+"\n"+statement))
			rejected(err, errDashComment.Error())

			// 版本 1 的语句块加载时通过，渲染时核对：报同一个错误，语句不下发。
			loaded, err := load(init, script("true", "--"+space.text+"\n"+statement))
			if err != nil {
				t.Fatalf("版本 1 的语句块在加载时被拒绝：%v", err)
			}
			_, conn := openSQLiteConn(t)
			text, err := loaded.Script(dialect.PostgreSQL, TrackMain, 1).render(0, sqliteGuards(conn))
			if err == nil || !strings.Contains(err.Error(), errDashComment.Error()) || text != "" {
				t.Fatalf("版本 1 的语句块渲染：语句 = %q，报错 = %v, want 不下发语句并报「%v」", text, err, errDashComment)
			}

			// 两种空格在行首（注释前面）时不是 -- 后面的文字：文件头接受，版本 1 的语句块渲染之后不带着它们。
			if _, err := load(change, "-- @rollback_safe true\n"+space.text+"-- 说明\n-- @statement\n"+statement+"\n"); err != nil {
				t.Errorf("行首是这种空格的文件头注释被拒绝：%v", err)
			}
			loaded, err = load(init, script("true", space.text+"-- 说明\n"+statement))
			if err != nil {
				t.Fatalf("行首是这种空格的语句块注释让版本 1 的脚本在加载时被拒绝：%v", err)
			}
			if got, want := renderAll(t, loaded.Script(dialect.PostgreSQL, TrackMain, 1), sqliteGuards(conn)), []string{statement}; !slices.Equal(got, want) {
				t.Errorf("渲染结果 = %q, want %q", got, want)
			}
		})
	}
}
