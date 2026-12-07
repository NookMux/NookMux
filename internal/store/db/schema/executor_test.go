package dbschema

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	ogpq "gitcode.com/opengauss/openGauss-connector-go-pq"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	"github.com/NookMux/NookMux/internal/store/dialect"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// recorder 记录执行器交给 ObserveStatement 的语句与进度日志：seen 是交出的每一条语句，sent 是它们的文本。
type recorder struct {
	seen []Statement
	sent []string
	logs []string
}

// options 给出对 handle 执行主库与日志库两条轨道的参数：应用表清单取示例表，主库句柄就是 handle，交给
// ObserveStatement 的语句都记录下来。
func (re *recorder) options(handle *dbstore.Handle) Options {
	return Options{
		Tracks: bothTracks(), LegacyAppTables: sampleLegacyAppTables(), MainDB: handle,
		Logf: func(format string, args ...any) { re.logs = append(re.logs, fmt.Sprintf(format, args...)) },
		ObserveStatement: func(s Statement) {
			re.seen = append(re.seen, s)
			re.sent = append(re.sent, s.Text)
		},
	}
}

// bothTracks 是日志库与主库同库时执行的两条轨道。
func bothTracks() []Track { return []Track{TrackMain, TrackLog} }

// sampleLegacyAppTables 给出示例脚本两条轨道判定全新库还是存量库所用的应用表名清单：主库轨道是主库轨道的版本 1 建出
// 的示例表里除日志表之外的 sample_tokens，日志库轨道只有日志表 sample_logs。
func sampleLegacyAppTables() map[Track][]string {
	return map[Track][]string{
		TrackMain: {"sample_tokens"},
		TrackLog:  {"sample_logs"},
	}
}

// squash 把语句里的连续空白压成一个空格，用于比较语句文本。
func squash(text string) string {
	return strings.Join(strings.Fields(text), " ")
}

// squashed 把一批语句逐条压缩空白。
func squashed(statements []string) []string {
	out := make([]string, len(statements))
	for i, s := range statements {
		out[i] = squash(s)
	}
	return out
}

// stringsOf 在 handle 上执行一条只取第一列的查询，返回每一行的第一列。
func stringsOf(t *testing.T, handle *dbstore.Handle, query string, args ...any) []string {
	t.Helper()
	pool, err := handle.SQLDB()
	if err != nil {
		t.Fatalf("取出连接池失败: %v", err)
	}
	rows, err := pool.Query(query, args...)
	if err != nil {
		t.Fatalf("执行 %q 失败: %v", query, err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var value string
		if err := rows.Scan(&value); err != nil {
			t.Fatalf("读取 %q 的结果失败: %v", query, err)
		}
		out = append(out, value)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("读取 %q 的结果失败: %v", query, err)
	}
	return out
}

// appliedRows 返回版本表里的全部版本行，每一行写成 "轨道:版本:名称:rollback_safe"。
func appliedRows(t *testing.T, handle *dbstore.Handle) []string {
	t.Helper()
	return stringsOf(t, handle, "SELECT track || ':' || version || ':' || name || ':' || rollback_safe FROM schema_migrations ORDER BY track, version")
}

// schemaObjects 返回库里全部表、索引与视图的建出语句，用来比较结构。
func schemaObjects(t *testing.T, handle *dbstore.Handle) []string {
	t.Helper()
	return stringsOf(t, handle, "SELECT type || ' ' || name || ' ' || COALESCE(sql, '') FROM sqlite_master WHERE name NOT LIKE 'sqlite_%' ORDER BY type, name")
}

// tableNames 返回库里全部表名。
func tableNames(t *testing.T, handle *dbstore.Handle) []string {
	t.Helper()
	return stringsOf(t, handle, "SELECT name FROM sqlite_master WHERE type = 'table' ORDER BY name")
}

// createLegacySampleTables 按版本 1 的旧结构建出示例表，模拟旧版本程序留下的、还没有版本表的库。
func createLegacySampleTables(t *testing.T, handle *dbstore.Handle) {
	t.Helper()
	for _, statement := range []struct {
		sql  string
		vars []any
	}{
		{"CREATE TABLE ? (\n\t? INTEGER PRIMARY KEY,\n\t? TEXT NOT NULL,\n\t? VARCHAR(64),\n\t? VARCHAR(32)\n)",
			[]any{clause.Table{Name: "sample_tokens"}, clause.Column{Name: "id"}, clause.Column{Name: "key"}, clause.Column{Name: "name"}, clause.Column{Name: "reason"}}},
		{"CREATE INDEX ? ON ? (?)", []any{clause.Column{Name: "sample_tokens_old_idx"}, clause.Table{Name: "sample_tokens"}, clause.Column{Name: "name"}}},
		{"CREATE TABLE ? (\n\t? INTEGER PRIMARY KEY,\n\t? TEXT\n)", []any{clause.Table{Name: "sample_logs"}, clause.Column{Name: "id"}, clause.Column{Name: "message"}}},
	} {
		if err := handle.Exec(statement.sql, statement.vars...).Error; err != nil {
			t.Fatalf("建出示例表失败: %v", err)
		}
	}
}

// scriptsWith 把测试数据目录复制成一个内存文件系统，并把 replace 这个文件的内容换成 body。
func scriptsWith(t *testing.T, replace, body string) fs.FS {
	t.Helper()
	files := fstest.MapFS{}
	err := fs.WalkDir(os.DirFS("testdata/scripts"), ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		data, err := os.ReadFile(filepath.Join("testdata/scripts", filepath.FromSlash(p)))
		if err != nil {
			return err
		}
		files[p] = &fstest.MapFile{Data: data}
		return nil
	})
	if err != nil {
		t.Fatalf("读取示例脚本失败: %v", err)
	}
	files[replace] = &fstest.MapFile{Data: []byte(body)}
	return files
}

// wantSent 是示例脚本在一个全新的同库上执行时下发的全部语句（空白已压缩）。
var wantSent = squashed([]string{
	"CREATE TABLE sample_tokens (\n\tid INTEGER PRIMARY KEY,\n\tkey TEXT NOT NULL,\n\tname VARCHAR(64),\n\treason VARCHAR(32)\n)",
	"CREATE INDEX sample_tokens_old_idx ON sample_tokens (name)",
	"CREATE TABLE sample_logs (\n\tid INTEGER PRIMARY KEY,\n\tmessage TEXT\n)",
	"ALTER TABLE sample_tokens ADD COLUMN expired_at DATETIME",
	"CREATE INDEX IF NOT EXISTS sample_tokens_key_idx ON sample_tokens (key)",
	"DROP INDEX sample_tokens_old_idx",
	"ALTER TABLE sample_tokens ADD COLUMN reason_wide VARCHAR(64)",
})

// wantChangeOnly 是版本 2 的四条语句（空白已压缩）：存量库与再次执行时下发的语句都在它们之中。
var wantChangeOnly = wantSent[3:]

// wantFreshRows 是全新的同库执行之后的版本行。
var wantFreshRows = []string{"log:1:sample_init:1", "main:1:sample_init:1", "main:2:sample_guarded:0"}

// wantLegacyRows 是存量库执行之后的版本行。
var wantLegacyRows = []string{"log:0:baseline:1", "log:1:sample_init:1", "main:0:baseline:1", "main:1:sample_init:1", "main:2:sample_guarded:0"}

// TestRunFreshSameDatabase 是全新的同库：两条轨道从版本 1 起执行，主库轨道的版本 1 建出日志表之后，
// 日志库轨道的版本 1 不执行、直接记为已应用，每个版本执行完成之后才有它的版本行。
func TestRunFreshSameDatabase(t *testing.T) {
	handle := openSQLiteHandle(t)
	var re recorder
	if err := Run(context.Background(), samplePlan(t), handle, re.options(handle)); err != nil {
		t.Fatalf("执行迁移失败: %v", err)
	}
	if got := appliedRows(t, handle); !slices.Equal(got, wantFreshRows) {
		t.Errorf("版本行 = %v, want %v", got, wantFreshRows)
	}
	if got := squashed(re.sent); !slices.Equal(got, wantSent) {
		t.Errorf("下发的语句 = %q, want %q", got, wantSent)
	}
	if got, want := tableNames(t, handle), []string{"sample_logs", "sample_tokens", "schema_migrations"}; !slices.Equal(got, want) {
		t.Errorf("表 = %v, want %v", got, want)
	}
	if got, want := stringsOf(t, handle, "SELECT name FROM pragma_table_info('sample_tokens') ORDER BY cid"), []string{"id", "key", "name", "reason", "expired_at", "reason_wide"}; !slices.Equal(got, want) {
		t.Errorf("sample_tokens 的列 = %v, want %v", got, want)
	}
	if got, want := stringsOf(t, handle, "SELECT name FROM pragma_index_list('sample_tokens') WHERE origin = 'c'"), []string{"sample_tokens_key_idx"}; !slices.Equal(got, want) {
		t.Errorf("sample_tokens 的索引 = %v, want %v", got, want)
	}
	// 执行过的版本行带着执行耗时与应用时间。
	if got, want := stringsOf(t, handle, "SELECT version || ':' || (execution_ms >= 0) || ':' || (applied_at > 0) FROM schema_migrations WHERE track = 'main' ORDER BY version"), []string{"1:1:1", "2:1:1"}; !slices.Equal(got, want) {
		t.Errorf("main 轨道版本行的耗时与时间 = %v, want %v", got, want)
	}
	for _, want := range []string{
		"迁移：main 轨道还没有版本行，判定为全新库：从版本 1 起执行",
		"迁移：log 轨道还没有版本行，判定为全新库：从版本 1 起执行",
		"迁移：main 轨道的版本 1（sample_init）开始",
		"迁移：main 轨道的版本 2（sample_guarded）开始",
		"迁移：log 轨道的版本 1（sample_init）不执行，直接记为已应用（日志库与主库同库，表已经由主库轨道的版本 1 建出）",
	} {
		if !slices.Contains(re.logs, want) {
			t.Errorf("进度日志里没有 %q；日志：%q", want, re.logs)
		}
	}
	for _, want := range []string{"main 轨道的版本 1（sample_init）", "main 轨道的版本 2（sample_guarded）"} {
		ended := false
		for _, line := range re.logs {
			if strings.HasPrefix(line, "迁移："+want+"结束，耗时 ") && strings.HasSuffix(line, " 毫秒") {
				ended = true
			}
		}
		if !ended {
			t.Errorf("进度日志里没有 %q 的结束行；日志：%q", want, re.logs)
		}
	}
}

// TestRunTwiceSendsOnlyRepeatableStatements 是同一个库再执行一遍：不再判定全新库还是存量库，不发任何
// 建表改表语句，处在守卫之内的语句都不下发，结构不变。
func TestRunTwiceSendsOnlyRepeatableStatements(t *testing.T) {
	handle := openSQLiteHandle(t)
	var first recorder
	if err := Run(context.Background(), samplePlan(t), handle, first.options(handle)); err != nil {
		t.Fatalf("第一次执行失败: %v", err)
	}
	before := schemaObjects(t, handle)
	var second recorder
	if err := Run(context.Background(), samplePlan(t), handle, second.options(handle)); err != nil {
		t.Fatalf("第二次执行失败: %v", err)
	}
	if len(second.sent) != 0 {
		t.Errorf("没有尚未应用的版本时仍然下发了语句：%q", second.sent)
	}
	if got := schemaObjects(t, handle); !slices.Equal(got, before) {
		t.Errorf("第二次执行改动了结构：%q → %q", before, got)
	}
	if got := appliedRows(t, handle); !slices.Equal(got, wantFreshRows) {
		t.Errorf("版本行 = %v, want %v", got, wantFreshRows)
	}
	for _, line := range second.logs {
		if strings.Contains(line, "判定为") || strings.Contains(line, "开始") {
			t.Errorf("没有尚未应用的版本时仍然有进度日志：%q", line)
		}
	}

	// 版本 2 的行被去掉之后再执行一遍：处在守卫之内的三条语句都不下发，带 IF NOT EXISTS 的语句照常下发，
	// 重复执行不报错，结构不变，版本行补回来。
	if err := handle.Exec("DELETE FROM ? WHERE ? = 'main' AND ? = 2", clause.Table{Name: "schema_migrations"}, clause.Column{Name: "track"}, clause.Column{Name: "version"}).Error; err != nil {
		t.Fatalf("去掉版本 2 的版本行失败: %v", err)
	}
	var third recorder
	if err := Run(context.Background(), samplePlan(t), handle, third.options(handle)); err != nil {
		t.Fatalf("第三次执行失败: %v", err)
	}
	if got, want := squashed(third.sent), []string{"CREATE INDEX IF NOT EXISTS sample_tokens_key_idx ON sample_tokens (key)"}; !slices.Equal(got, want) {
		t.Errorf("重复执行版本 2 时下发的语句 = %q, want %q", got, want)
	}
	if got := schemaObjects(t, handle); !slices.Equal(got, before) {
		t.Errorf("重复执行版本 2 改动了结构：%q → %q", before, got)
	}
	if got := appliedRows(t, handle); !slices.Equal(got, wantFreshRows) {
		t.Errorf("版本行 = %v, want %v", got, wantFreshRows)
	}
}

// describeStatements 把一批语句写成 "轨道:版本:序号:文本" 的清单，语句文本里的空白已压缩。
func describeStatements(statements []Statement) []string {
	out := make([]string, len(statements))
	for i, s := range statements {
		out[i] = fmt.Sprintf("%s:%d:%d:%s", s.Track, s.Version, s.Index, squash(s.Text))
	}
	return out
}

// wantStatements 是示例脚本在一个全新的同库上执行时交给 ObserveStatement 的全部语句：主库轨道版本 1 的三条
// 语句与版本 2 的四条语句。日志库轨道的版本 1 在同库上不执行，没有语句交给它。
var wantStatements = []string{
	"main:1:1:" + wantSent[0], "main:1:2:" + wantSent[1], "main:1:3:" + wantSent[2],
	"main:2:1:" + wantSent[3], "main:2:2:" + wantSent[4], "main:2:3:" + wantSent[5], "main:2:4:" + wantSent[6],
}

// TestObserveStatements 是语句观测入口交给调用方的语句：每条脚本语句在下发之前交出一次，带着轨道、版本号、
// 语句序号与文本；守卫查询、建系统表、写版本行与 Go 迁移自己发出的语句不交出。
func TestObserveStatements(t *testing.T) {
	t.Run("全新的同库", func(t *testing.T) {
		handle := openSQLiteHandle(t)
		backfill := GoVersion{Track: TrackMain, Number: 3, Name: "backfill", Kind: KindDataTx, RollbackSafe: RollbackSafeYes, Run: insertToken(1)}
		var re recorder
		if err := Run(context.Background(), samplePlan(t, backfill), handle, re.options(handle)); err != nil {
			t.Fatalf("执行迁移失败: %v", err)
		}
		if got := describeStatements(re.seen); !slices.Equal(got, wantStatements) {
			t.Errorf("交出的语句 = %q, want %q", got, wantStatements)
		}
	})
	t.Run("独立的日志库", func(t *testing.T) {
		logDB := openSQLiteHandle(t)
		var re recorder
		opts := re.options(logDB)
		opts.Tracks = []Track{TrackLog}
		if err := Run(context.Background(), samplePlan(t), logDB, opts); err != nil {
			t.Fatalf("执行日志库迁移失败: %v", err)
		}
		want := []string{"log:1:1:" + wantSent[2]}
		if got := describeStatements(re.seen); !slices.Equal(got, want) {
			t.Errorf("交出的语句 = %q, want %q", got, want)
		}
	})
	t.Run("执行失败的语句在下发之前已经交出", func(t *testing.T) {
		handle := openSQLiteHandle(t)
		if err := handle.Exec("CREATE TABLE ? (? INTEGER PRIMARY KEY, ? TEXT)", clause.Table{Name: "sample_logs"}, clause.Column{Name: "id"}, clause.Column{Name: "message"}).Error; err != nil {
			t.Fatalf("建出示例日志表失败: %v", err)
		}
		var re recorder
		if err := Run(context.Background(), samplePlan(t), handle, re.options(handle)); err == nil {
			t.Fatalf("只有一部分应用表的库上，版本 2 的第一条语句应当执行失败")
		}
		// 版本 2 的第一条语句执行失败，执行器随即停止：只有它交给了调用方。
		want := []string{"main:2:1:" + wantSent[3]}
		if got := describeStatements(re.seen); !slices.Equal(got, want) {
			t.Errorf("交出的语句 = %q, want %q", got, want)
		}
	})
}

// readSample 读取测试数据目录里的一个示例脚本。
func readSample(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata/scripts", filepath.FromSlash(path)))
	if err != nil {
		t.Fatalf("读取示例脚本 %s 失败: %v", path, err)
	}
	return string(data)
}

// TestRunLegacySameDatabase 是存量的同库：不发任何建表改表语句，只写版本表（基线行与版本 1 的行），
// 然后执行尚未应用的版本 2。日志库轨道按主库轨道的结论处理。
func TestRunLegacySameDatabase(t *testing.T) {
	handle := openSQLiteHandle(t)
	createLegacySampleTables(t, handle)
	var re recorder
	if err := Run(context.Background(), samplePlan(t), handle, re.options(handle)); err != nil {
		t.Fatalf("执行迁移失败: %v", err)
	}
	if got := appliedRows(t, handle); !slices.Equal(got, wantLegacyRows) {
		t.Errorf("版本行 = %v, want %v", got, wantLegacyRows)
	}
	if got := squashed(re.sent); !slices.Equal(got, wantChangeOnly) {
		t.Errorf("下发的语句 = %q, want %q", got, wantChangeOnly)
	}
	if got := stringsOf(t, handle, "SELECT name FROM pragma_table_info('sample_tokens') ORDER BY cid"); !slices.Equal(got, []string{"id", "key", "name", "reason", "expired_at", "reason_wide"}) {
		t.Errorf("sample_tokens 的列 = %v", got)
	}
	for _, want := range []string{
		"迁移：main 轨道还没有版本行，判定为存量库：不执行建表改表的初始脚本，只写版本表",
		"迁移：log 轨道还没有版本行，判定为存量库：不执行建表改表的初始脚本，只写版本表",
	} {
		if !slices.Contains(re.logs, want) {
			t.Errorf("进度日志里没有 %q；日志：%q", want, re.logs)
		}
	}
}

// TestRunLeavesIncompleteLegacyDatabaseToReconciliation 是只建了一部分应用表的库（全新安装在 MySQL 或
// 达梦上执行到一半之后重启的情形）：它被判为存量库，初始脚本不执行；示例脚本里没有对账迁移，缺的表
// 由版本 2 的第一条语句报错暴露出来，执行器不做任何修复。
func TestRunLeavesIncompleteLegacyDatabaseToReconciliation(t *testing.T) {
	handle := openSQLiteHandle(t)
	if err := handle.Exec("CREATE TABLE ? (? INTEGER PRIMARY KEY, ? TEXT)", clause.Table{Name: "sample_logs"}, clause.Column{Name: "id"}, clause.Column{Name: "message"}).Error; err != nil {
		t.Fatalf("建出示例日志表失败: %v", err)
	}
	var re recorder
	err := Run(context.Background(), samplePlan(t), handle, re.options(handle))
	if err == nil || !strings.Contains(err.Error(), "执行main 轨道的版本 2（sample_guarded）的第 1 条语句失败") {
		t.Fatalf("报错 = %v, want 含「执行轨道 main 轨道的版本 2（sample_guarded）的第 1 条语句失败」", err)
	}
	if !slices.Contains(re.logs, "迁移：main 轨道还没有版本行，判定为存量库：不执行建表改表的初始脚本，只写版本表") {
		t.Errorf("只有一部分应用表的库没有被判为存量库；日志：%q", re.logs)
	}
	// SQLite 上整个迁移在一个写事务里：出错的迁移不留任何痕迹。
	if got := tableNames(t, handle); !slices.Equal(got, []string{"sample_logs"}) {
		t.Errorf("出错的迁移留下了东西：表 = %v", got)
	}
}

// TestRunStandaloneLogDatabase 是独立的日志库：只执行日志库轨道，它的版本 1 照常执行；存量的独立日志库
// 只写版本表，主库句柄不被动用。
func TestRunStandaloneLogDatabase(t *testing.T) {
	mainDB := openSQLiteHandle(t)
	logDB := openSQLiteHandle(t)
	var re recorder
	opts := re.options(logDB)
	opts.Tracks = []Track{TrackLog}
	if err := Run(context.Background(), samplePlan(t), logDB, opts); err != nil {
		t.Fatalf("执行日志库迁移失败: %v", err)
	}
	if got, want := appliedRows(t, logDB), []string{"log:1:sample_init:1"}; !slices.Equal(got, want) {
		t.Errorf("版本行 = %v, want %v", got, want)
	}
	if got, want := squashed(re.sent), wantSent[2:3]; !slices.Equal(got, want) {
		t.Errorf("下发的语句 = %q, want %q", got, want)
	}
	if got, want := tableNames(t, logDB), []string{"sample_logs", "schema_migrations"}; !slices.Equal(got, want) {
		t.Errorf("日志库的表 = %v, want %v", got, want)
	}
	if got := tableNames(t, mainDB); len(got) != 0 {
		t.Errorf("主库被动用了：表 = %v", got)
	}

	legacyDB := openSQLiteHandle(t)
	if err := legacyDB.Exec("CREATE TABLE ? (? INTEGER PRIMARY KEY, ? TEXT, ? TEXT)", clause.Table{Name: "sample_logs"}, clause.Column{Name: "id"}, clause.Column{Name: "message"}, clause.Column{Name: "extra"}).Error; err != nil {
		t.Fatalf("建出存量的日志表失败: %v", err)
	}
	var legacy recorder
	legacyOpts := legacy.options(legacyDB)
	legacyOpts.Tracks = []Track{TrackLog}
	if err := Run(context.Background(), samplePlan(t), legacyDB, legacyOpts); err != nil {
		t.Fatalf("执行存量的日志库迁移失败: %v", err)
	}
	if got, want := appliedRows(t, legacyDB), []string{"log:0:baseline:1", "log:1:sample_init:1"}; !slices.Equal(got, want) {
		t.Errorf("版本行 = %v, want %v", got, want)
	}
	// 存量的独立日志库不发任何建表改表语句，原有的列保持不变。
	if len(legacy.sent) != 0 {
		t.Errorf("存量的日志库上下发了语句：%q", legacy.sent)
	}
	if got, want := stringsOf(t, legacyDB, "SELECT name FROM pragma_table_info('sample_logs') ORDER BY cid"), []string{"id", "message", "extra"}; !slices.Equal(got, want) {
		t.Errorf("sample_logs 的列 = %v, want %v", got, want)
	}
	if got := tableNames(t, mainDB); len(got) != 0 {
		t.Errorf("主库被动用了：表 = %v", got)
	}
}

// insertToken 给出一个往 sample_tokens 里插入一行 id 的迁移函数。
func insertToken(id int) func(Context) error {
	return func(c Context) error {
		return c.DB().Exec("INSERT INTO ? (?, ?) VALUES (?, 'k')", clause.Table{Name: "sample_tokens"}, clause.Column{Name: "id"}, clause.Column{Name: "key"}, id).Error
	}
}

// TestRunUsesLegacyMarkers 核对只对存量库执行的对账迁移与带旧标记的数据版本在全新库、存量库上的处理。
func TestRunUsesLegacyMarkers(t *testing.T) {
	versions := []GoVersion{
		{Track: TrackMain, Number: 3, Name: "reconcile", Kind: KindSchemaGo, RollbackSafe: RollbackSafeYes, LegacyOnly: true,
			Run: func(c Context) error {
				return c.DB().Exec("CREATE TABLE ? (? INTEGER PRIMARY KEY)", clause.Table{Name: "reconciled"}, clause.Column{Name: "id"}).Error
			}},
		{Track: TrackMain, Number: 4, Name: "backfill", Kind: KindDataBatch, RollbackSafe: RollbackSafeYes, LegacyMarker: "data_migration.backfill", Run: insertToken(1)},
		{Track: TrackMain, Number: 5, Name: "tidy", Kind: KindDataTx, RollbackSafe: RollbackSafeNo, Run: insertToken(2)},
	}
	fresh := []string{"log:1:sample_init:1", "main:1:sample_init:1", "main:2:sample_guarded:0", "main:3:reconcile:1", "main:4:backfill:1", "main:5:tidy:0"}
	cases := []struct {
		name          string
		legacy        bool
		markers       []string
		wantRows      []string
		wantIDs       []string
		wantReconcile bool
		// wantMarkerLog 是期望出现的、关于表外旧标记的日志行，没有时为空。
		wantMarkerLog string
	}{
		{"全新的库", false, nil, fresh, []string{"1", "2"}, false, ""},
		{"存量库、旧标记已经存在", true, []string{"data_migration.other", "data_migration.backfill"},
			[]string{"log:0:baseline:1", "log:1:sample_init:1", "main:0:baseline:1", "main:1:sample_init:1", "main:2:sample_guarded:0", "main:3:reconcile:1", "main:4:backfill:1", "main:5:tidy:0"},
			[]string{"2"}, true,
			"存量库里的旧标记 data_migration.other 没有对应的数据版本：它不参与映射，标记行留在 options 表里，不做处理"},
		{"存量库、没有旧标记", true, nil,
			[]string{"log:0:baseline:1", "log:1:sample_init:1", "main:0:baseline:1", "main:1:sample_init:1", "main:2:sample_guarded:0", "main:3:reconcile:1", "main:4:backfill:1", "main:5:tidy:0"},
			[]string{"1", "2"}, true, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			handle := openSQLiteHandle(t)
			if c.legacy {
				createLegacySampleTables(t, handle)
			}
			var re recorder
			opts := re.options(handle)
			opts.ReadLegacyMarkers = func(context.Context, *dbstore.Handle) ([]string, error) { return c.markers, nil }
			if err := Run(context.Background(), samplePlan(t, versions...), handle, opts); err != nil {
				t.Fatalf("执行迁移失败: %v", err)
			}
			if got := appliedRows(t, handle); !slices.Equal(got, c.wantRows) {
				t.Errorf("版本行 = %v, want %v", got, c.wantRows)
			}
			if got := stringsOf(t, handle, "SELECT id FROM sample_tokens ORDER BY id"); !slices.Equal(got, c.wantIDs) {
				t.Errorf("sample_tokens 的行 = %v, want %v", got, c.wantIDs)
			}
			if got := slices.Contains(tableNames(t, handle), "reconciled"); got != c.wantReconcile {
				t.Errorf("对账迁移执行过 = %v, want %v", got, c.wantReconcile)
			}
			// 表外的旧标记在日志里出现一次（日志库与主库同库时两条轨道共用同一份标记），有对应版本的旧标记不记。
			var markerLogs []string
			for _, line := range re.logs {
				if strings.Contains(line, "旧标记 ") {
					markerLogs = append(markerLogs, line)
				}
			}
			var want []string
			if c.wantMarkerLog != "" {
				want = []string{c.wantMarkerLog}
			}
			if !slices.Equal(markerLogs, want) {
				t.Errorf("关于旧标记的日志 = %q, want %q", markerLogs, want)
			}
		})
	}
}

// TestRunJudgesEachTrackByItsOwnTables 是两条轨道各按自己的应用表名清单判定全新库还是存量库：主库轨道的清单里是
// sample_tokens，日志库轨道的清单里只有 sample_logs，清单之外的表不参与判定。日志库与主库同库时主库轨道的版本 1
// 也建出日志表，所以主库轨道按两条轨道的清单的并集判定，日志库轨道沿用主库轨道的结论：并集里任何一张表存在，两条
// 轨道都是存量库（只有日志表的库见 TestRunLeavesIncompleteLegacyDatabaseToReconciliation）。独立的日志库只按日志库
// 轨道的清单判定，主库里的表不参与判定。
func TestRunJudgesEachTrackByItsOwnTables(t *testing.T) {
	// judged 断言日志里轨道 track 的判定结果。
	judged := func(t *testing.T, logs []string, track Track, legacy bool) {
		t.Helper()
		want := fmt.Sprintf("迁移：%s 轨道还没有版本行，判定为全新库：从版本 1 起执行", track)
		if legacy {
			want = fmt.Sprintf("迁移：%s 轨道还没有版本行，判定为存量库：不执行建表改表的初始脚本，只写版本表", track)
		}
		if !slices.Contains(logs, want) {
			t.Errorf("%s 轨道的判定日志里没有 %q；日志：%q", track, want, logs)
		}
	}
	t.Run("日志库与主库同库", func(t *testing.T) {
		cases := []struct {
			name   string
			create []string
			legacy bool
		}{
			{"什么表都没有", nil, false},
			{"只有清单之外的表", []string{"CREATE TABLE zz_other (id INTEGER PRIMARY KEY)"}, false},
			{"只有主库轨道清单里的 sample_tokens", []string{"CREATE TABLE sample_tokens (id INTEGER PRIMARY KEY, key TEXT)"}, true},
		}
		for _, c := range cases {
			t.Run(c.name, func(t *testing.T) {
				handle := openSQLiteHandle(t)
				for _, statement := range c.create {
					if err := handle.Exec(statement).Error; err != nil {
						t.Fatalf("建表失败: %v", err)
					}
				}
				var re recorder
				if err := Run(context.Background(), samplePlan(t), handle, re.options(handle)); err != nil {
					t.Fatalf("执行迁移失败: %v", err)
				}
				judged(t, re.logs, TrackMain, c.legacy)
				judged(t, re.logs, TrackLog, c.legacy)
				want := []string{"log:1:sample_init:1", "main:1:sample_init:1", "main:2:sample_guarded:0"}
				if c.legacy {
					want = wantLegacyRows
				}
				if got := appliedRows(t, handle); !slices.Equal(got, want) {
					t.Errorf("版本行 = %v, want %v", got, want)
				}
			})
		}
	})
	// 同库时主库轨道的版本 1 也建出日志表，库里只有日志表时主库轨道同样判为存量库，日志库轨道沿用它的结论。这里用
	// 只有版本 1 的计划：存量库不执行建表的初始脚本，带着版本 2 的计划会因为应用表还没有建出而失败。
	t.Run("同库时只有日志库轨道清单里的 sample_logs", func(t *testing.T) {
		handle := openSQLiteHandle(t)
		if err := handle.Exec("CREATE TABLE ? (? INTEGER PRIMARY KEY, ? TEXT, ? TEXT)", clause.Table{Name: "sample_logs"}, clause.Column{Name: "id"}, clause.Column{Name: "message"}, clause.Column{Name: "extra"}).Error; err != nil {
			t.Fatalf("建表失败: %v", err)
		}
		scripts := scriptsWith(t, "sqlite/main/0002_sample_guarded.sql", "").(fstest.MapFS)
		for name := range scripts {
			if path.Base(name) == "0002_sample_guarded.sql" {
				delete(scripts, name)
			}
		}
		var re recorder
		if err := Run(context.Background(), planFrom(t, scripts), handle, re.options(handle)); err != nil {
			t.Fatalf("执行迁移失败: %v", err)
		}
		judged(t, re.logs, TrackMain, true)
		judged(t, re.logs, TrackLog, true)
		if len(re.sent) != 0 {
			t.Errorf("存量库不执行建表改表的初始脚本，执行器却下发了语句 %q", re.sent)
		}
		want := []string{"log:0:baseline:1", "log:1:sample_init:1", "main:0:baseline:1", "main:1:sample_init:1"}
		if got := appliedRows(t, handle); !slices.Equal(got, want) {
			t.Errorf("版本行 = %v, want %v", got, want)
		}
	})
	t.Run("独立的日志库", func(t *testing.T) {
		cases := []struct {
			name   string
			create []string
			legacy bool
		}{
			{"什么表都没有", nil, false},
			{"只有清单之外的表", []string{"CREATE TABLE zz_other (id INTEGER PRIMARY KEY)"}, false},
			{"只有清单里的 sample_logs", []string{"CREATE TABLE sample_logs (id INTEGER PRIMARY KEY, message TEXT, extra TEXT)"}, true},
		}
		for _, c := range cases {
			t.Run(c.name, func(t *testing.T) {
				// 主库里有主库轨道清单里的表：它不参与独立日志库的判定。
				mainDB := openSQLiteHandle(t)
				if err := mainDB.Exec("CREATE TABLE ? (? INTEGER PRIMARY KEY, ? TEXT)", clause.Table{Name: "sample_tokens"}, clause.Column{Name: "id"}, clause.Column{Name: "key"}).Error; err != nil {
					t.Fatalf("在主库里建表失败: %v", err)
				}
				logDB := openSQLiteHandle(t)
				for _, statement := range c.create {
					if err := logDB.Exec(statement).Error; err != nil {
						t.Fatalf("建表失败: %v", err)
					}
				}
				var re recorder
				opts := re.options(logDB)
				opts.Tracks = []Track{TrackLog}
				if err := Run(context.Background(), samplePlan(t), logDB, opts); err != nil {
					t.Fatalf("执行日志库迁移失败: %v", err)
				}
				judged(t, re.logs, TrackLog, c.legacy)
				want := []string{"log:1:sample_init:1"}
				if c.legacy {
					want = []string{"log:0:baseline:1", "log:1:sample_init:1"}
				}
				if got := appliedRows(t, logDB); !slices.Equal(got, want) {
					t.Errorf("版本行 = %v, want %v", got, want)
				}
				if got := tableNames(t, mainDB); !slices.Equal(got, []string{"sample_tokens"}) {
					t.Errorf("主库里被动用了：表 = %v", got)
				}
			})
		}
	})
}

// TestRunReadsLegacyMarkersOnlyForLegacyDatabases 是旧标记按需读取：只有给存量库写基线行时才读取主库 options 表里的
// data_migration.* 旧标记。全新的库不读取；存量的同库里两条轨道各打一次基线，标记只读取一次；已经打过基线的库再
// 启动不读取；迁移独立的存量日志库时经 Options 的 MainDB 读取。读取失败时报错，不写入任何版本行。
func TestRunReadsLegacyMarkersOnlyForLegacyDatabases(t *testing.T) {
	t.Run("全新的库不读取旧标记", func(t *testing.T) {
		handle := openSQLiteHandle(t)
		var re recorder
		opts := re.options(handle)
		opts.ReadLegacyMarkers = func(context.Context, *dbstore.Handle) ([]string, error) {
			t.Errorf("全新的库不需要旧标记，却读取了它")
			return nil, nil
		}
		if err := Run(context.Background(), samplePlan(t), handle, opts); err != nil {
			t.Fatalf("执行迁移失败: %v", err)
		}
		if got := appliedRows(t, handle); !slices.Equal(got, wantFreshRows) {
			t.Errorf("版本行 = %v, want %v", got, wantFreshRows)
		}
	})
	t.Run("存量的同库只读取一次", func(t *testing.T) {
		handle := openSQLiteHandle(t)
		createLegacySampleTables(t, handle)
		reads := 0
		opts := plainOptions(handle)
		opts.ReadLegacyMarkers = func(_ context.Context, db *dbstore.Handle) ([]string, error) {
			reads++
			// 读取用的句柄绑定在执行迁移语句的连接上，这时还没有写入版本行：经这个句柄读系统表，得到零行。
			var rows int64
			if err := db.Table("schema_migrations").Count(&rows).Error; err != nil {
				t.Errorf("读取旧标记时经迁移专用的句柄读系统表失败: %v", err)
			} else if rows != 0 {
				t.Errorf("读取旧标记时系统表里已经有 %d 行版本行, want 读取排在写入基线行之前", rows)
			}
			return nil, nil
		}
		if err := Run(context.Background(), samplePlan(t), handle, opts); err != nil {
			t.Fatalf("执行迁移失败: %v", err)
		}
		if reads != 1 {
			t.Errorf("存量的同库上读取旧标记 %d 次, want 1 次", reads)
		}
		if err := Run(context.Background(), samplePlan(t), handle, opts); err != nil {
			t.Fatalf("再次执行迁移失败: %v", err)
		}
		if reads != 1 {
			t.Errorf("已经打过基线的库再启动时又读取了旧标记：%d 次", reads)
		}
	})
	t.Run("迁移独立的存量日志库时经主库句柄读取", func(t *testing.T) {
		mainDB := openSQLiteHandle(t)
		if err := mainDB.Exec("CREATE TABLE ? (? TEXT)", clause.Table{Name: "marker_source"}, clause.Column{Name: "key"}).Error; err != nil {
			t.Fatalf("在主库里建出标记所在的表失败: %v", err)
		}
		logDB := openSQLiteHandle(t)
		if err := logDB.Exec("CREATE TABLE ? (? INTEGER PRIMARY KEY, ? TEXT)", clause.Table{Name: "sample_logs"}, clause.Column{Name: "id"}, clause.Column{Name: "message"}).Error; err != nil {
			t.Fatalf("建出存量的日志表失败: %v", err)
		}
		reads := 0
		opts := plainOptions(logDB)
		opts.Tracks, opts.MainDB = []Track{TrackLog}, mainDB
		opts.ReadLegacyMarkers = func(_ context.Context, db *dbstore.Handle) ([]string, error) {
			reads++
			// 标记在主库里：给出的句柄读得到只有主库里才有的表 marker_source。
			return stringsOf(t, db, "SELECT key FROM marker_source"), nil
		}
		if err := Run(context.Background(), samplePlan(t), logDB, opts); err != nil {
			t.Fatalf("执行日志库迁移失败: %v", err)
		}
		if reads != 1 {
			t.Errorf("存量的独立日志库上读取旧标记 %d 次, want 1 次", reads)
		}
		if got := tableNames(t, logDB); !slices.Equal(got, []string{"sample_logs", "schema_migrations"}) {
			t.Errorf("日志库的表 = %v, want 只有日志表与系统表", got)
		}
		if got := tableNames(t, mainDB); !slices.Equal(got, []string{"marker_source"}) {
			t.Errorf("主库里被动用了：表 = %v", got)
		}
	})
	t.Run("读取失败时不写入版本行", func(t *testing.T) {
		handle := openSQLiteHandle(t)
		createLegacySampleTables(t, handle)
		boom := errors.New("模拟的读取失败")
		opts := plainOptions(handle)
		opts.ReadLegacyMarkers = func(context.Context, *dbstore.Handle) ([]string, error) { return nil, boom }
		err := Run(context.Background(), samplePlan(t), handle, opts)
		if !errors.Is(err, boom) || !strings.Contains(err.Error(), "读取存量库里 data_migration.* 旧标记") {
			t.Fatalf("报错 = %v, want 写明读取旧标记并包装数据库的错误", err)
		}
		// SQLite 上整个迁移在一个写事务里：读取失败时连同系统表一起回滚。
		if got := tableNames(t, handle); !slices.Equal(got, []string{"sample_logs", "sample_tokens"}) {
			t.Errorf("读取旧标记失败之后库里留下了东西：表 = %v", got)
		}
	})
}

// TestBatchUnits 是分批提交的数据版本里 Batch 的语义：fn 在 Batch 返回时已经结束，出错的那个单元里的
// 语句被撤销，前面的单元对后面的单元可见。SQLite 上整个迁移在一个写事务里，迁移出错时全部撤销。
func TestBatchUnits(t *testing.T) {
	var seen []string
	batches := func(c Context) error {
		units := []func(Context) error{
			func(c Context) error { return insertToken(1)(c) },
			func(c Context) error {
				if err := insertToken(2)(c); err != nil {
					return err
				}
				return errors.New("这一批作废")
			},
			func(c Context) error {
				var ids string
				if err := c.DB().Raw("SELECT group_concat(?) FROM ?", clause.Column{Name: "id"}, clause.Table{Name: "sample_tokens"}).Scan(&ids).Error; err != nil {
					return err
				}
				seen = append(seen, "第三批看到的行: "+ids)
				return insertToken(3)(c)
			},
		}
		for i, unit := range units {
			err := c.Batch(unit)
			if (err != nil) != (i == 1) {
				return fmt.Errorf("第 %d 批的 Batch 返回 %v", i+1, err)
			}
		}
		return nil
	}
	handle := openSQLiteHandle(t)
	var re recorder
	plan := samplePlan(t, GoVersion{Track: TrackMain, Number: 3, Name: "backfill", Kind: KindDataBatch, RollbackSafe: RollbackSafeYes, Run: batches})
	if err := Run(context.Background(), plan, handle, re.options(handle)); err != nil {
		t.Fatalf("执行迁移失败: %v", err)
	}
	if want := []string{"第三批看到的行: 1"}; !slices.Equal(seen, want) {
		t.Errorf("Batch 里的可见性 = %q, want %q", seen, want)
	}
	if got, want := stringsOf(t, handle, "SELECT id FROM sample_tokens ORDER BY id"), []string{"1", "3"}; !slices.Equal(got, want) {
		t.Errorf("sample_tokens 的行 = %v, want %v", got, want)
	}

	// 分批提交的版本出错：版本行不写，SQLite 上连同它之前的版本一起撤销。
	failing := samplePlan(t, GoVersion{Track: TrackMain, Number: 3, Name: "backfill", Kind: KindDataBatch, RollbackSafe: RollbackSafeYes,
		Run: func(c Context) error {
			if err := c.Batch(insertToken(1)); err != nil {
				return err
			}
			return errors.New("回填中断")
		}})
	other := openSQLiteHandle(t)
	err := Run(context.Background(), failing, other, re.options(other))
	if err == nil || !strings.Contains(err.Error(), "执行main 轨道的版本 3（backfill）失败") || !strings.Contains(err.Error(), "回填中断") {
		t.Fatalf("报错 = %v", err)
	}
	if got := tableNames(t, other); len(got) != 0 {
		t.Errorf("出错的迁移留下了东西：表 = %v", got)
	}
}

// TestRunRollsBackSingleTransactionDataVersion 是单事务的数据版本出错时撤销它发出的全部语句；在支持事务
// 回滚的数据库上，连同版本行在内全部撤销。
func TestRunRollsBackSingleTransactionDataVersion(t *testing.T) {
	handle := openSQLiteHandle(t)
	var re recorder
	plan := samplePlan(t, GoVersion{Track: TrackMain, Number: 3, Name: "backfill", Kind: KindDataTx, RollbackSafe: RollbackSafeYes, Run: insertToken(1)},
		GoVersion{Track: TrackMain, Number: 4, Name: "tidy", Kind: KindDataTx, RollbackSafe: RollbackSafeYes,
			Run: func(c Context) error {
				if err := insertToken(2)(c); err != nil {
					return err
				}
				return errors.New("迁移函数出错")
			}})
	err := Run(context.Background(), plan, handle, re.options(handle))
	if err == nil || !strings.Contains(err.Error(), "执行main 轨道的版本 4（tidy）失败") || !strings.Contains(err.Error(), "迁移函数出错") {
		t.Fatalf("报错 = %v", err)
	}
	if got := tableNames(t, handle); len(got) != 0 {
		t.Errorf("出错的迁移留下了东西：表 = %v", got)
	}
}

// TestGoMigrationContext 核对执行器传给 Go 迁移的上下文：Kind、MainDB 与 DB 的关系，以及经 DB 执行的语句落在目标
// 库上、语句的错误原样返回。
func TestGoMigrationContext(t *testing.T) {
	handle := openSQLiteHandle(t)
	var (
		kind     dialect.Kind
		mainIsDB = true
		dbReady  bool
	)
	probe := GoVersion{Track: TrackMain, Number: 3, Name: "probe", Kind: KindDataTx, RollbackSafe: RollbackSafeYes,
		Run: func(c Context) error {
			kind, dbReady = c.Kind(), c.DB() != nil
			mainIsDB = mainIsDB && c.MainDB() == c.DB()
			if err := insertToken(7)(c); err != nil {
				return err
			}
			return c.Batch(func(c Context) error {
				if c.DB() == nil {
					return errors.New("Batch 里的 DB 是 nil")
				}
				mainIsDB = mainIsDB && c.MainDB() == c.DB()
				return insertToken(8)(c)
			})
		}}
	var re recorder
	if err := Run(context.Background(), samplePlan(t, probe), handle, re.options(handle)); err != nil {
		t.Fatalf("执行迁移失败: %v", err)
	}
	if kind != dialect.SQLite || !mainIsDB || !dbReady {
		t.Errorf("上下文：Kind = %q, MainDB 与 DB 是同一个句柄 = %v, DB 为 nil = %v", kind, mainIsDB, !dbReady)
	}
	if got, want := stringsOf(t, handle, "SELECT id FROM sample_tokens ORDER BY id"), []string{"7", "8"}; !slices.Equal(got, want) {
		t.Errorf("经上下文写入的行 = %v, want %v", got, want)
	}
}

// TestGoMigrationMainDB 核对 Go 迁移经 Context 的 MainDB 读主库时拿到的句柄。日志库与主库同库时，全新的库上主库轨道的
// 版本 1 在这次迁移里才建出 sample_tokens，主库轨道的 Go 版本往里写入行，日志库轨道的 Go 版本经 MainDB 读到这张表与这些
// 行：MainDB 与 DB 是同一个句柄，取不到连接池，读主库落在执行迁移语句的那条连接上（连接上的等锁上限是执行器设置的值），
// 不另取连接。独立的日志库上 MainDB 是调用方给出的主库句柄，读的是主库里的表，DB 仍是日志库的句柄；没有给出主库句柄
// 时 MainDB 返回 nil。
func TestGoMigrationMainDB(t *testing.T) {
	// tokenIDs 经句柄 h 读出 sample_tokens 里全部行的 id，按从小到大。
	tokenIDs := func(t *testing.T, h *dbstore.Handle) []string {
		t.Helper()
		var ids []string
		if err := h.Raw("SELECT ? FROM ? ORDER BY ?", clause.Column{Name: "id"}, clause.Table{Name: "sample_tokens"}, clause.Column{Name: "id"}).Scan(&ids).Error; err != nil {
			t.Fatalf("读取 sample_tokens 失败: %v", err)
		}
		return ids
	}

	t.Run("日志库与主库同库", func(t *testing.T) {
		handle := openSQLiteHandle(t)
		var ids []string
		// readMain 经 c 的 MainDB 读出 sample_tokens 的全部行：MainDB 与 DB 是同一个句柄，取不到连接池，语句落在执行
		// 迁移语句的连接上。
		readMain := func(c Context) {
			mainDB := c.MainDB()
			if mainDB == nil || mainDB != c.DB() {
				t.Errorf("MainDB 与 DB 不是同一个句柄（MainDB 为 nil = %v）", mainDB == nil)
			}
			if mainDB != nil {
				checkMigrationHandle(t, mainDB, "PRAGMA busy_timeout", "7123")
				ids = tokenIDs(t, mainDB)
			}
		}
		seed := GoVersion{Track: TrackMain, Number: 3, Name: "seed", Kind: KindDataBatch, RollbackSafe: RollbackSafeYes,
			Run: func(c Context) error { return insertToken(1)(c) }}
		read := GoVersion{Track: TrackLog, Number: 2, Name: "read_main", Kind: KindSchemaGo, RollbackSafe: RollbackSafeYes,
			Run: func(c Context) error {
				readMain(c)
				return nil
			}}
		var re recorder
		opts := re.options(handle)
		opts.LockWait = 7123 * time.Millisecond
		if err := Run(context.Background(), samplePlan(t, seed, read), handle, opts); err != nil {
			t.Fatalf("执行迁移失败: %v", err)
		}
		if got, want := ids, []string{"1"}; !slices.Equal(got, want) {
			t.Errorf("日志库轨道的迁移经 MainDB 读到的 sample_tokens 的行 = %v, want %v", got, want)
		}
		wantRows := []string{"log:1:sample_init:1", "log:2:read_main:1", "main:1:sample_init:1", "main:2:sample_guarded:0", "main:3:seed:1"}
		if got := appliedRows(t, handle); !slices.Equal(got, wantRows) {
			t.Errorf("版本行 = %v, want %v", got, wantRows)
		}
	})

	t.Run("独立的日志库", func(t *testing.T) {
		mainDB := openSQLiteHandle(t)
		createLegacySampleTables(t, mainDB)
		if err := mainDB.Exec("INSERT INTO ? (?, ?) VALUES (1, 'k'), (2, 'k')", clause.Table{Name: "sample_tokens"}, clause.Column{Name: "id"}, clause.Column{Name: "key"}).Error; err != nil {
			t.Fatalf("往主库写入示例行失败: %v", err)
		}
		logDB := openSQLiteHandle(t)
		var (
			gotMain *dbstore.Handle
			ids     []string
		)
		read := GoVersion{Track: TrackLog, Number: 2, Name: "read_main", Kind: KindSchemaGo, RollbackSafe: RollbackSafeYes,
			Run: func(c Context) error {
				gotMain = c.MainDB()
				if gotMain == nil {
					return errors.New("MainDB 返回了 nil")
				}
				ids = tokenIDs(t, gotMain)
				// DB 是日志库的句柄：日志库里没有主库的表。
				var rows []int
				err := c.DB().Raw("SELECT ? FROM ?", clause.Column{Name: "id"}, clause.Table{Name: "sample_tokens"}).Scan(&rows).Error
				switch {
				case err == nil:
					return errors.New("日志库的句柄读到了主库的表 sample_tokens")
				case !strings.Contains(err.Error(), "no such table: sample_tokens"):
					return fmt.Errorf("在日志库的句柄上读取 sample_tokens 的报错 = %v, want 表不存在", err)
				}
				return nil
			}}
		opts := Options{Tracks: []Track{TrackLog}, LegacyAppTables: sampleLegacyAppTables(), MainDB: mainDB}
		if err := Run(context.Background(), samplePlan(t, read), logDB, opts); err != nil {
			t.Fatalf("执行日志库迁移失败: %v", err)
		}
		if gotMain != mainDB {
			t.Errorf("MainDB 是调用方给出的主库句柄 = %v", gotMain == mainDB)
		}
		if got, want := ids, []string{"1", "2"}; !slices.Equal(got, want) {
			t.Errorf("经 MainDB 读到的主库 sample_tokens 的行 = %v, want %v", got, want)
		}
		if got, want := tableNames(t, logDB), []string{"sample_logs", "schema_migrations"}; !slices.Equal(got, want) {
			t.Errorf("日志库的表 = %v, want %v", got, want)
		}
	})

	t.Run("独立的日志库没有给出主库句柄", func(t *testing.T) {
		logDB := openSQLiteHandle(t)
		var got *dbstore.Handle
		read := GoVersion{Track: TrackLog, Number: 2, Name: "read_main", Kind: KindSchemaGo, RollbackSafe: RollbackSafeYes,
			Run: func(c Context) error {
				got = c.MainDB()
				return nil
			}}
		opts := Options{Tracks: []Track{TrackLog}, LegacyAppTables: sampleLegacyAppTables()}
		if err := Run(context.Background(), samplePlan(t, read), logDB, opts); err != nil {
			t.Fatalf("执行日志库迁移失败: %v", err)
		}
		if got != nil {
			t.Errorf("没有给出主库句柄时 MainDB = %v, want nil", got)
		}
	})
}

// TestRunRejectsOptions 是执行参数的反例。
func TestRunRejectsOptions(t *testing.T) {
	handle := openSQLiteHandle(t)
	plan := samplePlan(t)
	if err := Run(context.Background(), plan, nil, Options{Tracks: bothTracks(), LegacyAppTables: sampleLegacyAppTables()}); !errors.Is(err, ErrNoHandle) {
		t.Errorf("没有数据库句柄：报错 = %v, want ErrNoHandle", err)
	}
	if err := Run(context.Background(), nil, handle, Options{Tracks: bothTracks(), LegacyAppTables: sampleLegacyAppTables()}); err == nil {
		t.Errorf("没有迁移计划时没有报错")
	}
	valid := Options{Tracks: bothTracks(), LegacyAppTables: sampleLegacyAppTables()}
	cases := []struct {
		name   string
		change func(*Options)
		want   string
	}{
		{"没有轨道", func(o *Options) { o.Tracks = nil }, "至少给出一条要执行的轨道"},
		{"轨道无效", func(o *Options) { o.Tracks = []Track{"other"} }, "不是 main 或 log"},
		{"轨道重复", func(o *Options) { o.Tracks = []Track{TrackMain, TrackMain} }, "给出了两次"},
		{"日志库轨道排在主库轨道前面", func(o *Options) { o.Tracks = []Track{TrackLog, TrackMain} }, "TrackMain 必须排在 TrackLog 前面"},
		{"没有应用表清单", func(o *Options) { o.LegacyAppTables = nil }, "应用表名清单不能为空：没有给出 main 轨道的清单"},
		{"日志库轨道没有应用表清单", func(o *Options) { delete(o.LegacyAppTables, TrackLog) }, "应用表名清单不能为空：没有给出 log 轨道的清单"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			opts := valid
			opts.Tracks = slices.Clone(valid.Tracks)
			opts.LegacyAppTables = maps.Clone(valid.LegacyAppTables)
			c.change(&opts)
			if err := Run(context.Background(), plan, handle, opts); err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("报错 = %v, want 含 %q", err, c.want)
			}
			if got := tableNames(t, handle); len(got) != 0 {
				t.Fatalf("参数无效时仍然动了库：表 = %v", got)
			}
		})
	}
}

// plainOptions 给出对 handle 执行两条轨道、不记录日志与语句的参数。
func plainOptions(handle *dbstore.Handle) Options {
	return Options{Tracks: bothTracks(), LegacyAppTables: sampleLegacyAppTables(), MainDB: handle}
}

// planFrom 用 scripts 构造一个没有 Go 迁移的计划。
func planFrom(t *testing.T, scripts fs.FS) *Plan {
	t.Helper()
	plan, err := NewPlan(scripts, nil)
	if err != nil {
		t.Fatalf("构造计划失败: %v", err)
	}
	return plan
}

// TestRunRejectsTamperedScript 是库里的版本行与程序里的版本对不上时拒绝执行：脚本内容变了、名称不同、
// 库里多出不向后兼容的版本。被拒绝的迁移不下发任何语句；多出的版本声明为 rollback_safe 时继续执行。
func TestRunRejectsTamperedScript(t *testing.T) {
	const guarded = "sqlite/main/0002_sample_guarded.sql"
	cases := []struct {
		name string
		sql  string
		vars []any
		want error
	}{
		{name: "脚本内容变了", want: ErrChecksumMismatch},
		{
			name: "版本行的名称与脚本不同",
			sql:  "UPDATE ? SET ? = 'renamed' WHERE ? = 'main' AND ? = 2",
			vars: []any{clause.Table{Name: "schema_migrations"}, clause.Column{Name: "name"}, clause.Column{Name: "track"}, clause.Column{Name: "version"}},
			want: ErrNameMismatch,
		},
		{
			name: "库里多出不向后兼容的版本",
			sql:  "INSERT INTO ? (?, ?, ?, ?, ?, ?, ?) VALUES ('main', 7, 'later', '-', 0, strftime('%s', 'now'), 0)",
			vars: []any{
				clause.Table{Name: "schema_migrations"}, clause.Column{Name: "track"}, clause.Column{Name: "version"}, clause.Column{Name: "name"}, clause.Column{Name: "checksum"},
				clause.Column{Name: "rollback_safe"}, clause.Column{Name: "applied_at"}, clause.Column{Name: "execution_ms"},
			},
			want: ErrUnknownVersion,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			handle := openSQLiteHandle(t)
			if err := Run(context.Background(), samplePlan(t), handle, plainOptions(handle)); err != nil {
				t.Fatalf("准备一个已经迁移过的库失败: %v", err)
			}
			if c.sql != "" {
				if err := handle.Exec(c.sql, c.vars...).Error; err != nil {
					t.Fatalf("改写版本行失败: %v", err)
				}
			}
			plan := samplePlan(t)
			if c.name == "脚本内容变了" {
				// 同一个脚本多出一行注释：内容变了，校验和就对不上。
				plan = planFrom(t, scriptsWith(t, guarded, readSample(t, guarded)+"-- 多出的一行注释\n"))
			}
			before := appliedRows(t, handle)
			var re recorder
			if err := Run(context.Background(), plan, handle, re.options(handle)); !errors.Is(err, c.want) {
				t.Fatalf("报错 = %v, want 包装 %v", err, c.want)
			}
			if len(re.sent) != 0 {
				t.Errorf("被拒绝的迁移下发了语句：%q", re.sent)
			}
			if got := appliedRows(t, handle); !slices.Equal(got, before) {
				t.Errorf("被拒绝的迁移改动了版本行：%v → %v", before, got)
			}
		})
	}
	t.Run("库里多出向后兼容的版本", func(t *testing.T) {
		handle := openSQLiteHandle(t)
		if err := Run(context.Background(), samplePlan(t), handle, plainOptions(handle)); err != nil {
			t.Fatalf("准备一个已经迁移过的库失败: %v", err)
		}
		if err := handle.Exec("INSERT INTO ? (?, ?, ?, ?, ?, ?, ?) VALUES ('main', 7, 'later', '-', 1, strftime('%s', 'now'), 0)", clause.Table{Name: "schema_migrations"}, clause.Column{Name: "track"}, clause.Column{Name: "version"}, clause.Column{Name: "name"}, clause.Column{Name: "checksum"}, clause.Column{Name: "rollback_safe"}, clause.Column{Name: "applied_at"}, clause.Column{Name: "execution_ms"}).Error; err != nil {
			t.Fatalf("写入多出的版本行失败: %v", err)
		}
		if err := Run(context.Background(), samplePlan(t), handle, plainOptions(handle)); err != nil {
			t.Fatalf("多出的版本声明为 rollback_safe 时应当继续：%v", err)
		}
	})
}

// TestValidateFillsDefaults 核对零值的时限取默认值。
func TestValidateFillsDefaults(t *testing.T) {
	opts := Options{Tracks: []Track{TrackLog}, LegacyAppTables: sampleLegacyAppTables()}
	if err := opts.validate(); err != nil {
		t.Fatalf("参数无效：%v", err)
	}
	if opts.LockWait != DefaultLockWait || opts.StatementWait != DefaultStatementWait {
		t.Errorf("等锁上限 = %v、%v, want %v、%v", opts.LockWait, opts.StatementWait, DefaultLockWait, DefaultStatementWait)
	}
	if opts.keepAlive != lockKeepAliveInterval || opts.idleTimeout != lockIdleFactor*lockKeepAliveInterval {
		t.Errorf("保活间隔 = %v、空闲超时 = %v, want %v、%v", opts.keepAlive, opts.idleTimeout, lockKeepAliveInterval, lockIdleFactor*lockKeepAliveInterval)
	}
	opts.LockWait, opts.StatementWait = time.Second, 2*time.Second
	if err := opts.validate(); err != nil {
		t.Fatalf("参数无效：%v", err)
	}
	if opts.LockWait != time.Second || opts.StatementWait != 2*time.Second {
		t.Errorf("给出的时限被改写：%v、%v", opts.LockWait, opts.StatementWait)
	}
}

// TestCheckPoolSize 是网络数据库上对目标库连接池的要求：迁移期间一条连接持有迁移锁、另一条连接执行迁移
// 语句，连接池最多只允许一条连接时报错；不设上限或者上限不小于 2 时通过。
func TestCheckPoolSize(t *testing.T) {
	pool := livePool(t, openSQLiteHandle(t))
	for _, c := range []struct {
		name    string
		max     int
		wantErr bool
	}{
		{"不设上限", 0, false},
		{"上限是 2", 2, false},
		{"上限是 1", 1, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			pool.SetMaxOpenConns(c.max)
			err := checkPoolSize(pool)
			if (err != nil) != c.wantErr {
				t.Fatalf("报错 = %v, want 出错 = %v", err, c.wantErr)
			}
			if err != nil && !strings.Contains(err.Error(), "两条连接") {
				t.Errorf("报错里没有原因：%v", err)
			}
		})
	}
}

// TestReleaseWorkConn 是收尾时复原执行迁移语句的连接上的设置：这条连接已经关闭时不需要复原，也不报错，它
// 不会回到连接池——驱动在复原语句上报告连接不可再用（openGauss 的驱动在上下文被取消时关闭连接，正在执行的
// 语句以取消报错，随后在这条连接上执行的语句才报告 driver.ErrBadConn），或者执行器已经丢弃了它；复原语句因为
// 别的原因出错时丢弃这条连接，并返回带原因的错误。
func TestReleaseWorkConn(t *testing.T) {
	const reset = "RESET lock_timeout"
	// run 给出一条落在脚本驱动上的连接，把它当作执行迁移语句的连接，它的复原语句是 reset。
	run := func(t *testing.T, d *lockScriptDriver) *migrationRun {
		t.Helper()
		conn, err := scriptedLockPool(t, d).Conn(context.Background())
		if err != nil {
			t.Fatalf("取出连接失败: %v", err)
		}
		return &migrationRun{work: conn, workResets: []string{reset}}
	}
	t.Run("驱动报告连接不可再用", func(t *testing.T) {
		d := &lockScriptDriver{}
		d.setFailure(reset, driver.ErrBadConn)
		if err := run(t, d).releaseWorkConn(); err != nil {
			t.Errorf("复原语句报告连接不可再用时报错 = %v, want nil", err)
		}
		if got := d.closes(); got != 1 {
			t.Errorf("驱动连接被关闭 %d 次, want 1：这条连接不回到连接池", got)
		}
	})
	t.Run("连接已经被丢弃", func(t *testing.T) {
		d := &lockScriptDriver{}
		r := run(t, d)
		r.discardWork()
		if err := r.releaseWorkConn(); err != nil {
			t.Errorf("连接已经被丢弃时报错 = %v, want nil", err)
		}
		if got := d.closes(); got != 1 {
			t.Errorf("驱动连接被关闭 %d 次, want 1：被丢弃的连接不回到连接池", got)
		}
	})
	t.Run("复原语句因为别的原因出错", func(t *testing.T) {
		d := &lockScriptDriver{}
		boom := errors.New("模拟的复原失败")
		d.setFailure(reset, boom)
		err := run(t, d).releaseWorkConn()
		if !errors.Is(err, boom) || !strings.Contains(err.Error(), reset) {
			t.Errorf("复原语句出错时的返回值 = %v, want 包装 %v 并写明语句", err, boom)
		}
		if got := d.closes(); got != 1 {
			t.Errorf("复原语句出错时驱动连接被关闭 %d 次, want 1：设置复原不了的连接不回到连接池", got)
		}
	})
}

// TestBatchRejectsNestedAndConcurrentCalls 是 Batch 不能嵌套调用，也不能并发调用：两种调用都返回包装
// ErrBatchReentered 的错误并且不执行函数；被拒绝的调用之后 Batch 照常可用。
func TestBatchRejectsNestedAndConcurrentCalls(t *testing.T) {
	abort := errors.New("被拒绝的 Batch 的函数被执行了")
	for _, kind := range []VersionKind{KindDataBatch, KindDataTx, KindSchemaGo} {
		t.Run(string(kind), func(t *testing.T) {
			inside := make(chan struct{})
			release := make(chan struct{})
			holderDone := make(chan error, 1)
			probeDone := make(chan error, 1)
			var nested, concurrent error
			migration := GoVersion{Track: TrackMain, Number: 3, Name: "batches", Kind: kind, RollbackSafe: RollbackSafeYes,
				Run: func(c Context) error {
					// 嵌套调用：Batch 的函数里再调用 Batch。
					if err := c.Batch(func(inner Context) error {
						nested = inner.Batch(func(Context) error { return abort })
						return nil
					}); err != nil {
						return fmt.Errorf("外层的 Batch 失败: %w", err)
					}
					// 并发调用：一个 Batch 还没有返回时，另一个 goroutine 调用 Batch。
					go func() {
						holderDone <- c.Batch(func(Context) error {
							close(inside)
							<-release
							return nil
						})
					}()
					select {
					case <-inside:
					case <-time.After(10 * time.Second):
						close(release)
						return errors.New("持有中的 Batch 没有开始执行它的函数")
					}
					go func() { probeDone <- c.Batch(func(Context) error { return abort }) }()
					select {
					case concurrent = <-probeDone:
					case <-time.After(10 * time.Second):
						close(release)
						return errors.New("并发调用的 Batch 没有返回")
					}
					close(release)
					if err := <-holderDone; err != nil {
						return fmt.Errorf("持有中的 Batch 失败: %w", err)
					}
					// 两次被拒绝的调用之后 Batch 照常可用。
					return c.Batch(insertToken(1))
				}}
			handle := openSQLiteHandle(t)
			var re recorder
			if err := Run(context.Background(), samplePlan(t, migration), handle, re.options(handle)); err != nil {
				t.Fatalf("执行迁移失败: %v", err)
			}
			for name, err := range map[string]error{"嵌套调用": nested, "并发调用": concurrent} {
				if !errors.Is(err, ErrBatchReentered) || errors.Is(err, abort) {
					t.Errorf("%s：Batch 的返回值 = %v, want 包装 ErrBatchReentered", name, err)
				}
			}
			if got, want := stringsOf(t, handle, "SELECT id FROM sample_tokens ORDER BY id"), []string{"1"}; !slices.Equal(got, want) {
				t.Errorf("sample_tokens 的行 = %v, want %v", got, want)
			}
		})
	}
}

// checkMigrationHandle 核对迁移函数拿到的句柄 db 不能另取连接：SQLDB 与 Connection 返回说明原因的错误，Connection 的
// 函数不被执行；经句柄派生的会话（开启预处理语句的会话）读到的等锁上限（查询是 setting）是执行器设在执行迁移
// 语句的那条连接上的值 want。
func checkMigrationHandle(t *testing.T, db *dbstore.Handle, setting, want string) {
	t.Helper()
	if pool, err := db.SQLDB(); !errors.Is(err, errNoConnectionPool) || pool != nil {
		t.Errorf("句柄上的 SQLDB = %v, %v, want 包装 errNoConnectionPool 的错误", pool, err)
	}
	called := false
	if err := db.Connection(func(*gorm.DB) error { called = true; return nil }); !errors.Is(err, errNoConnectionPool) || called {
		t.Errorf("句柄上的 Connection = %v（函数被执行 = %v）, want 包装 errNoConnectionPool 的错误、函数不执行", err, called)
	}
	var got string
	if err := db.Session(&gorm.Session{PrepareStmt: true}).Raw(setting).Scan(&got).Error; err != nil {
		t.Errorf("在开启预处理语句的会话里读取等锁上限失败: %v", err)
		return
	}
	if got != want {
		t.Errorf("开启预处理语句的会话读到的等锁上限 = %q, want %q：这个会话没有落在执行迁移语句的连接上", got, want)
	}
}

// TestGoMigrationHandleTakesNoConnection 是三种 Go 版本拿到的句柄（提交单元之外的、Batch 的函数里的与句柄上的
// Transaction 的回调里的）都不能另取连接；迁移器的操作在句柄上照常执行。
func TestGoMigrationHandleTakesNoConnection(t *testing.T) {
	const lockWait = 7123 * time.Millisecond
	for _, kind := range []VersionKind{KindSchemaGo, KindDataBatch, KindDataTx} {
		t.Run(string(kind), func(t *testing.T) {
			handle := openSQLiteHandle(t)
			// 连接池里连接上的 busy_timeout 是连接串配置的值，与执行器设在专用连接上的值不同。
			if got := stringsOf(t, handle, "PRAGMA busy_timeout"); slices.Contains(got, "7123") {
				t.Fatalf("连接池里连接的 busy_timeout = %q，与用例给执行器的取值相同，分不出语句落在哪条连接上", got)
			}
			dropsTable := kind == KindSchemaGo
			migration := GoVersion{Track: TrackMain, Number: 3, Name: "handle", Kind: kind, RollbackSafe: RollbackSafeYes,
				Run: func(c Context) error {
					checkMigrationHandle(t, c.DB(), "PRAGMA busy_timeout", "7123")
					if err := c.Batch(func(c Context) error {
						checkMigrationHandle(t, c.DB(), "PRAGMA busy_timeout", "7123")
						return nil
					}); err != nil {
						return err
					}
					// 句柄上的 Transaction 是外层写事务里的保存点，回调里拿到的句柄同样不能另取连接。
					if err := c.DB().Transaction(func(tx *dbstore.Handle) error {
						checkMigrationHandle(t, tx, "PRAGMA busy_timeout", "7123")
						return nil
					}); err != nil {
						return err
					}
					if dropsTable {
						return c.DB().Migrator().DropTable("sample_logs")
					}
					return nil
				}}
			var re recorder
			opts := re.options(handle)
			opts.LockWait = lockWait
			if err := Run(context.Background(), samplePlan(t, migration), handle, opts); err != nil {
				t.Fatalf("执行迁移失败: %v", err)
			}
			if got, want := slices.Contains(tableNames(t, handle), "sample_logs"), !dropsTable; got != want {
				t.Errorf("迁移之后 sample_logs 还在 = %v, want %v", got, want)
			}
		})
	}
}

// TestRunWritesVersionRowAfterGoVersion 是版本行在一个 Go 版本的函数返回之后才写入：函数执行期间（包括它的
// Batch 的函数执行期间）版本表里没有这个版本的行。三种 Go 版本各核对一次。
func TestRunWritesVersionRowAfterGoVersion(t *testing.T) {
	const number = 3
	for _, kind := range []VersionKind{KindSchemaGo, KindDataBatch, KindDataTx} {
		t.Run(string(kind), func(t *testing.T) {
			// absent 核对版本表里还没有这个版本的行。
			absent := func(c Context) error {
				var rows int
				if err := c.DB().Raw("SELECT count(*) FROM ? WHERE ? = ? AND ? = ?", clause.Table{Name: "schema_migrations"}, clause.Column{Name: "track"}, string(TrackMain), clause.Column{Name: "version"}, number).Scan(&rows).Error; err != nil {
					return fmt.Errorf("读取版本表失败: %w", err)
				}
				if rows != 0 {
					return fmt.Errorf("版本 %d 的函数还没有返回，版本表里已经有它的 %d 行", number, rows)
				}
				return nil
			}
			migration := GoVersion{Track: TrackMain, Number: number, Name: "probe", Kind: kind, RollbackSafe: RollbackSafeYes,
				Run: func(c Context) error {
					if err := absent(c); err != nil {
						return err
					}
					return c.Batch(absent)
				}}
			handle := openSQLiteHandle(t)
			var re recorder
			if err := Run(context.Background(), samplePlan(t, migration), handle, re.options(handle)); err != nil {
				t.Fatalf("执行迁移失败: %v", err)
			}
			if got, want := appliedRows(t, handle), append(slices.Clone(wantFreshRows), "main:3:probe:1"); !slices.Equal(got, want) {
				t.Errorf("版本行 = %v, want %v", got, want)
			}
		})
	}
}

// endedContext 给出一个已经结束的上下文：deadline 为 true 时是期限已到的上下文，否则是被取消的上下文。
func endedContext(deadline bool) (context.Context, context.CancelFunc) {
	if deadline {
		return context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	return ctx, cancel
}

// TestStatementFailureClassifiesErrors 是执行一个版本时的出错的归类，按先后的顺序：
//   - 保活语句出过错（迁移锁丢失）时按迁移锁丢失归类，即使执行器的上下文同时已经结束、语句的错误码是等锁到期；
//   - 执行器的上下文已经结束而迁移锁没有丢失时按调用方结束这次迁移归类，错误包装上下文的错误，即使语句的错误码是
//     等锁到期：openGauss 上被取消的语句与等锁到期的语句是同一个错误码（SQLSTATE 57014）；
//   - 上下文没有结束时，等锁到期的错误码按迁移语句被挡住归类；
//   - 其余出错带位置信息返回。
//
// 按调用方取消归类时写出数据库返回的错误，只有它不带上下文错误之外的内容时省略：它就是上下文的错误，或者两者的
// 文本相同。数据库返回的错误包装了上下文的错误时（Go 迁移给上下文错误加了说明，PostgreSQL 的驱动在期限已到时返回
// 「timeout: context deadline exceeded」）说明照常写出，上下文错误的文本在报错里只出现一次。
func TestStatementFailureClassifiesErrors(t *testing.T) {
	const statement = "ALTER TABLE sample_tokens ADD COLUMN cancelled_col INT"
	addColumn := Version{Track: TrackMain, Number: 3, Name: "add_column"}
	// cancelled 是 openGauss 上被取消的语句与等锁到期的语句共有的错误。
	cancelled := &ogpq.Error{Code: "57014", Message: "canceling statement due to user request"}
	syntax := errors.New("ERROR: syntax error at or near \"ADD\"")
	cases := []struct {
		name     string
		locked   bool
		ended    bool
		deadline bool
		// index 与 text 是出错语句在脚本里的序号与文本，0 与空串表示没有出错语句的文本。
		index int
		text  string
		err   error
		want  error
		// notes 是错误里必须出现的内容，absent 是错误不得归入的错误；once 为 true 时上下文错误的文本在报错里只出现一次。
		notes  []string
		absent []error
		once   bool
	}{
		{
			name: "迁移锁丢失", locked: true, ended: true, index: 1, text: statement, err: cancelled, want: ErrLockLost,
			notes:  []string{"执行main 轨道的版本 3（add_column）的第 1 条语句时保活语句出错", "连接已被关闭"},
			absent: []error{ErrStatementBlocked, context.Canceled},
		},
		{
			name: "调用方取消上下文，语句的错误码是等锁到期", ended: true, index: 1, text: statement, err: cancelled, want: context.Canceled,
			notes: []string{
				"执行main 轨道的版本 3（add_column）的第 1 条语句时这次迁移被调用方取消",
				"（语句：" + statement + "；数据库返回的错误：pq: canceling statement due to user request）: context canceled",
			},
			absent: []error{ErrStatementBlocked, ErrLockLost, context.DeadlineExceeded},
		},
		{
			name: "调用方给定的期限已到", ended: true, deadline: true, index: 1, text: statement, err: cancelled, want: context.DeadlineExceeded,
			notes:  []string{"执行main 轨道的版本 3（add_column）的第 1 条语句时调用方给定的期限已到，这次迁移被取消"},
			absent: []error{ErrStatementBlocked, ErrLockLost, context.Canceled},
		},
		{
			name: "数据库返回的错误就是上下文的错误", ended: true, err: context.Canceled, want: context.Canceled,
			notes: []string{"执行main 轨道的版本 3（add_column）时这次迁移被调用方取消: context canceled"},
		},
		{
			name: "Go 迁移给上下文错误加了说明", ended: true, err: fmt.Errorf("分批处理第 3 批时中止: %w", context.Canceled), want: context.Canceled,
			notes:  []string{"执行main 轨道的版本 3（add_column）时这次迁移被调用方取消（数据库返回的错误：分批处理第 3 批时中止: context canceled）"},
			absent: []error{ErrStatementBlocked, ErrLockLost, context.DeadlineExceeded}, once: true,
		},
		{
			// PostgreSQL 的驱动在期限已到时返回「timeout: context deadline exceeded」：它包装上下文的错误。
			name: "PostgreSQL 的驱动在期限已到时返回的错误", ended: true, deadline: true, index: 1, text: statement,
			err: fmt.Errorf("timeout: %w", context.DeadlineExceeded), want: context.DeadlineExceeded,
			notes: []string{
				"执行main 轨道的版本 3（add_column）的第 1 条语句时调用方给定的期限已到，这次迁移被取消",
				"（语句：" + statement + "；数据库返回的错误：timeout: context deadline exceeded）",
			},
			absent: []error{ErrStatementBlocked, ErrLockLost, context.Canceled}, once: true,
		},
		{
			name: "数据库返回的错误包装了上下文的错误而没有其它内容", ended: true, err: fmt.Errorf("%w", context.Canceled), want: context.Canceled,
			notes: []string{"执行main 轨道的版本 3（add_column）时这次迁移被调用方取消: context canceled"},
		},
		{
			name: "上下文没有结束，语句的错误码是等锁到期", index: 1, text: statement, err: cancelled, want: ErrStatementBlocked,
			notes:  []string{"main 轨道的版本 3（add_column）的第 1 条语句，语句超过 2s 没有完成（可能被其它会话的锁挡住）", "语句：" + statement},
			absent: []error{ErrLockLost, context.Canceled, context.DeadlineExceeded},
		},
		{
			// 等行锁的上限是实例参数 update_lockwait_timeout，错误里不写连接上的语句时限。
			name: "上下文没有结束，语句的错误码是等行锁到期", index: 1, text: statement,
			err: &ogpq.Error{Code: "YY003", Message: "lock wait timeout"}, want: ErrStatementBlocked,
			notes:  []string{"main 轨道的版本 3（add_column）的第 1 条语句，语句等行锁到达了实例参数 update_lockwait_timeout 的上限", "语句：" + statement},
			absent: []error{ErrLockLost, context.Canceled, context.DeadlineExceeded},
		},
		{
			name: "上下文没有结束的其它出错", index: 1, text: statement, err: syntax, want: syntax,
			notes:  []string{"执行main 轨道的版本 3（add_column）的第 1 条语句失败（语句：" + statement + "）: "},
			absent: []error{ErrStatementBlocked, ErrLockLost},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			if c.ended {
				ctx, cancel = endedContext(c.deadline)
			}
			defer cancel()
			r := &migrationRun{kind: dialect.OpenGauss, runCtx: ctx, opts: Options{StatementWait: 2 * time.Second}}
			if c.locked {
				r.lock = &migrationLock{lostErr: errors.New("在持有迁移锁的连接上执行 \"SELECT 1\" 失败: 连接已被关闭")}
			}
			got := r.statementFailure(addColumn.Track, addColumn, c.index, c.text, c.err, "")
			if !errors.Is(got, c.want) {
				t.Fatalf("报错 = %v, want 包装 %v", got, c.want)
			}
			for _, absent := range c.absent {
				if errors.Is(got, absent) {
					t.Errorf("报错 %v 被归入了 %v", got, absent)
				}
			}
			for _, note := range c.notes {
				if !strings.Contains(got.Error(), note) {
					t.Errorf("报错里没有 %q：%v", note, got)
				}
			}
			if strings.Contains(got.Error(), "\n") {
				t.Errorf("报错后面附带了收尾的报错：%v", got)
			}
			if c.once {
				if n := strings.Count(got.Error(), ctx.Err().Error()); n != 1 {
					t.Errorf("上下文错误的文本在报错里出现了 %d 次：%v", n, got)
				}
			}
		})
	}
}

// TestStepFailureClassifiesErrors 是取到迁移锁之后、执行版本之前的一个步骤的出错归类，按先后的顺序：
//   - 保活语句出过错（迁移锁丢失）时按迁移锁丢失归类，即使执行器的上下文同时已经结束；
//   - 执行器的上下文已经结束而迁移锁没有丢失时按调用方结束这次迁移归类，错误包装上下文的错误，写明步骤与数据库
//     返回的错误；
//   - 上下文没有结束时错误写明步骤并包装出错语句的错误。
func TestStepFailureClassifiesErrors(t *testing.T) {
	const step = "读取轨道 main 的版本行"
	statement := errors.New("ERROR: canceling statement due to lock timeout (SQLSTATE 55P03)")
	t.Run("迁移锁丢失", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		r := &migrationRun{kind: dialect.PostgreSQL, runCtx: ctx, lock: &migrationLock{lostErr: errors.New("在持有迁移锁的连接上执行 \"SELECT 1\" 失败: 连接已被关闭")}}
		err := r.stepFailure(step, statement)
		if !errors.Is(err, ErrLockLost) || !strings.Contains(err.Error(), "迁移锁在迁移期间丢失："+step+"时保活语句出错（在持有迁移锁的连接上执行 \"SELECT 1\" 失败: 连接已被关闭），迁移已经中止") {
			t.Fatalf("报错 = %v, want 包装 ErrLockLost 并写明步骤与保活语句的错误", err)
		}
		if errors.Is(err, context.Canceled) {
			t.Errorf("迁移锁丢失时取消上下文的是执行器自己，报错 %v 却被归入了调用方取消", err)
		}
	})
	for _, end := range callerEnds {
		t.Run(end.name, func(t *testing.T) {
			ctx, endCaller := end.start()
			defer endCaller()
			endCaller()
			r := &migrationRun{kind: dialect.PostgreSQL, runCtx: ctx}
			err := r.stepFailure(step, statement)
			assertCallerEnded(t, err, end, step, "数据库返回的错误："+statement.Error())
		})
	}
	t.Run("上下文没有结束", func(t *testing.T) {
		r := &migrationRun{kind: dialect.PostgreSQL, runCtx: context.Background()}
		err := r.stepFailure(step, statement)
		if !errors.Is(err, statement) || err.Error() != step+"失败: "+statement.Error() {
			t.Fatalf("报错 = %v, want 写明步骤并包装出错语句的错误", err)
		}
	})
}

// hiddenCauseError 是包装了上下文的错误、文本里却不带它的错误，模拟驱动自定义的错误类型。
type hiddenCauseError struct{ cause error }

func (e hiddenCauseError) Error() string { return "驱动自己的取消说明" }

func (e hiddenCauseError) Unwrap() error { return e.cause }

// TestCallerCancelledWrapsDatabaseError 是数据库返回的错误包装了上下文的错误时的三种形状：文本以上下文的错误结尾
// （驱动给取消加的说明）、上下文的错误写在句子中间（Go 迁移给上下文错误加的说明）、文本里没有上下文的错误（自定义
// 的错误类型）。返回的错误都包装数据库返回的错误（文本里没有上下文的错误时包装上下文的错误），上下文的错误在文本里
// 只出现一次。
func TestCallerCancelledWrapsDatabaseError(t *testing.T) {
	const prefix = "执行main 轨道的版本 3（backfill）时这次迁移被调用方取消（数据库返回的错误："
	for _, c := range []struct {
		name string
		err  error
		want string
	}{
		{"文本以上下文的错误结尾", fmt.Errorf("driver canceled the query: %w", context.Canceled), prefix + "driver canceled the query: context canceled）"},
		{"上下文的错误在句子中间", fmt.Errorf("分批处理第 3 批时中止（%w），这一批已经回滚", context.Canceled), prefix + "分批处理第 3 批时中止（context canceled），这一批已经回滚）"},
		{"文本里没有上下文的错误", hiddenCauseError{cause: context.Canceled}, prefix + "驱动自己的取消说明）: context canceled"},
	} {
		t.Run(c.name, func(t *testing.T) {
			err := callerCancelled("执行main 轨道的版本 3（backfill）", c.err, context.Canceled)

			if err.Error() != c.want {
				t.Errorf("报错 = %q, want %q", err, c.want)
			}
			if !errors.Is(err, context.Canceled) {
				t.Errorf("报错 %q 没有包装上下文的错误", err)
			}
			if wraps := errors.Is(err, c.err); wraps == (c.name == "文本里没有上下文的错误") {
				t.Errorf("报错 %q 包装数据库返回的错误 = %v", err, wraps)
			}
		})
	}
}

// versionsQueryPrefix 给出 kind 这个数据库上执行器读取版本行的语句里从 SELECT 到表名的那一段：语句里读出的列与表名
// 按 kind 加引号。用例在脚本驱动上按它安排回答与被挡住的语句。
func versionsQueryPrefix(kind dialect.Kind) string {
	names := make([]string, 0, 5)
	for _, name := range []string{"version", "name", "checksum", "rollback_safe", stateColumn} {
		names = append(names, quoteIdent(kind, name))
	}
	return "SELECT " + strings.Join(names, ", ") + " FROM " + quoteIdent(kind, MigrationsTable)
}

// insertRowPrefix 给出 kind 这个数据库上执行器写入版本行的语句的开头：表名按 kind 加引号。
func insertRowPrefix(kind dialect.Kind) string {
	return "INSERT INTO " + quoteIdent(kind, MigrationsTable)
}

// TestStepsBeforeVersionsCancelledByCaller 是取到迁移锁之后、执行版本之前的步骤被调用方取消（取消上下文，或者调用方
// 给定的期限已到）：取出执行迁移语句的连接，在它上面设置等锁上限、会话级参数与读取设置用的会话信息，确认系统表是否存在、
// 建系统表、确认系统表有没有 state 列，读取版本行，判定全新库还是存量库，写入基线行，写入直接记为已应用的版本行。被打断的
// 语句的报错一律包装上下文的错误，写明被取消的步骤与
// 数据库返回的错误，不是 ErrLockHeld、ErrLockLost，后面不附带收尾的报错；上下文结束之后不再执行语句。
func TestStepsBeforeVersionsCancelledByCaller(t *testing.T) {
	const (
		tables   = "SELECT 1 FROM information_schema.tables"
		columns  = "SELECT 1 FROM information_schema.columns"
		alterOpt = "SELECT SF_GET_SESSION_PARA_VALUE('ALTER_TABLE_OPT')"
		// cancelled 是 PostgreSQL 系的驱动对被取消的语句返回的错误：它不带上下文的错误。
		cancelled = "canceling statement due to user request"
	)
	reconcile := GoVersion{Track: TrackMain, Number: 3, Name: "reconcile", Kind: KindSchemaGo, RollbackSafe: RollbackSafeYes, LegacyOnly: true, Run: noopMigration}
	cases := []struct {
		name string
		kind dialect.Kind
		// pin 为 true 时执行的是取出执行迁移语句的连接并设置等锁上限这一步，其余步骤在 migrate 里执行。
		pin bool
		// arrange 给脚本驱动安排回答与被挡住的语句；kind 是这个用例的数据库种类，执行器的语句里的标识符按它加引号。
		arrange func(t *testing.T, kind dialect.Kind, d *lockScriptDriver, plan *Plan)
		// step 是被取消的步骤，detail 是错误里写出的数据库返回的错误，空串表示不写；<上下文错误> 换成上下文错误的文本。
		step, detail string
	}{
		{"设置等锁上限", dialect.PostgreSQL, true, func(_ *testing.T, kind dialect.Kind, d *lockScriptDriver, _ *Plan) {
			d.blockOn = "SET lock_timeout"
		}, "在执行迁移语句的连接上设置等锁上限（SET lock_timeout = 30000）", ""},
		{"设置等锁上限", dialect.MySQL, true, func(_ *testing.T, kind dialect.Kind, d *lockScriptDriver, _ *Plan) {
			d.blockOn = "SET SESSION lock_wait_timeout"
		}, "在执行迁移语句的连接上设置等锁上限（SET SESSION lock_wait_timeout = 30）", ""},
		{"设置等锁上限", dialect.Dameng, true, func(_ *testing.T, kind dialect.Kind, d *lockScriptDriver, _ *Plan) {
			d.setAnswer("SELECT SF_GET_SESSION_PARA_VALUE", "10")
			d.blockOn = "CALL SF_SET_SESSION_PARA_VALUE('DDL_WAIT_TIME', 30)"
		}, "在执行迁移语句的连接上设置等锁上限（CALL SF_SET_SESSION_PARA_VALUE('DDL_WAIT_TIME', 30)）", ""},
		{"读取会话号", dialect.PostgreSQL, true, func(_ *testing.T, kind dialect.Kind, d *lockScriptDriver, _ *Plan) {
			d.blockOn = "SELECT pg_backend_pid()"
		}, "读取执行迁移语句的连接的会话号", ""},
		{"读取连接号", dialect.MySQL, true, func(_ *testing.T, kind dialect.Kind, d *lockScriptDriver, _ *Plan) {
			d.blockOn = "SELECT CONNECTION_ID()"
		}, "读取执行迁移语句的 MySQL 连接号", ""},
		{"读取模式名", dialect.Dameng, true, func(_ *testing.T, kind dialect.Kind, d *lockScriptDriver, _ *Plan) {
			d.blockOn = "SELECT SYS_CONTEXT('USERENV', 'CURRENT_SCHEMA')"
		}, "读取达梦当前模式名", ""},
		{"读取等锁上限的取值", dialect.Dameng, true, func(_ *testing.T, kind dialect.Kind, d *lockScriptDriver, _ *Plan) {
			d.setAnswer("SELECT SF_GET_SESSION_PARA_VALUE('DDL_WAIT_TIME')", "10")
			d.blockOn = "SELECT SF_GET_SESSION_PARA_VALUE"
		}, "读取达梦 DDL_WAIT_TIME 的取值", ""},
		{"读取加列方式的取值", dialect.Dameng, true, func(_ *testing.T, kind dialect.Kind, d *lockScriptDriver, _ *Plan) {
			d.setAnswer("SELECT SF_GET_SESSION_PARA_VALUE('DDL_WAIT_TIME')", "10")
			d.blockOn = alterOpt
		}, "读取达梦 ALTER_TABLE_OPT 的取值", ""},
		{"设置加列方式", dialect.Dameng, true, func(_ *testing.T, kind dialect.Kind, d *lockScriptDriver, _ *Plan) {
			d.setAnswer("SELECT SF_GET_SESSION_PARA_VALUE", "0")
			d.blockOn = "CALL SF_SET_SESSION_PARA_VALUE('ALTER_TABLE_OPT', 3)"
		}, "在执行迁移语句的连接上设置会话级参数（CALL SF_SET_SESSION_PARA_VALUE('ALTER_TABLE_OPT', 3)）", ""},
		{"确认系统表是否存在", dialect.PostgreSQL, false, func(_ *testing.T, kind dialect.Kind, d *lockScriptDriver, _ *Plan) {
			d.blockOn, d.blockArg, d.blockErr = tables, MigrationsTable, errors.New(cancelled)
		}, "确认系统表 schema_migrations 是否存在", "数据库返回的错误：查询表 schema_migrations 是否存在失败: " + cancelled},
		{"建系统表", dialect.MySQL, false, func(_ *testing.T, kind dialect.Kind, d *lockScriptDriver, _ *Plan) {
			d.setAnswer(tables)
			d.blockOn = "CREATE TABLE " + quoteIdent(kind, MigrationsTable)
		}, "建系统表 schema_migrations", ""},
		{"确认系统表有没有 state 列", dialect.MySQL, false, func(_ *testing.T, kind dialect.Kind, d *lockScriptDriver, _ *Plan) {
			d.setAnswer(tables, int64(1))
			d.blockOn, d.blockArg, d.blockErr = columns, stateColumn, errors.New(cancelled)
		}, "确认系统表 schema_migrations 有没有 state 列", "数据库返回的错误：查询表 schema_migrations 的列 state 是否存在失败: " + cancelled},
		{"读取版本行", dialect.Kingbase, false, func(_ *testing.T, kind dialect.Kind, d *lockScriptDriver, _ *Plan) {
			d.setAnswer(tables, int64(1))
			d.setAnswer(columns, int64(1))
			d.setAnswer(versionsQueryPrefix(kind))
			d.blockOn, d.blockArg = versionsQueryPrefix(kind), string(TrackMain)
		}, "读取轨道 main 的版本行", ""},
		{"判定全新库还是存量库", dialect.Dameng, false, func(_ *testing.T, kind dialect.Kind, d *lockScriptDriver, _ *Plan) {
			d.setAnswer("SELECT 1 FROM all_tables", int64(1))
			d.setAnswer("SELECT 1 FROM all_tab_columns", int64(1))
			d.setAnswer(versionsQueryPrefix(kind))
			d.blockOn, d.blockArg = "SELECT 1 FROM all_tables", "sample_tokens"
		}, "判定 main 轨道是全新库还是存量库", "数据库返回的错误：确认应用表 sample_tokens 是否存在失败: 查询表 sample_tokens 是否存在失败: <上下文错误>"},
		{"写入基线行的事务", dialect.PostgreSQL, false, func(_ *testing.T, kind dialect.Kind, d *lockScriptDriver, _ *Plan) {
			d.setAnswer(tables, int64(1))
			d.setAnswer(columns, int64(1))
			d.setAnswer(versionsQueryPrefix(kind))
			d.blockOn = "SET LOCAL lock_timeout"
		}, "写入基线行", "数据库返回的错误：在事务里设置等锁上限失败: <上下文错误>"},
		{"写入基线行", dialect.SQLite, false, func(_ *testing.T, kind dialect.Kind, d *lockScriptDriver, _ *Plan) {
			d.setAnswer("SELECT 1 FROM sqlite_master", int64(1))
			d.setAnswer("SELECT 1 FROM pragma_table_info", int64(1))
			d.setAnswer(versionsQueryPrefix(kind))
			d.blockOn, d.blockArg = insertRowPrefix(kind), string(TrackMain)
		}, "写入轨道 main 的版本 0（baseline）的版本行", ""},
		{"写入直接记为已应用的版本行", dialect.MySQL, false, func(t *testing.T, kind dialect.Kind, d *lockScriptDriver, plan *Plan) {
			d.setAnswer(tables)
			// 库里已经有版本 1 与版本 2 的版本行；版本 3 只对存量库执行，在全新库上直接记为已应用。
			var applied [][]driver.Value
			for _, v := range plan.Versions(dialect.MySQL, TrackMain) {
				if v.Number <= 2 {
					applied = append(applied, []driver.Value{int64(v.Number), v.Name, v.Checksum, int64(1), StateDone})
				}
			}
			d.setRows(versionsQueryPrefix(kind), applied...)
			d.blockOn, d.blockArg = insertRowPrefix(kind), string(TrackMain)
		}, "写入轨道 main 的版本 3（reconcile）的版本行", ""},
	}
	for _, end := range callerEnds {
		t.Run("取出执行迁移语句的连接，"+end.name, func(t *testing.T) {
			d := &lockScriptDriver{}
			pool := scriptedLockPool(t, d)
			ctx, endCaller := end.start()
			endCaller()
			r := &migrationRun{kind: dialect.PostgreSQL, pool: pool, logf: nopLogf, runCtx: ctx}
			assertCallerEnded(t, r.pinWorkConn(), end, "取出执行迁移语句的连接", "")
			if executed, inUse := d.statements(), pool.Stats().InUse; len(executed) != 0 || inUse != 0 {
				t.Errorf("上下文已经结束，执行的语句 = %q，连接池里在用的连接 = %d, want 没有语句与 0", executed, inUse)
			}
		})
	}
	for _, c := range cases {
		for _, end := range callerEnds {
			t.Run(c.name+"，"+string(c.kind)+"，"+end.name, func(t *testing.T) {
				plan := samplePlan(t, reconcile)
				d := &lockScriptDriver{entered: make(chan struct{}, 1)}
				c.arrange(t, c.kind, d, plan)
				pool := scriptedLockPool(t, d)
				r := &migrationRun{
					kind: c.kind, pool: pool, logf: nopLogf, plan: plan, schema: "NMLX_TEST", sameDatabase: true,
					opts: Options{Tracks: bothTracks(), LegacyAppTables: sampleLegacyAppTables(), StatementWait: 30 * time.Second},
				}
				if !c.pin {
					conn, err := pool.Conn(context.Background())
					if err != nil {
						t.Fatalf("取出执行迁移语句的连接失败: %v", err)
					}
					t.Cleanup(func() { _ = conn.Close() })
					r.work = conn
				}
				ctx, endCaller := end.start()
				defer endCaller()
				r.runCtx = ctx
				done := make(chan error, 1)
				go func() {
					if c.pin {
						done <- r.pinWorkConn()
						return
					}
					done <- r.migrate()
				}()
				awaitBlocked(t, d)
				endCaller()
				assertCallerEnded(t, awaitError(t, done), end, c.step, strings.ReplaceAll(c.detail, "<上下文错误>", end.want.Error()))

				if executed := d.statements(); d.cancelledCalls() != 0 {
					t.Errorf("上下文结束之后又执行了语句：%q", executed)
				}
				if c.pin && pool.Stats().InUse != 0 {
					t.Errorf("设置等锁上限失败之后，执行迁移语句的连接没有被归还或者丢弃：%q", d.statements())
				}
			})
		}
	}
}

// TestSQLiteDataTxStartCancelledByCaller 是 SQLite 上单事务的数据版本开头的保存点被调用方取消打断：报错按调用方取消
// 归类，写明被取消的版本与建立保存点的报错，包装上下文的错误，不是 ErrLockLost；上下文结束之后不再执行语句。
func TestSQLiteDataTxStartCancelledByCaller(t *testing.T) {
	dataTx := GoVersion{Track: TrackMain, Number: 3, Name: "backfill", Kind: KindDataTx, RollbackSafe: RollbackSafeYes, Run: noopMigration}
	for _, end := range callerEnds {
		t.Run(end.name, func(t *testing.T) {
			d := &lockScriptDriver{entered: make(chan struct{}, 1), blockOn: "SAVEPOINT "}
			pool := scriptedLockPool(t, d)
			conn, err := pool.Conn(context.Background())
			if err != nil {
				t.Fatalf("取出执行迁移语句的连接失败: %v", err)
			}
			t.Cleanup(func() { _ = conn.Close() })
			plan := samplePlan(t, dataTx)
			r := &migrationRun{kind: dialect.SQLite, pool: pool, work: conn, logf: nopLogf, plan: plan, opts: Options{Tracks: bothTracks()}}
			ctx, endCaller := end.start()
			defer endCaller()
			r.runCtx = ctx
			done := make(chan error, 1)
			go func() {
				for _, v := range plan.Versions(dialect.SQLite, TrackMain) {
					if v.Number == dataTx.Number {
						done <- r.apply(TrackMain, v, false)
						return
					}
				}
				done <- fmt.Errorf("计划里没有版本 %d", dataTx.Number)
			}()
			awaitBlocked(t, d)
			endCaller()
			assertCallerEnded(t, awaitError(t, done), end, "执行main 轨道的版本 3（backfill）",
				"数据库返回的错误：建立保存点 dbschema_sp1 失败: "+end.want.Error())
			if executed := d.statements(); d.cancelledCalls() != 0 || len(executed) != 1 {
				t.Errorf("建立保存点被取消之后执行的语句 = %q, want 只有建立保存点这一条", executed)
			}
		})
	}
}

// TestGuardEvaluationCancelledByCaller 是执行版本时求值守卫的查询被中断时的归类。守卫在每条语句执行之前求值，它的查询
// 出错与语句本身出错按同一个规则归类：
//   - 保活语句出过错（迁移锁丢失）时按迁移锁丢失归类；
//   - 调用方取消上下文，或者调用方给定的期限已到时按调用方取消归类：错误包装上下文的错误，写明正在执行的语句与数据库
//     返回的错误，不是 ErrStatementBlocked。数据库返回的错误是驱动对取消的说明时（openGauss）说明写在括号里，括号后面
//     带着上下文的错误；驱动原样返回上下文的错误时，求值守卫失败的错误包装它并以它的文本结尾，错误的末尾没有重复写出它；
//   - 上下文没有结束、迁移锁没有丢失时，错误写明求值守卫失败并包装它。
//
// 守卫查询被中断时它所在的语句没有下发，PostgreSQL 系上版本的事务回滚，上下文结束之后不执行语句。
func TestGuardEvaluationCancelledByCaller(t *testing.T) {
	const guard = "SELECT 1 FROM information_schema.columns"
	// 版本 2 只有一条语句，它处在 hasColumn 守卫之内。
	plan, err := NewPlan(fstest.MapFS{
		scriptPath("postgres", TrackMain, 1, "init"):   &fstest.MapFile{Data: []byte(script("true", "CREATE TABLE sample_tokens (id INTEGER PRIMARY KEY)"))},
		scriptPath("postgres", TrackMain, 2, "change"): &fstest.MapFile{Data: []byte(script("true", "{{- if not (hasColumn \"sample_tokens\" \"expired_at\")}}\nALTER TABLE sample_tokens ADD COLUMN expired_at TIMESTAMP\n{{- end }}"))},
	}, nil)
	if err != nil {
		t.Fatalf("构造计划失败: %v", err)
	}
	version := plan.Versions(dialect.PostgreSQL, TrackMain)[1]
	step := fmt.Sprintf("执行%s 轨道的版本 %d（%s）的第 1 条语句", version.Track, version.Number, version.Name)
	// work 给出执行版本 2 用的执行器：语句都落在脚本驱动 d 的一条连接上。
	work := func(t *testing.T, kind dialect.Kind, d *lockScriptDriver) (*migrationRun, *sql.Conn) {
		t.Helper()
		pool := scriptedLockPool(t, d)
		conn, err := pool.Conn(context.Background())
		if err != nil {
			t.Fatalf("取出执行迁移语句的连接失败: %v", err)
		}
		t.Cleanup(func() { _ = conn.Close() })
		r := &migrationRun{
			kind: kind, pool: pool, work: conn, logf: nopLogf, sameDatabase: true,
			opts: Options{Tracks: bothTracks(), StatementWait: 30 * time.Second},
		}
		return r, conn
	}
	// guardFailure 给出第 1 条语句的守卫查询以 guardErr 出错时「求值守卫失败」的错误文本。
	guardFailure := func(t *testing.T, kind dialect.Kind, guardErr error) string {
		t.Helper()
		d := &lockScriptDriver{}
		d.setFailure(guard, guardErr)
		_, conn := work(t, kind, d)
		_, failure := version.Script.render(0, &guardQueries{kind: kind, q: conn, ctx: context.Background()})
		if failure == nil {
			t.Fatalf("守卫查询出错时求值守卫没有报错")
		}
		return failure.Error()
	}
	// assertInterrupted 核对守卫查询被中断之后没有下发语句，版本的事务已经回滚，上下文结束之后没有再执行语句。
	assertInterrupted := func(t *testing.T, d *lockScriptDriver) {
		t.Helper()
		executed := d.statements()
		if hasPrefix(executed, "ALTER TABLE") || hasPrefix(executed, "CREATE INDEX") {
			t.Errorf("守卫查询被中断之后仍然下发了语句：%q", executed)
		}
		if !slices.Contains(executed, "ROLLBACK") {
			t.Errorf("守卫查询被中断之后版本的事务没有回滚：%q", executed)
		}
		if n := d.cancelledCalls(); n != 0 {
			t.Errorf("上下文结束之后又执行了 %d 条语句：%q", n, executed)
		}
	}

	cancelled := errors.New("canceling statement due to user request")
	for _, c := range []struct {
		name string
		kind dialect.Kind
		// guardErr 是守卫查询在上下文结束之后返回的错误，nil 表示驱动原样返回上下文的错误。
		guardErr error
		// described 表示数据库返回的错误是驱动对取消的说明，不包装上下文的错误。
		described bool
	}{
		{"驱动原样返回上下文的错误", dialect.PostgreSQL, nil, false},
		{"驱动返回它对取消的说明", dialect.OpenGauss, cancelled, true},
	} {
		for _, end := range callerEnds {
			t.Run(c.name+"，"+end.name, func(t *testing.T) {
				d := &lockScriptDriver{entered: make(chan struct{}, 1), blockOn: guard, blockErr: c.guardErr}
				r, _ := work(t, c.kind, d)
				ctx, endCaller := end.start()
				defer endCaller()
				r.runCtx = ctx
				done := make(chan error, 1)
				go func() { done <- r.apply(TrackMain, version, false) }()
				awaitBlocked(t, d)
				endCaller()
				got := awaitError(t, done)
				for _, absent := range []error{ErrLockLost, ErrStatementBlocked} {
					if errors.Is(got, absent) {
						t.Errorf("报错 %v 被归入了 %v", got, absent)
					}
				}
				detail := c.guardErr
				if detail == nil {
					detail = end.want
				}
				want := step + "时" + end.what + "（数据库返回的错误：" + guardFailure(t, c.kind, detail) + "）"
				if c.described {
					want += ": " + end.want.Error()
				}
				if !errors.Is(got, end.want) || got.Error() != want {
					t.Fatalf("报错 = %q, want %q", got, want)
				}
				assertInterrupted(t, d)
			})
		}
	}
	t.Run("迁移锁丢失", func(t *testing.T) {
		d := &lockScriptDriver{entered: make(chan struct{}, 1), blockOn: guard}
		r, _ := work(t, dialect.PostgreSQL, d)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		r.runCtx = ctx
		r.lock = &migrationLock{}
		done := make(chan error, 1)
		go func() { done <- r.apply(TrackMain, version, false) }()
		awaitBlocked(t, d)
		// 保活语句出错：执行器取消自己的上下文，正在求值的守卫查询随之停止。
		r.lock.mu.Lock()
		r.lock.lostErr = errors.New("在持有迁移锁的连接上执行 \"SELECT 1\" 失败: 连接已被关闭")
		r.lock.mu.Unlock()
		cancel()
		got := awaitError(t, done)
		want := "迁移锁在迁移期间丢失：" + step + "时保活语句出错（在持有迁移锁的连接上执行 \"SELECT 1\" 失败: 连接已被关闭），迁移已经中止"
		if !errors.Is(got, ErrLockLost) || got.Error() != want {
			t.Fatalf("报错 = %q, want 包装 ErrLockLost 的 %q", got, want)
		}
		if errors.Is(got, context.Canceled) {
			t.Errorf("迁移锁丢失时取消上下文的是执行器自己，报错 %v 却被归入了调用方取消", got)
		}
		assertInterrupted(t, d)
	})
	t.Run("上下文没有结束", func(t *testing.T) {
		cause := errors.New("模拟的守卫查询出错")
		d := &lockScriptDriver{}
		d.setFailure(guard, cause)
		r, _ := work(t, dialect.PostgreSQL, d)
		r.runCtx = context.Background()
		got := r.apply(TrackMain, version, false)
		want := fmt.Sprintf("%s 轨道的版本 %d（%s）的第 1 条语句求值守卫失败: %s", version.Track, version.Number, version.Name, guardFailure(t, dialect.PostgreSQL, cause))
		if !errors.Is(got, cause) || got.Error() != want {
			t.Fatalf("报错 = %q, want 写明求值守卫失败并包装守卫查询的错误 %q", got, want)
		}
		assertInterrupted(t, d)
	})
}
