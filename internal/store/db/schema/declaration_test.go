package dbschema

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/NookMux/NookMux/internal/store/dialect"
)

// dropGuarded 是处在守卫之内的一条删表语句：破坏性语句的最短写法，用来满足 -- @rollback_safe false 的脚本必须
// 含破坏性语句的核对。
const dropGuarded = "{{- if hasTable \"t\"}}\nDROP TABLE t\n{{- end }}"

// createTable 是一条可以重复执行的建表语句：不属于破坏性语句。
const createTable = "CREATE TABLE IF NOT EXISTS u (a int)"

// withDeclaration 给出一个脚本文本：文件头在 rollback_safe 声明之后带着 declaration 这一行，后面只有一个语句块。
func withDeclaration(rollbackSafe, declaration, statement string) string {
	return "-- @rollback_safe " + rollbackSafe + "\n" + declaration + "\n-- @statement\n" + statement + "\n"
}

// loadFiles 加载一组脚本文件，返回加载它的错误。
func loadFiles(files map[string]string) error {
	fsys := fstest.MapFS{}
	for p, body := range files {
		fsys[p] = &fstest.MapFile{Data: []byte(body)}
	}
	_, err := LoadScripts(fsys)
	return err
}

// TestLoadRecordsDeclarations 是文件头的三种声明都记在脚本上：-- @only 的数据库种类清单、-- @statement_timeout 的
// 时长与 -- @foreign_key_checks off；声明的名字与取值之间空格、制表符都可以，取值前后的空白不算取值的一部分。
func TestLoadRecordsDeclarations(t *testing.T) {
	scripts, err := LoadScripts(fstest.MapFS{
		// opengauss 目录里的脚本代替 postgres 目录里的同一个版本，带着自己的 -- @statement_timeout 声明。
		scriptPath("opengauss", TrackMain, 2, "change"): &fstest.MapFile{Data: []byte(
			"-- @only postgres, opengauss\n-- @rollback_safe false\n-- @statement_timeout 45m\n-- @statement\n" + dropGuarded + "\n")},
		scriptPath("postgres", TrackMain, 2, "change"): &fstest.MapFile{Data: []byte(
			"-- @rollback_safe false\n-- @only\tpostgres,   opengauss \n-- @statement\n" + dropGuarded + "\n")},
		scriptPath("mysql", TrackMain, 2, "change"): &fstest.MapFile{Data: []byte(
			"-- @rollback_safe false\n-- @foreign_key_checks off\n-- @statement\n" + dropGuarded + "\n")},
	})
	if err != nil {
		t.Fatalf("加载失败: %v", err)
	}
	s := scripts.Script(dialect.OpenGauss, TrackMain, 2)
	if !slices.Equal(s.Only, []dialect.Kind{dialect.PostgreSQL, dialect.OpenGauss}) {
		t.Errorf("opengauss 脚本的 -- @only = %v, want [postgres opengauss]", s.Only)
	}
	if s.StatementTimeout != 45*time.Minute {
		t.Errorf("opengauss 脚本的 statement_timeout = %v, want 45m", s.StatementTimeout)
	}
	if s.ForeignKeyChecksOff {
		t.Errorf("opengauss 脚本记下了 -- @foreign_key_checks off，want 没有这个声明")
	}
	if s.RollbackSafe {
		t.Errorf("opengauss 脚本的 rollback_safe = true, want false")
	}
	for kind, want := range map[dialect.Kind]bool{
		dialect.PostgreSQL: true, dialect.OpenGauss: true, dialect.Kingbase: false,
		dialect.MySQL: false, dialect.SQLite: false, dialect.Dameng: false,
	} {
		if got := s.appliesTo(kind); got != want {
			t.Errorf("脚本对 %s 执行 = %v, want %v", kind, got, want)
		}
	}
	base := scripts.Script(dialect.PostgreSQL, TrackMain, 2)
	if !slices.Equal(base.Only, []dialect.Kind{dialect.PostgreSQL, dialect.OpenGauss}) {
		t.Errorf("postgres 脚本的 -- @only = %v, want [postgres opengauss]", base.Only)
	}
	if base.StatementTimeout != 0 || base.ForeignKeyChecksOff {
		t.Errorf("postgres 脚本没有声明 statement_timeout 与 foreign_key_checks：statement_timeout = %v, foreign_key_checks off = %v", base.StatementTimeout, base.ForeignKeyChecksOff)
	}
	mysql := scripts.Script(dialect.MySQL, TrackMain, 2)
	if !mysql.ForeignKeyChecksOff {
		t.Errorf("mysql 脚本没有记下 -- @foreign_key_checks off")
	}
	if mysql.StatementTimeout != 0 || mysql.Only != nil {
		t.Errorf("mysql 脚本没有声明 statement_timeout 与 -- @only：statement_timeout = %v, -- @only = %v", mysql.StatementTimeout, mysql.Only)
	}

	// 没有声明 -- @only 的脚本对全部数据库执行，Only 为 nil；声明了全部六个种类时对全部数据库执行，先后不计。
	for _, c := range []struct {
		name, dir, declaration string
	}{
		{"没有声明", "sqlite", ""},
		{"声明了全部六个种类", "mysql", "-- @only dameng, sqlite, mysql, kingbase, opengauss, postgres"},
	} {
		t.Run(c.name, func(t *testing.T) {
			scripts, err := LoadScripts(fstest.MapFS{scriptPath(c.dir, TrackMain, 2, "change"): &fstest.MapFile{Data: []byte(
				withDeclaration("true", c.declaration, createTable))}})
			if err != nil {
				t.Fatalf("加载失败: %v", err)
			}
			s := scripts.Script(dirKinds[c.dir], TrackMain, 2)
			for _, kind := range allKinds {
				if !s.appliesTo(kind) {
					t.Errorf("脚本对 %s 执行 = false, want true：Only = %v", kind, s.Only)
				}
			}
			if c.name == "没有声明" && s.Only != nil {
				t.Errorf("没有声明 -- @only 的脚本上 Only = %v, want nil", s.Only)
			}
		})
	}
}

// TestLoadAcceptsDeclarations 是三种声明可以出现的场合：-- @statement_timeout 写在 opengauss 目录或 postgres 目录的
// 脚本里，-- @foreign_key_checks off 写在 mysql 目录的脚本里，两者都只出现在声明 rollback_safe false 的脚本里；
// statement_timeout 另可以出现在 opengauss 目录里主库轨道版本 8 add_structure 的脚本里。只有文件头的脚本可以带任何
// 声明。
func TestLoadAcceptsDeclarations(t *testing.T) {
	// indexGuard 是一条处在守卫之内的建索引语句：版本 8 的脚本里的语句。
	const indexGuard = "{{- if not (hasIndex \"t\" \"i\")}}\nCREATE INDEX IF NOT EXISTS i ON t (a)\n{{- end }}"
	cases := []struct {
		name string
		path string
		body string
	}{
		{"foreign_key_checks off", scriptPath("mysql", TrackMain, 2, "change"), withDeclaration("false", "-- @foreign_key_checks off", dropGuarded)},
		{"statement_timeout", scriptPath("opengauss", TrackMain, 2, "change"), withDeclaration("false", "-- @statement_timeout 30m", dropGuarded)},
		{"statement_timeout 刚好是上限", scriptPath("opengauss", TrackMain, 2, "change"), withDeclaration("false", "-- @statement_timeout 60m", dropGuarded)},
		{"statement_timeout 在 postgres 目录的脚本里", scriptPath("postgres", TrackMain, 2, "change"), withDeclaration("false", "-- @statement_timeout 90s", dropGuarded)},
		{"版本 8 的 opengauss 脚本带 statement_timeout", scriptPath("opengauss", TrackMain, 8, "add_structure"), withDeclaration("true", "-- @statement_timeout 30m", indexGuard)},
		{"版本 8 的 opengauss 脚本带 -- @only 与 statement_timeout", scriptPath("opengauss", TrackMain, 8, "add_structure"), withDeclaration("true", "-- @only opengauss\n-- @statement_timeout 30m", indexGuard)},
		{"-- @only 与 statement_timeout 写在同一个脚本里", scriptPath("opengauss", TrackMain, 9, "backfill"), withDeclaration("false", "-- @only postgres, opengauss, kingbase\n-- @statement_timeout 1h", dropGuarded)},
		{"-- @only 与 foreign_key_checks off 写在同一个脚本里", scriptPath("mysql", TrackMain, 9, "backfill"), withDeclaration("false", "-- @only mysql, sqlite\n-- @foreign_key_checks off", dropGuarded)},
		{"只有文件头的脚本声明 rollback_safe false", scriptPath("sqlite", TrackMain, 2, "change"), "-- @rollback_safe false\n"},
		{"只有文件头的脚本声明 rollback_safe true", scriptPath("sqlite", TrackMain, 2, "change"), "-- @rollback_safe true\n"},
		{"只有文件头的脚本带 -- @only", scriptPath("mysql", TrackMain, 2, "change"), "-- @only sqlite\n-- @rollback_safe false\n-- 说明：不在列表里的数据库所用的这一份只有文件头。\n"},
		{"只有文件头的脚本带 statement_timeout", scriptPath("opengauss", TrackMain, 2, "change"), "-- @rollback_safe false\n-- @statement_timeout 30m\n"},
		{"只有文件头的 postgres 脚本带 statement_timeout", scriptPath("postgres", TrackMain, 2, "change"), "-- @rollback_safe false\n-- @statement_timeout 30m\n"},
		{"只有文件头的版本 8 脚本带 statement_timeout", scriptPath("opengauss", TrackMain, 8, "add_structure"), "-- @rollback_safe true\n-- @statement_timeout 30m\n"},
		{"只有文件头的脚本带 foreign_key_checks off", scriptPath("mysql", TrackMain, 2, "change"), "-- @rollback_safe false\n-- @foreign_key_checks off\n"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			files := map[string]string{c.path: c.body}
			// opengauss、kingbase 目录里的脚本以 postgres 目录里同一个版本的脚本为基础：rollback_safe 与 -- @only 的
			// 声明相同，只是不带 statement_timeout 的声明。
			if dir, _, _ := splitScriptPath(c.path); dir == kindDirs[dialect.OpenGauss] || dir == kindDirs[dialect.Kingbase] {
				var base []string
				for _, line := range strings.Split(c.body, "\n") {
					if !strings.HasPrefix(line, "-- @statement_timeout ") {
						base = append(base, line)
					}
				}
				files[kindDirs[dialect.PostgreSQL]+"/"+c.path[len(dir)+1:]] = strings.Join(base, "\n")
			}
			if err := loadFiles(files); err != nil {
				t.Fatalf("脚本被拒绝：%v", err)
			}
		})
	}
}

// TestLoadRejectsDeclarations 是三种声明的取值无效、声明的场合不对、声明写在了它不能生效的数据库的目录里、同一种声明
// 出现两次时的反例。
func TestLoadRejectsDeclarations(t *testing.T) {
	// pgChange 是 postgres 目录里主库轨道版本 2 的脚本路径，mysqlChange 是 mysql 目录里的：-- @statement_timeout 只能
	// 写在 postgres 目录的脚本里，-- @foreign_key_checks off 只能写在 mysql 目录的脚本里，它们的取值与 rollback_safe
	// 声明的反例因此分别放在这两个路径上，报错才只出自被核对的那一条规则。
	const (
		pgChange        = "postgres/main/0002_change.sql"
		mysqlChange     = "mysql/main/0002_change.sql"
		sqliteChange    = "sqlite/main/0002_change.sql"
		onlyInvalid     = "写出一个或几个数据库种类，用逗号分隔，种类取 postgres、opengauss、kingbase、mysql、sqlite、dameng"
		timeoutValue    = "时长用 Go 的写法，例如 30m"
		notRollbackSafe = "只用于不向后兼容的脚本，它必须声明 -- @rollback_safe false"
	)
	type scriptCase struct {
		name, path, body, want string
	}
	var cases []scriptCase
	// -- @only 的取值：一个或几个数据库种类，用逗号分隔。
	for _, c := range []struct{ name, value string }{
		{"没有取值", ""},
		{"种类不在六个目录里", "oracle"},
		{"种类写成了大写", "MySQL"},
		{"种类重复", "postgres, postgres"},
		{"逗号后面没有种类", "postgres,"},
		{"两个逗号之间没有种类", "postgres,, mysql"},
	} {
		cases = append(cases, scriptCase{"-- @only " + c.name, sqliteChange, withDeclaration("false", "-- @only "+c.value, dropGuarded), onlyInvalid})
	}
	// -- @statement_timeout 的取值：用 Go 的写法的时长，不超过 60m。
	for _, c := range []struct{ name, value, want string }{
		{"没有取值", "", timeoutValue},
		{"不是 Go 的时长写法", "30 minutes", timeoutValue},
		{"时长是 0", "0s", timeoutValue},
		{"时长是负数", "-5m", timeoutValue},
		{"超过上限", "60m1s", "超过上限 1h0m0s"},
	} {
		cases = append(cases, scriptCase{"-- @statement_timeout " + c.name, pgChange, withDeclaration("false", "-- @statement_timeout "+c.value, dropGuarded), c.want})
	}
	// -- @statement_timeout 只在 openGauss 上生效：sqlite、mysql、dameng、kingbase 目录的脚本里不能写，openGauss 使用
	// postgres 目录的脚本，所以它也可以写在 postgres 目录里。
	for _, dir := range []string{"sqlite", "mysql", "dameng", "kingbase"} {
		cases = append(cases, scriptCase{"statement_timeout 写在 " + dir + " 目录的脚本里", dir + "/main/0002_change.sql", withDeclaration("false", "-- @statement_timeout 30m", dropGuarded), "不能写在 " + dir + " 目录的脚本里"})
	}
	// -- @foreign_key_checks off 只在 MySQL 上生效：sqlite、postgres、opengauss、kingbase、dameng 目录的脚本里不能写。
	for _, dir := range []string{"sqlite", "postgres", "opengauss", "kingbase", "dameng"} {
		cases = append(cases, scriptCase{"foreign_key_checks off 写在 " + dir + " 目录的脚本里", dir + "/main/0002_change.sql", withDeclaration("false", "-- @foreign_key_checks off", dropGuarded), "不能写在 " + dir + " 目录的脚本里"})
	}
	// 写错了目录的声明不论 rollback_safe 的取值都是加载错误，报错出自目录这一条规则。
	for _, c := range []struct{ name, path, declaration, want string }{
		{"kingbase 目录里主库轨道版本 8 的 add_structure", "kingbase/main/0008_add_structure.sql", "-- @statement_timeout 30m", "不能写在 kingbase 目录的脚本里"},
		{"版本 8 的 opengauss 脚本", "opengauss/main/0008_add_structure.sql", "-- @foreign_key_checks off", "不能写在 opengauss 目录的脚本里"},
		{"只有文件头的可回退脚本", "mysql/main/0002_change.sql", "-- @statement_timeout 30m", "不能写在 mysql 目录的脚本里"},
	} {
		cases = append(cases, scriptCase{"声明写在不能生效的目录里：" + c.name, c.path, "-- @rollback_safe true\n" + c.declaration + "\n", c.want})
	}
	// -- @statement_timeout 只允许出现在 rollback_safe false 的脚本里：唯一的例外是 opengauss 目录里主库轨道版本 8
	// 的 add_structure，按目录、轨道与版本号识别。
	for _, c := range []struct{ name, path, body string }{
		{"可回退的脚本", pgChange, withDeclaration("true", "-- @statement_timeout 30m", createTable)},
		{"opengauss 目录里主库轨道版本 8 的其它脚本", "opengauss/main/0008_other.sql", withDeclaration("true", "-- @statement_timeout 30m", createTable)},
		{"opengauss 目录里主库轨道版本 9 的 add_structure", "opengauss/main/0009_add_structure.sql", withDeclaration("true", "-- @statement_timeout 30m", createTable)},
		{"opengauss 目录里日志库轨道版本 8 的 add_structure", "opengauss/log/0008_add_structure.sql", withDeclaration("true", "-- @statement_timeout 30m", createTable)},
		{"postgres 目录里主库轨道版本 8 的 add_structure", "postgres/main/0008_add_structure.sql", withDeclaration("true", "-- @statement_timeout 30m", createTable)},
		{"只有文件头的可回退脚本", pgChange, "-- @rollback_safe true\n-- @statement_timeout 30m\n"},
	} {
		cases = append(cases, scriptCase{"statement_timeout 出现在" + c.name, c.path, c.body, "放宽语句时限" + notRollbackSafe})
	}
	// -- @foreign_key_checks 的取值只有 off，它只允许出现在 rollback_safe false 的脚本里。
	for _, c := range []struct{ name, path, body, want string }{
		{"foreign_key_checks 没有取值", mysqlChange, withDeclaration("false", "-- @foreign_key_checks", dropGuarded), "只认识 -- @foreign_key_checks off"},
		{"foreign_key_checks 的取值是 on", mysqlChange, withDeclaration("false", "-- @foreign_key_checks on", dropGuarded), "只认识 -- @foreign_key_checks off"},
		{"foreign_key_checks 的取值是大写", mysqlChange, withDeclaration("false", "-- @foreign_key_checks OFF", dropGuarded), "只认识 -- @foreign_key_checks off"},
		{"foreign_key_checks off 出现在可回退的脚本里", mysqlChange, withDeclaration("true", "-- @foreign_key_checks off", createTable), "关闭外键检查" + notRollbackSafe},
		{"foreign_key_checks off 出现在版本 8 的 mysql 脚本里", "mysql/main/0008_add_structure.sql", withDeclaration("true", "-- @foreign_key_checks off", createTable), "关闭外键检查" + notRollbackSafe},
		{"foreign_key_checks off 出现在只有文件头的可回退脚本里", mysqlChange, "-- @rollback_safe true\n-- @foreign_key_checks off\n", "关闭外键检查" + notRollbackSafe},
	} {
		cases = append(cases, scriptCase{c.name, c.path, c.body, c.want})
	}
	// 每一种声明在一个脚本里最多出现一次。
	for _, c := range []struct{ name, declaration, want string }{
		{"only", "-- @only sqlite", "重复声明了 only"},
		{"statement_timeout", "-- @statement_timeout 30m", "重复声明了 statement_timeout"},
		{"foreign_key_checks", "-- @foreign_key_checks off", "重复声明了 foreign_key_checks"},
	} {
		cases = append(cases, scriptCase{"重复声明 " + c.name, pgChange, withDeclaration("false", c.declaration+"\n"+c.declaration, dropGuarded), c.want})
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := loadFiles(map[string]string{c.path: c.body})
			switch {
			case err == nil:
				t.Fatalf("脚本被接受，期望报错 %q\n%s", c.want, c.body)
			case !strings.Contains(err.Error(), c.want):
				t.Fatalf("报错 %q，期望包含 %q", err, c.want)
			}
		})
	}
}

// TestLoadChecksDestructiveStatements 是破坏性语句与 rollback_safe 声明的核对：含破坏性语句的脚本必须声明
// -- @rollback_safe false，声明 false 的脚本必须含破坏性语句，错误里写出脚本路径与不符合声明的语句。版本 1 的脚本
// 不做这项核对。
func TestLoadChecksDestructiveStatements(t *testing.T) {
	// destructive 是每一类破坏性语句的一条样例，都处在判断它操作的对象的守卫之内；additive 是不属于破坏性语句的
	// 四类语句。
	destructive := []struct{ name, dir, statement string }{
		{"删表", "postgres", "{{- if hasTable \"t\"}}\nDROP TABLE t\n{{- end }}"},
		{"改表名", "postgres", "{{- if hasTable \"t\"}}\nALTER TABLE t RENAME TO t2\n{{- end }}"},
		{"改列名", "postgres", "{{- if hasColumn \"t\" \"old\"}}\nALTER TABLE t RENAME COLUMN old TO new\n{{- end }}"},
		{"改类型", "postgres", "{{- if ne (columnType \"t\" \"c\") \"bigint\"}}\nALTER TABLE t ALTER COLUMN c TYPE bigint\n{{- end }}"},
		{"改列定义", "mysql", "{{- if ne (columnType \"t\" \"c\") \"bigint\"}}\nALTER TABLE t MODIFY COLUMN c bigint\n{{- end }}"},
		{"删列", "postgres", "{{- if hasColumn \"t\" \"c\"}}\nALTER TABLE t DROP COLUMN c\n{{- end }}"},
		{"删索引", "postgres", "{{- if hasIndex \"t\" \"i\"}}\nDROP INDEX i\n{{- end }}"},
		{"加非空", "postgres", "{{- if columnNullable \"t\" \"c\"}}\nALTER TABLE t ALTER COLUMN c SET NOT NULL\n{{- end }}"},
		{"加默认值", "postgres", "{{- if ne (columnDefault \"t\" \"c\") \"1\"}}\nALTER TABLE t ALTER COLUMN c SET DEFAULT 1\n{{- end }}"},
		{"去默认值", "postgres", "{{- if ne (columnDefault \"t\" \"c\") \"\"}}\nALTER TABLE t ALTER COLUMN c DROP DEFAULT\n{{- end }}"},
		{"加约束", "postgres", "{{- if not (hasConstraint \"t\" \"ck_t_c\")}}\nALTER TABLE t ADD CONSTRAINT ck_t_c CHECK (c > 0)\n{{- end }}"},
		{"删约束", "postgres", "{{- if hasConstraint \"t\" \"ck_t_c\"}}\nALTER TABLE t DROP CONSTRAINT ck_t_c\n{{- end }}"},
		{"改主键约束名", "postgres", "{{- if hasConstraint \"t\" \"t_pkey\"}}\nALTER TABLE t RENAME CONSTRAINT t_pkey TO pk_t\n{{- end }}"},
		{"删除主键约束", "dameng", "{{- if and (ne (primaryKeyName \"t\") \"\") (ne (primaryKeyName \"t\") \"pk_t\")}}\nALTER TABLE t DROP PRIMARY KEY\n{{- end }}"},
		{"改序列名", "postgres", "{{- if hasSequence \"t_id_seq\"}}\nALTER SEQUENCE t_id_seq RENAME TO t2_id_seq\n{{- end }}"},
		{"多子句改表语句", "mysql", "{{- if hasColumn \"t\" \"old\"}}\nALTER TABLE t DROP COLUMN old, ADD COLUMN new int\n{{- end }}"},
		{"搬运数据", "sqlite", "{{- if hasTable \"t_old\"}}\nINSERT INTO t (id) SELECT id FROM t_old\n{{- end }}"},
		{"保留自增计数", "sqlite", "{{- if hasTable \"t_tmp\"}}\nUPDATE sqlite_sequence SET seq = 1 WHERE name = 't_tmp'\n{{- end }}"},
	}
	additive := []struct{ name, dir, statement string }{
		{"建表", "postgres", createTable},
		{"加列", "postgres", "{{- if not (hasColumn \"t\" \"c\")}}\nALTER TABLE t ADD COLUMN c int\n{{- end }}"},
		{"建索引", "postgres", "CREATE INDEX IF NOT EXISTS i ON t (c)"},
		{"去非空", "postgres", "{{- if not (columnNullable \"t\" \"c\")}}\nALTER TABLE t ALTER COLUMN c DROP NOT NULL\n{{- end }}"},
	}
	// statement 是样例里的那一条语句：守卫的 if 行与 end 行之间的一行。
	statement := func(guarded string) string {
		lines := strings.Split(guarded, "\n")
		if len(lines) == 1 {
			return lines[0]
		}
		return lines[1]
	}
	for _, c := range destructive {
		t.Run(c.name+"声明 rollback_safe true", func(t *testing.T) {
			err := loadOne(c.dir, 2, "change", script("true", c.statement))
			if err == nil || !strings.Contains(err.Error(), "含破坏性语句") || !strings.Contains(err.Error(), "必须声明 -- @rollback_safe false") {
				t.Fatalf("报错 = %v, want 含「含破坏性语句」与「必须声明 -- @rollback_safe false」", err)
			}
			for _, want := range []string{scriptPath(c.dir, TrackMain, 2, "change"), "（" + statement(c.statement) + "）"} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("报错里没有写出 %q：%v", want, err)
				}
			}
		})
		t.Run(c.name+"声明 rollback_safe false", func(t *testing.T) {
			loadOK(t, c.dir, 2, "change", script("false", c.statement))
		})
	}
	for _, c := range additive {
		t.Run(c.name+"声明 rollback_safe false", func(t *testing.T) {
			err := loadOne(c.dir, 2, "change", script("false", c.statement))
			if err == nil || !strings.Contains(err.Error(), "声明了 -- @rollback_safe false，但不含破坏性语句") {
				t.Fatalf("报错 = %v, want 含「声明了 -- @rollback_safe false，但不含破坏性语句」", err)
			}
			if !strings.Contains(err.Error(), scriptPath(c.dir, TrackMain, 2, "change")) {
				t.Errorf("报错里没有写出脚本路径：%v", err)
			}
		})
		t.Run(c.name+"声明 rollback_safe true", func(t *testing.T) {
			loadOK(t, c.dir, 2, "change", script("true", c.statement))
		})
	}
	// 同一个脚本里破坏性语句与其它语句混写时按破坏性语句判断；版本 1 的脚本不做这项核对。
	err := loadOne("postgres", 2, "change", script("true", createTable, "{{- if hasTable \"t\"}}\nDROP TABLE t\n{{- end }}"))
	if err == nil || !strings.Contains(err.Error(), "（DROP TABLE t）") {
		t.Errorf("建表与删表混写的脚本声明 rollback_safe true：报错 = %v, want 含「（DROP TABLE t）」", err)
	}
	loadOK(t, "postgres", 1, "init", script("true", "DROP TABLE t", "{{- if hasTable \"t\"}}\nALTER TABLE t DROP COLUMN c\n{{- end }}"))
	loadOK(t, "postgres", 1, "init", script("false", "CREATE TABLE t (a int)"))
}

// TestLoadChecksFamilyOverrides 是 opengauss、kingbase 目录里的脚本与它代替的 postgres 目录里的脚本之间的关系：
// postgres 目录里必须有同一个版本的脚本，两者的 rollback_safe 与 -- @only 的声明相同；-- @statement_timeout 只在
// openGauss 上生效，可以只在 opengauss 目录里的脚本上声明。
func TestLoadChecksFamilyOverrides(t *testing.T) {
	const (
		base       = "-- @rollback_safe false\n-- @statement\n" + dropGuarded + "\n"
		safe       = "-- @rollback_safe true\n-- @statement\n" + createTable + "\n"
		onlyPG     = "-- @only postgres, opengauss, kingbase\n"
		onlyPGDiff = "-- @only postgres, kingbase\n"
	)
	// withHeader 在 base 的 rollback_safe 声明之后加上 declaration。
	withHeader := func(base, declaration string) string {
		return strings.Replace(base, "\n-- @statement\n", "\n"+declaration+"-- @statement\n", 1)
	}
	cases := []struct {
		name  string
		files map[string]string
		want  string
	}{
		{"声明相同", map[string]string{
			"postgres/main/0002_change.sql": base, "opengauss/main/0002_change.sql": base, "kingbase/main/0002_change.sql": base}, ""},
		{"opengauss 目录里的脚本带 statement_timeout", map[string]string{
			"postgres/main/0002_change.sql": base, "opengauss/main/0002_change.sql": withHeader(base, "-- @statement_timeout 30m\n")}, ""},
		{"-- @only 的清单相同、先后不同", map[string]string{
			"postgres/main/0002_change.sql": withHeader(base, onlyPG), "kingbase/main/0002_change.sql": withHeader(base, "-- @only kingbase, postgres, opengauss\n")}, ""},
		{"opengauss 目录里的脚本在 postgres 目录里没有同版本的脚本", map[string]string{
			"postgres/main/0002_change.sql": base, "opengauss/main/0003_change.sql": base}, "在 postgres 目录里没有同一个版本的脚本"},
		{"kingbase 目录里的脚本在 postgres 目录里没有同版本的脚本", map[string]string{
			"postgres/main/0002_change.sql": base, "kingbase/main/0003_change.sql": base}, "在 postgres 目录里没有同一个版本的脚本"},
		{"日志库轨道上的脚本在 postgres 目录里没有同版本的脚本", map[string]string{
			"opengauss/log/0002_change.sql": base}, "在 postgres 目录里没有同一个版本的脚本"},
		{"rollback_safe 不同", map[string]string{
			"postgres/main/0002_change.sql": safe, "opengauss/main/0002_change.sql": base}, "声明的 rollback_safe 不同"},
		{"只有 opengauss 目录里的脚本声明 -- @only", map[string]string{
			"postgres/main/0002_change.sql": base, "opengauss/main/0002_change.sql": withHeader(base, "-- @only opengauss\n")}, "声明的 -- @only 不同"},
		{"-- @only 的清单不同", map[string]string{
			"postgres/main/0002_change.sql": withHeader(base, onlyPG), "kingbase/main/0002_change.sql": withHeader(base, onlyPGDiff)}, "声明的 -- @only 不同"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := loadFiles(c.files)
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

// TestRunSkipsScriptNotForKind 是 -- @only 不包含当前数据库的脚本：版本不执行、直接记为已应用，版本行照常写入，
// execution_ms 记 0，脚本里的语句一条也不下发。
func TestRunSkipsScriptNotForKind(t *testing.T) {
	const guarded = "sqlite/main/0002_sample_guarded.sql"
	fsys := scriptsWith(t, guarded, strings.Replace(readSample(t, guarded), "-- @rollback_safe false\n", "-- @rollback_safe false\n-- @only mysql, postgres\n", 1))
	plan, err := NewPlan(fsys, nil)
	if err != nil {
		t.Fatalf("构造计划失败: %v", err)
	}
	handle := openSQLiteHandle(t)
	var re recorder
	if err := Run(context.Background(), plan, handle, re.options(handle)); err != nil {
		t.Fatalf("执行迁移失败: %v", err)
	}
	// 版本行写成 "轨道:版本:名称:rollback_safe:耗时"。版本 1 的两个版本行照常写入，耗时不确定；版本 2 不执行，
	// rollback_safe 按脚本的声明记录，耗时是 0。
	rows := stringsOf(t, handle, "SELECT track || ':' || version || ':' || name || ':' || rollback_safe || ':' || execution_ms FROM schema_migrations ORDER BY track, version")
	if len(rows) != 3 || !strings.HasPrefix(rows[0], "log:1:sample_init:1:") || !strings.HasPrefix(rows[1], "main:1:sample_init:1:") || rows[2] != "main:2:sample_guarded:0:0" {
		t.Errorf("版本行 = %q, want 版本 1 的两行与 main:2:sample_guarded:0:0", rows)
	}
	for _, statement := range re.sent {
		if strings.Contains(statement, "sample_tokens_key_idx") || strings.Contains(statement, "reason_wide") || strings.Contains(statement, "expired_at") {
			t.Errorf("声明了 -- @only 的脚本里的语句被下发：%q", statement)
		}
	}
	if columns := stringsOf(t, handle, "SELECT name FROM pragma_table_info('sample_tokens') ORDER BY cid"); slices.Contains(columns, "expired_at") {
		t.Errorf("版本 2 没有执行，sample_tokens 上却多出了列 expired_at：%v", columns)
	}
	if !slices.Contains(re.logs, "迁移：main 轨道的版本 2（sample_guarded）不执行，直接记为已应用（脚本声明了 -- @only，不对 sqlite 数据库执行）") {
		t.Errorf("日志里没有写明版本不执行的原因：%q", re.logs)
	}
	// 第二次执行：版本 2 已经记为已应用，不再处理。
	var again recorder
	if err := Run(context.Background(), plan, handle, again.options(handle)); err != nil {
		t.Fatalf("第二次执行迁移失败: %v", err)
	}
	if len(again.sent) != 0 || slices.ContainsFunc(again.logs, func(line string) bool { return strings.Contains(line, "-- @only") }) {
		t.Errorf("第二次执行又处理了版本 2：语句 %q，日志 %q", again.sent, again.logs)
	}
}

// TestRunSQLiteTurnsOffForeignKeyChecks 是 SQLite 上执行迁移的连接在迁移期间关闭外键检查、迁移结束后恢复：重建
// 父表（删掉再建出）不会触发子表上指向它的外键动作，子表的行原样保留；迁移前后连接上的取值相同，迁移之后
// 外键检查照常起作用。
func TestRunSQLiteTurnsOffForeignKeyChecks(t *testing.T) {
	handle := openSQLiteHandle(t)
	pool := livePool(t, handle)
	conn := liveConn(t, pool)
	liveExec(t, conn, "CREATE TABLE sample_parent (id INTEGER PRIMARY KEY, name TEXT)")
	liveExec(t, conn, "CREATE TABLE sample_child (id INTEGER PRIMARY KEY, parent_id INTEGER NOT NULL REFERENCES sample_parent (id) ON DELETE CASCADE)")
	liveExec(t, conn, "INSERT INTO sample_parent (id, name) VALUES (1, 'a')")
	liveExec(t, conn, "INSERT INTO sample_child (id, parent_id) VALUES (1, 1), (2, 1)")
	// 连接池里的连接由用例打开外键检查：迁移把它关掉之后，恢复的是这条连接上原来的取值。
	liveExec(t, conn, "PRAGMA foreign_keys = ON")
	before := liveString(t, conn, "PRAGMA foreign_keys")
	_ = conn.Close()

	// foreignKeys 读出连接池里一条连接上的外键检查取值，读完把连接归还；执行器随后取到的是同一条连接，它结束时
	// 归还的也是这一条。
	foreignKeys := func() string {
		probe := liveConn(t, pool)
		value := liveString(t, probe, "PRAGMA foreign_keys")
		_ = probe.Close()
		return value
	}
	// version 是示例脚本的版本 1 加上重建父表的两条语句；probe 是主库轨道版本 3 上的 Go 迁移，它在迁移期间读出
	// 执行迁移语句的连接上的 foreign_keys。
	version := readSample(t, "sqlite/main/0001_sample_init.sql") +
		"\n-- 重建父表：先删掉，再按原来的结构建出。\n-- @statement\nDROP TABLE IF EXISTS sample_parent\n-- @statement\nCREATE TABLE sample_parent (id INTEGER PRIMARY KEY, name TEXT)\n"
	var during string
	probe := GoVersion{Track: TrackMain, Number: 3, Name: "probe", Kind: KindSchemaGo, RollbackSafe: RollbackSafeYes,
		Run: func(c Context) error { return c.DB().Raw("PRAGMA foreign_keys").Scan(&during).Error }}
	plan, err := NewPlan(scriptsWith(t, "sqlite/main/0001_sample_init.sql", version), []GoVersion{probe})
	if err != nil {
		t.Fatalf("构造计划失败: %v", err)
	}
	if before != "1" {
		t.Fatalf("迁移之前连接上的 foreign_keys = %q, want 1", before)
	}
	if err := Run(context.Background(), plan, handle, (&recorder{}).options(handle)); err != nil {
		t.Fatalf("执行迁移失败: %v", err)
	}
	if during != "0" {
		t.Errorf("迁移期间执行迁移语句的连接上的 foreign_keys = %q, want 0", during)
	}
	if got, want := stringsOf(t, handle, "SELECT id FROM sample_child ORDER BY id"), []string{"1", "2"}; !slices.Equal(got, want) {
		t.Errorf("重建父表之后子表的行 = %v, want %v：外键检查没有在事务开始之前关掉", got, want)
	}
	if after := foreignKeys(); after != before {
		t.Errorf("迁移之后连接上的 foreign_keys = %s，迁移之前是 %s", after, before)
	}
	conn = liveConn(t, pool)
	defer func() { _ = conn.Close() }()
	if _, err := conn.ExecContext(context.Background(), "INSERT INTO sample_child (id, parent_id) VALUES (3, 99)"); err == nil {
		t.Errorf("迁移之后插入指向不存在的父表的行没有报错：外键检查没有恢复")
	}
}

// scriptVersion 给出 kind 的目录里 main 轨道版本 2 的一个结构 SQL 版本，脚本的正文是 body。opengauss、kingbase 目录里
// 的脚本在 postgres 目录里有一个同版本、同名的脚本，它不带 -- @statement_timeout 声明。
func scriptVersion(t *testing.T, kind dialect.Kind, body string) Version {
	t.Helper()
	fsys := fstest.MapFS{scriptPath(kindDirs[kind], TrackMain, 2, "change"): &fstest.MapFile{Data: []byte(body)}}
	if isPostgresFamily(kind) && kind != dialect.PostgreSQL {
		base := body
		for _, line := range strings.Split(body, "\n") {
			if strings.HasPrefix(line, "-- @statement_timeout ") {
				base = strings.Replace(base, line+"\n", "", 1)
			}
		}
		fsys[scriptPath("postgres", TrackMain, 2, "change")] = &fstest.MapFile{Data: []byte(base)}
	}
	scripts, err := LoadScripts(fsys)
	if err != nil {
		t.Fatalf("加载脚本失败: %v", err)
	}
	s := scripts.Script(kind, TrackMain, 2)
	if s == nil {
		t.Fatalf("%s 目录里没有版本 2 的脚本", kindDirs[kind])
	}
	return Version{Track: TrackMain, Number: s.Version, Name: s.Name, Kind: KindSchemaSQL, RollbackSafe: s.RollbackSafe, Checksum: s.Checksum, Script: s}
}

// applyOnScriptedConnection 在脚本驱动上执行一个结构 SQL 版本，kind 决定执行器按哪种数据库执行；执行器写的日志
// 交给 logs。
func applyOnScriptedConnection(t *testing.T, kind dialect.Kind, v Version, d *lockScriptDriver, logs *[]string) error {
	t.Helper()
	pool := scriptedLockPool(t, d)
	conn, err := pool.Conn(context.Background())
	if err != nil {
		t.Fatalf("取出连接失败: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	r := &migrationRun{
		kind: kind, pool: pool, logf: func(format string, args ...any) { *logs = append(*logs, fmt.Sprintf(format, args...)) },
		opts:   Options{Tracks: bothTracks(), LegacyAppTables: sampleLegacyAppTables(), StatementWait: 30 * time.Second},
		schema: "NMLX_TEST", sameDatabase: true, work: conn, runCtx: context.Background(),
	}
	return r.applyScript(TrackMain, v, time.Now(), &versionRecord{})
}

// TestRunAppliesStatementTimeoutOnOpenGauss 是 openGauss 上带 -- @statement_timeout 的版本的执行步骤：开始事务之前在
// 执行迁移语句的连接上执行 SET statement_timeout 并写日志，事务里不再设置事务级的时限，版本结束之后恢复成
// StatementWait；版本执行失败时同样恢复，恢复失败时报错并丢弃这条连接。没有这个声明的版本照旧在事务里设置时限。
func TestRunAppliesStatementTimeoutOnOpenGauss(t *testing.T) {
	const (
		tables   = "SELECT 1 FROM information_schema.tables"
		declared = "-- @rollback_safe false\n-- @statement_timeout 7m\n-- @statement\n" + dropGuarded + "\n"
		plain    = "-- @rollback_safe false\n-- @statement\n" + dropGuarded + "\n"
	)
	t.Run("带声明的版本", func(t *testing.T) {
		d := &lockScriptDriver{}
		// 守卫 hasTable 查到表 t：删表的语句下发。
		d.setAnswer(tables, int64(1))
		var logs []string
		if err := applyOnScriptedConnection(t, dialect.OpenGauss, scriptVersion(t, dialect.OpenGauss, declared), d, &logs); err != nil {
			t.Fatalf("执行版本失败: %v", err)
		}
		got := d.statements()
		for _, c := range []struct {
			what string
			ok   bool
		}{
			{"第一条语句是 SET statement_timeout", len(got) > 0 && got[0] == "SET statement_timeout = 420000"},
			{"事务里没有设置事务级的时限", !slices.ContainsFunc(got, func(s string) bool { return strings.HasPrefix(s, "SET LOCAL statement_timeout") })},
			{"删表的语句在放宽时限之后下发", slices.Index(got, "DROP TABLE t") == 2},
			{"版本行写在同一个事务里", slices.Contains(got, "INSERT INTO \"schema_migrations\" (\"track\", \"version\", \"name\", \"checksum\", \"rollback_safe\", \"applied_at\", \"execution_ms\", \"state\") VALUES ($1, $2, $3, $4, $5, $6, $7, $8)")},
			{"恢复时限的语句在提交之后执行", len(got) == 6 && got[4] == "COMMIT" && got[5] == "SET statement_timeout = 30000"},
		} {
			if !c.ok {
				t.Errorf("%s：连接上执行的语句 = %q", c.what, got)
			}
		}
		if !slices.Contains(logs, "迁移：main 轨道的版本 2（change）按脚本的声明把每条语句的时限放宽为 7m0s") {
			t.Errorf("日志 = %q, want 含放宽时限的一行", logs)
		}
	})
	t.Run("没有声明的版本", func(t *testing.T) {
		d := &lockScriptDriver{}
		d.setAnswer(tables, int64(1))
		var logs []string
		if err := applyOnScriptedConnection(t, dialect.OpenGauss, scriptVersion(t, dialect.OpenGauss, plain), d, &logs); err != nil {
			t.Fatalf("执行版本失败: %v", err)
		}
		got := d.statements()
		if len(got) == 0 || got[0] != "SET LOCAL statement_timeout = 30000" || slices.ContainsFunc(got, func(s string) bool { return strings.HasPrefix(s, "SET statement_timeout") }) {
			t.Errorf("没有声明的版本：连接上执行的语句 = %q, want 以 SET LOCAL statement_timeout = 30000 开始、没有会话级的设置", got)
		}
		if slices.ContainsFunc(logs, func(line string) bool { return strings.Contains(line, "放宽") }) {
			t.Errorf("没有声明的版本写了放宽时限的日志：%q", logs)
		}
	})
	t.Run("版本执行失败之后也恢复时限", func(t *testing.T) {
		d := &lockScriptDriver{}
		d.setAnswer(tables, int64(1))
		d.setFailure("DROP TABLE t", errors.New("模拟的删表失败"))
		var logs []string
		err := applyOnScriptedConnection(t, dialect.OpenGauss, scriptVersion(t, dialect.OpenGauss, declared), d, &logs)
		if err == nil || !strings.Contains(err.Error(), "模拟的删表失败") {
			t.Fatalf("报错 = %v, want 含「模拟的删表失败」", err)
		}
		if got := d.statements(); len(got) != 5 || got[3] != "ROLLBACK" || got[4] != "SET statement_timeout = 30000" {
			t.Errorf("报错之后连接上执行的语句 = %q, want 以 ROLLBACK、SET statement_timeout = 30000 结束", got)
		}
	})
	t.Run("恢复时限失败", func(t *testing.T) {
		d := &lockScriptDriver{}
		d.setAnswer(tables, int64(1))
		d.setFailure("SET statement_timeout = 30000", errors.New("模拟的恢复失败"))
		var logs []string
		err := applyOnScriptedConnection(t, dialect.OpenGauss, scriptVersion(t, dialect.OpenGauss, declared), d, &logs)
		if err == nil || !strings.Contains(err.Error(), "语句时限在版本结束之后没有恢复成执行之前的取值") || !strings.Contains(err.Error(), "模拟的恢复失败") {
			t.Fatalf("报错 = %v, want 写明语句时限没有恢复并包装数据库的错误", err)
		}
		if d.closes() != 1 {
			t.Errorf("驱动连接被关闭 %d 次, want 1 次：没有恢复设置的连接不能回到连接池", d.closes())
		}
	})
	t.Run("设置时限失败时不执行版本", func(t *testing.T) {
		d := &lockScriptDriver{}
		d.setFailure("SET statement_timeout = 420000", errors.New("模拟的设置失败"))
		var logs []string
		err := applyOnScriptedConnection(t, dialect.OpenGauss, scriptVersion(t, dialect.OpenGauss, declared), d, &logs)
		if err == nil || !strings.Contains(err.Error(), "之前按脚本的声明放宽语句时限失败") || !strings.Contains(err.Error(), "模拟的设置失败") {
			t.Fatalf("报错 = %v, want 写明放宽语句时限的步骤失败并包装数据库的错误", err)
		}
		if got := d.statements(); len(got) != 1 || got[0] != "SET statement_timeout = 420000" {
			t.Errorf("设置时限失败之后又执行了语句：%q", got)
		}
	})
}

// TestRunAppliesForeignKeyChecksOnMySQL 是 MySQL 上带 -- @foreign_key_checks off 的版本的执行步骤：执行之前读出并
// 记住连接上 foreign_key_checks 的当前值，再把它关闭；版本结束之后恢复成记住的值，版本执行失败时同样恢复，恢复
// 失败时报错并丢弃这条连接。没有这个声明的版本不改动外键检查。这里的脚本都声明为 rollback_safe false：MySQL 上
// 这样的脚本在第一条语句之前写入状态为 running 的版本行，执行完之后把这一行改成 done。
func TestRunAppliesForeignKeyChecksOnMySQL(t *testing.T) {
	const (
		reads    = "SELECT @@session.foreign_key_checks"
		tables   = "SELECT 1 FROM information_schema.tables"
		column   = "SELECT 1 FROM information_schema.columns"
		declared = "-- @rollback_safe false\n-- @foreign_key_checks off\n-- @statement\n" +
			"{{- if hasColumn \"t\" \"c\"}}\nALTER TABLE t DROP COLUMN c\n{{- end }}\n"
		plain = "-- @rollback_safe false\n-- @statement\n" + dropGuarded + "\n"
	)
	// runningRow 是写入 running 行的语句，doneRow 是把这一行改成 done 的语句：标识符按 MySQL 的写法加反引号。
	runningRow := "INSERT INTO `schema_migrations` (`track`, `version`, `name`, `checksum`, `rollback_safe`, `applied_at`, `execution_ms`, `state`) VALUES (?, ?, ?, ?, ?, ?, ?, ?)"
	doneRow := "UPDATE `schema_migrations` SET `state` = ?, `applied_at` = ?, `execution_ms` = ? WHERE `track` = ? AND `version` = ?"
	t.Run("带声明的版本", func(t *testing.T) {
		d := &lockScriptDriver{}
		d.setAnswer(reads, int64(1))
		// 守卫 hasColumn 查到列 c：删列的语句下发。
		d.setAnswer(column, int64(1))
		var logs []string
		if err := applyOnScriptedConnection(t, dialect.MySQL, scriptVersion(t, dialect.MySQL, declared), d, &logs); err != nil {
			t.Fatalf("执行版本失败: %v", err)
		}
		want := []string{reads, "SET SESSION foreign_key_checks = 0", runningRow, "SELECT 1 FROM information_schema.columns WHERE table_schema = DATABASE() AND table_name = ? AND column_name = ?", "ALTER TABLE t DROP COLUMN c", doneRow, "SET SESSION foreign_key_checks = 1"}
		if got := d.statements(); !slices.Equal(got, want) {
			t.Errorf("连接上执行的语句 = %q\nwant %q", got, want)
		}
	})
	t.Run("恢复成关闭之前的取值", func(t *testing.T) {
		d := &lockScriptDriver{}
		d.setAnswer(reads, int64(0))
		d.setAnswer(column, int64(1))
		var logs []string
		if err := applyOnScriptedConnection(t, dialect.MySQL, scriptVersion(t, dialect.MySQL, declared), d, &logs); err != nil {
			t.Fatalf("执行版本失败: %v", err)
		}
		if got := d.statements(); got[len(got)-1] != "SET SESSION foreign_key_checks = 0" {
			t.Errorf("连接上执行的语句 = %q, want 以 SET SESSION foreign_key_checks = 0 结束", got)
		}
	})
	t.Run("没有声明的版本", func(t *testing.T) {
		d := &lockScriptDriver{}
		d.setAnswer(tables, int64(1))
		var logs []string
		if err := applyOnScriptedConnection(t, dialect.MySQL, scriptVersion(t, dialect.MySQL, plain), d, &logs); err != nil {
			t.Fatalf("执行版本失败: %v", err)
		}
		if got := d.statements(); slices.ContainsFunc(got, func(s string) bool { return strings.Contains(s, "foreign_key_checks") }) {
			t.Errorf("没有声明的版本改动了外键检查：%q", got)
		}
	})
	t.Run("版本执行失败之后也恢复", func(t *testing.T) {
		d := &lockScriptDriver{}
		d.setAnswer(reads, int64(1))
		d.setAnswer(column, int64(1))
		d.setFailure("ALTER TABLE t DROP COLUMN c", errors.New("模拟的删列失败"))
		var logs []string
		err := applyOnScriptedConnection(t, dialect.MySQL, scriptVersion(t, dialect.MySQL, declared), d, &logs)
		if err == nil || !strings.Contains(err.Error(), "模拟的删列失败") {
			t.Fatalf("报错 = %v, want 含「模拟的删列失败」", err)
		}
		if got := d.statements(); got[len(got)-1] != "SET SESSION foreign_key_checks = 1" {
			t.Errorf("报错之后连接上执行的语句 = %q, want 以 SET SESSION foreign_key_checks = 1 结束", got)
		}
	})
	t.Run("恢复失败", func(t *testing.T) {
		d := &lockScriptDriver{}
		d.setAnswer(reads, int64(1))
		d.setFailure("SET SESSION foreign_key_checks = 1", errors.New("模拟的恢复失败"))
		var logs []string
		err := applyOnScriptedConnection(t, dialect.MySQL, scriptVersion(t, dialect.MySQL, declared), d, &logs)
		if err == nil || !strings.Contains(err.Error(), "外键检查在版本结束之后没有恢复成执行之前的取值") || !strings.Contains(err.Error(), "模拟的恢复失败") {
			t.Fatalf("报错 = %v, want 写明外键检查没有恢复并包装数据库的错误", err)
		}
		if d.closes() != 1 {
			t.Errorf("驱动连接被关闭 %d 次, want 1 次：没有恢复设置的连接不能回到连接池", d.closes())
		}
	})
	t.Run("读出当前取值失败时不执行版本", func(t *testing.T) {
		d := &lockScriptDriver{}
		d.setFailure(reads, errors.New("模拟的读取失败"))
		var logs []string
		err := applyOnScriptedConnection(t, dialect.MySQL, scriptVersion(t, dialect.MySQL, declared), d, &logs)
		if err == nil || !strings.Contains(err.Error(), "之前按脚本的声明关闭外键检查失败") || !strings.Contains(err.Error(), "模拟的读取失败") {
			t.Fatalf("报错 = %v, want 写明关闭外键检查的步骤失败并包装数据库的错误", err)
		}
		if got := d.statements(); len(got) != 1 || got[0] != reads {
			t.Errorf("读出取值失败之后又执行了语句：%q", got)
		}
	})
}
