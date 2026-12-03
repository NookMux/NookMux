package dbmigrate

import (
	"errors"
	"io/fs"
	"regexp"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	dbschema "github.com/NookMux/NookMux/internal/store/db/schema"
	"github.com/NookMux/NookMux/internal/store/dialect"
)

// initScriptRoot 是嵌入目录里脚本所在的子目录，其下按数据库种类与轨道分目录。
const initScriptRoot = "sql"

// initScriptName 是版本 1 初始脚本的文件名。
const initScriptName = "0001_init.sql"

// initScriptMarker 是脚本里开始一条语句的标记行。
const initScriptMarker = "-- @statement"

// initScriptDeclaration 是版本 1 脚本第一行的 rollback_safe 声明。版本 1 只建表和建索引，应用之后，只认识
// 更早版本的程序仍能对这个库启动。
const initScriptDeclaration = "-- @rollback_safe true"

// 两条轨道在脚本目录里的子目录名。
const (
	initTrackMain = "main"
	initTrackLog  = "log"
)

// initScriptPath 返回 kind 库、track 轨道的版本 1 脚本在嵌入目录里的路径。种类目录里没有这个脚本时，
// PostgreSQL 家族的数据库（openGauss、金仓）退回 postgres 目录。
func initScriptPath(t *testing.T, kind dialect.Kind, track string) string {
	t.Helper()
	paths := []string{initScriptRoot + "/" + string(kind) + "/" + track + "/" + initScriptName}
	if initFamily(t, kind) == dialect.FamilyPostgreSQL && kind != dialect.PostgreSQL {
		paths = append(paths, initScriptRoot+"/postgres/"+track+"/"+initScriptName)
	}
	for _, path := range paths {
		_, err := fs.Stat(dbschema.ScriptFS, path)
		switch {
		case err == nil:
			return path
		case errors.Is(err, fs.ErrNotExist):
			continue
		default:
			t.Fatalf("检查脚本 %s 是否存在失败: %v", path, err)
		}
	}
	t.Fatalf("%s 库的 %s 轨道没有版本 1 脚本（查找过 %s）", kind, track, strings.Join(paths, " 与 "))
	return ""
}

// initScriptStatements 读出 kind 库、track 轨道的版本 1 脚本，核对格式之后返回它的语句，每条语句首尾的空白
// 已去掉。
func initScriptStatements(t *testing.T, kind dialect.Kind, track string) []string {
	t.Helper()
	path := initScriptPath(t, kind, track)
	raw, err := fs.ReadFile(dbschema.ScriptFS, path)
	if err != nil {
		t.Fatalf("读取脚本 %s 失败: %v", path, err)
	}
	return splitInitScript(t, path, string(raw))
}

// splitInitScript 核对一份版本 1 脚本的格式，再按标记行把它切成语句。格式：换行符是 LF，全文只含 ASCII 字符，
// 没有制表符、空行与行尾空白，文件以单个换行符结束；第一行是 rollback_safe 声明，其后只有标记行与语句，
// 没有注释。
func splitInitScript(t *testing.T, path, text string) []string {
	t.Helper()
	if strings.ContainsRune(text, '\r') {
		t.Fatalf("脚本 %s 含回车符：换行符必须是 LF", path)
	}
	if !strings.HasSuffix(text, "\n") {
		t.Fatalf("脚本 %s 的末尾不是换行符", path)
	}
	notASCII := func(r rune) bool { return r >= utf8.RuneSelf }
	lines := strings.Split(strings.TrimSuffix(text, "\n"), "\n")
	for no, line := range lines {
		switch {
		case line == "":
			t.Fatalf("脚本 %s 的第 %d 行是空行", path, no+1)
		case strings.ContainsRune(line, '\t'):
			t.Fatalf("脚本 %s 的第 %d 行含制表符", path, no+1)
		case strings.TrimRight(line, " \t") != line:
			t.Fatalf("脚本 %s 的第 %d 行的行尾有空白", path, no+1)
		case strings.IndexFunc(line, notASCII) >= 0:
			t.Fatalf("脚本 %s 的第 %d 行含非 ASCII 字符：语句是自动建表发出的原文，只由 ASCII 字符组成", path, no+1)
		}
	}
	if lines[0] != initScriptDeclaration {
		t.Fatalf("脚本 %s 的第一行是 %q，应为 rollback_safe 声明 %q", path, lines[0], initScriptDeclaration)
	}
	var statements, block []string
	// flush 结束当前的语句块：整块去掉首尾的空白之后是一条语句，空的语句块不算语句。
	flush := func() {
		if statement := strings.TrimSpace(strings.Join(block, "\n")); statement != "" {
			statements = append(statements, statement)
		}
		block = nil
	}
	started := false
	for no, line := range lines[1:] {
		switch {
		case line == initScriptMarker:
			started = true
			flush()
		case !started || strings.HasPrefix(line, "--"):
			t.Fatalf("脚本 %s 的第 %d 行是 %q：rollback_safe 声明只写在第一行，其后每条语句以单独一行的 %s 开始，语句不带注释",
				path, no+2, line, initScriptMarker)
		default:
			block = append(block, line)
		}
	}
	flush()
	return statements
}

// TestInitScriptStatements 核对版本 1 脚本的格式、目录布局与内容。格式见 splitInitScript：第一行是
// rollback_safe 声明，其后只有标记行与语句，全文是 ASCII 字符、LF 换行，没有空行、行尾空白与制表符。
// 布局上，openGauss 的两条轨道与金仓的日志库轨道取 postgres 目录的脚本，其余取各自种类目录的脚本。
// 内容上，每条语句以 CREATE TABLE、CREATE INDEX 或 CREATE UNIQUE INDEX 开始，不带末尾分号，没有模板
// 写法；主库轨道建 25 张表与 86 个索引（MySQL 的索引写在建表语句里），日志库轨道只建 logs 表与它的
// 14 个索引。
func TestInitScriptStatements(t *testing.T) {
	for _, kind := range []dialect.Kind{dialect.SQLite, dialect.MySQL, dialect.PostgreSQL, dialect.OpenGauss, dialect.Kingbase, dialect.Dameng} {
		indexes, logIndexes := 86, 14
		if kind == dialect.MySQL {
			indexes, logIndexes = 0, 0
		}
		for _, track := range []string{initTrackMain, initTrackLog} {
			t.Run(string(kind)+"/"+track, func(t *testing.T) {
				directory := string(kind)
				if kind == dialect.OpenGauss || (kind == dialect.Kingbase && track == initTrackLog) {
					directory = string(dialect.PostgreSQL)
				}
				if path := initScriptPath(t, kind, track); path != initScriptRoot+"/"+directory+"/"+track+"/"+initScriptName {
					t.Errorf("%s 库 %s 轨道的版本 1 脚本取自 %s，应在 %s 目录下", kind, track, path, directory)
				}
				statements := initScriptStatements(t, kind, track)
				wantTables, wantIndexes := 25, indexes
				if track == initTrackLog {
					wantTables, wantIndexes = 1, logIndexes
				}
				tableStatements, indexStatements := 0, 0
				for _, statement := range statements {
					switch {
					case strings.HasPrefix(statement, "CREATE TABLE "):
						tableStatements++
					case strings.HasPrefix(statement, "CREATE INDEX "), strings.HasPrefix(statement, "CREATE UNIQUE INDEX "):
						indexStatements++
					default:
						t.Fatalf("版本 1 脚本里有一条不是建表或建索引的语句: %s", statement)
					}
					if strings.HasSuffix(statement, ";") {
						t.Fatalf("版本 1 脚本里的语句带末尾分号: %s", statement)
					}
					if strings.Contains(statement, "{{") {
						t.Fatalf("版本 1 脚本里的语句含模板写法: %s", statement)
					}
				}
				if tableStatements != wantTables || indexStatements != wantIndexes {
					t.Errorf("%s 库 %s 轨道的版本 1 脚本有 %d 条建表语句、%d 条建索引语句，应为 %d 条、%d 条",
						kind, track, tableStatements, indexStatements, wantTables, wantIndexes)
				}
				if track != initTrackLog {
					return
				}
				for _, statement := range statements {
					if !initLogsStatement.MatchString(statement) {
						t.Errorf("%s 库日志库轨道的版本 1 脚本里有一条语句建的不是 logs 表或它的索引: %s", kind, statement)
					}
				}
			})
		}
	}
}

// initLogsStatement 匹配建 logs 表的语句与在 logs 表上建索引的语句，标识符由反引号或双引号括起来。
var initLogsStatement = regexp.MustCompile("^CREATE (?:TABLE [\"`]logs[\"`]|(?:UNIQUE )?INDEX (?:IF NOT EXISTS )?[\"`][^\"`]+[\"`] ON [\"`]logs[\"`]\\s*\\()")

// TestNormalizeInitDefault 核对默认值的比较口径：PostgreSQL 系的默认值文本去掉类型转换，其余数据库的文本原样保留。
func TestNormalizeInitDefault(t *testing.T) {
	cases := []struct {
		family dialect.Family
		def    string
		want   string
	}{
		{dialect.FamilyPostgreSQL, "''::text", "''"},
		{dialect.FamilyPostgreSQL, "''::character varying", "''"},
		{dialect.FamilyPostgreSQL, "'default'::pg_catalog.varchar", "'default'"},
		{dialect.FamilyPostgreSQL, "'-1'::integer", "'-1'"},
		{dialect.FamilyPostgreSQL, "nextval('channels_id_seq'::regclass)", "nextval('channels_id_seq')"},
		{dialect.FamilyPostgreSQL, "(-1)", "(-1)"},
		{dialect.FamilySQLite, "\"\"", "\"\""},
		{dialect.FamilyMySQL, "''", "''"},
		{dialect.FamilyDameng, "''", "''"},
	}
	for _, c := range cases {
		if got := normalizeInitDefault(c.family, c.def); got != c.want {
			t.Errorf("家族 %s 的默认值 %q 去掉类型转换之后是 %q，应为 %q", c.family, c.def, got, c.want)
		}
	}
}

// TestDiffInitLines 核对结构文本行的比较：只在期望一侧的行记为缺少，只在实际一侧的行记为多出。
func TestDiffInitLines(t *testing.T) {
	want := []string{"表 a", "列 a.x 类型=int 可空=false 默认值=0 自增=false 主键=true", "索引 a.i 唯一=false 列=[x] 条件=无"}
	got := []string{"表 a", "列 a.x 类型=int 可空=false 默认值=1 自增=false 主键=true", "索引 a.j 唯一=false 列=[x] 条件=无"}
	missing, extra := diffInitLines(want, got)
	if !slices.Equal(missing, []string{"列 a.x 类型=int 可空=false 默认值=0 自增=false 主键=true", "索引 a.i 唯一=false 列=[x] 条件=无"}) ||
		!slices.Equal(extra, []string{"列 a.x 类型=int 可空=false 默认值=1 自增=false 主键=true", "索引 a.j 唯一=false 列=[x] 条件=无"}) {
		t.Errorf("比较结果与预期不同：缺少 %v，多出 %v", missing, extra)
	}
	if missing, extra = diffInitLines(want, slices.Clone(want)); len(missing) != 0 || len(extra) != 0 {
		t.Errorf("相同的两组结构文本行比较之后有差异：缺少 %v，多出 %v", missing, extra)
	}
}
