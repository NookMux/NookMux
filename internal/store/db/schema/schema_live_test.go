package dbschema

import (
	"bufio"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	osexec "os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	dbstore "github.com/NookMux/NookMux/internal/store/db"
	"github.com/NookMux/NookMux/internal/store/dialect"
	"github.com/NookMux/NookMux/internal/store/storetest"
	"gorm.io/gorm/clause"
)

// openLive 清空当前测试库并打开它的句柄，测试结束时关闭。
func openLive(t *testing.T) (*dbstore.Handle, dialect.Kind) {
	t.Helper()
	target := storetest.Boot(t)
	handle, err := dbstore.Open(target.Kind, target.DSN)
	if err != nil {
		t.Fatalf("打开 %s 库失败: %v", target.Kind, err)
	}
	t.Cleanup(func() {
		if err := handle.Close(); err != nil {
			t.Errorf("关闭 %s 库的句柄失败: %v", target.Kind, err)
		}
	})
	return handle, target.Kind
}

// openNeighbor 打开同一个实例上另一个库（PostgreSQL 系与 MySQL）或另一个模式（达梦）的句柄：database
// 非空时替换连接串里的库名，schema 非空时替换达梦连接串里 schema 参数的值。测试结束时关闭。
func openNeighbor(t *testing.T, kind dialect.Kind, database, schema string) *dbstore.Handle {
	t.Helper()
	target := storetest.Current(t)
	dsn := target.DSN
	if kind == dialect.Dameng {
		dsn = withDamengSchema(t, dsn, schema)
	} else {
		u, err := url.Parse(dsn)
		if err != nil {
			t.Fatalf("解析 %s 库的连接串失败: %v", kind, err)
		}
		if database != "" {
			u.Path = "/" + database
		}
		dsn = u.String()
	}
	handle, err := dbstore.Open(kind, dsn)
	if err != nil {
		t.Fatalf("打开同一实例上的另一个库或模式失败: %v", err)
	}
	t.Cleanup(func() {
		if err := handle.Close(); err != nil {
			t.Errorf("关闭句柄失败: %v", err)
		}
	})
	return handle
}

// withDamengSchema 把达梦连接串里 schema 参数的值换成 schema，连接串的其余部分按原样保留。达梦驱动不做
// percent-decode，口令里的 @ 按字面值写在连接串里，所以不经过 URL 的解析与拼接（URL 会把它编码成 %40）；
// 与驱动一样，以最后一个 ? 之后的参数段为准。
func withDamengSchema(t *testing.T, dsn, schema string) string {
	t.Helper()

	question := strings.LastIndex(dsn, "?")
	if question < 0 {
		t.Fatalf("达梦的连接串里没有参数段，找不到 schema 参数")
	}
	params := strings.Split(dsn[question+1:], "&")
	replaced := false
	for i, param := range params {
		if name, _, ok := strings.Cut(param, "="); ok && name == "schema" {
			params[i] = "schema=" + schema
			replaced = true
		}
	}
	if !replaced {
		t.Fatalf("达梦的连接串里没有 schema 参数")
	}
	return dsn[:question+1] + strings.Join(params, "&")
}

// livePool 返回 handle 的连接池。
func livePool(t *testing.T, handle *dbstore.Handle) *sql.DB {
	t.Helper()
	pool, err := handle.SQLDB()
	if err != nil {
		t.Fatalf("取出连接池失败: %v", err)
	}
	return pool
}

// liveConn 从 pool 取出一条连接，测试结束时归还。
func liveConn(t *testing.T, pool *sql.DB) *sql.Conn {
	t.Helper()
	conn, err := pool.Conn(context.Background())
	if err != nil {
		t.Fatalf("取出连接失败: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

// liveExec 在连接上执行一条语句。
func liveExec(t *testing.T, conn *sql.Conn, statement string, args ...any) {
	t.Helper()
	if _, err := conn.ExecContext(context.Background(), statement, args...); err != nil {
		t.Fatalf("执行 %q 失败: %v", statement, err)
	}
}

// liveStrings 执行一条只取第一列的查询，返回每一行的第一列。
func liveStrings(t *testing.T, conn *sql.Conn, query string, args ...any) []string {
	t.Helper()
	rows, err := conn.QueryContext(context.Background(), query, args...)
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

// liveString 执行一条只返回一个值的查询。
func liveString(t *testing.T, conn *sql.Conn, query string, args ...any) string {
	t.Helper()
	got := liveStrings(t, conn, query, args...)
	if len(got) != 1 {
		t.Fatalf("%q 返回了 %d 行, want 1 行", query, len(got))
	}
	return got[0]
}

// lower 把一组名字转成小写。
func lower(names []string) []string {
	out := make([]string, len(names))
	for i, name := range names {
		out[i] = strings.ToLower(name)
	}
	return out
}

// sampleColumns 返回 sample_tokens 的列名（小写，按定义顺序）。
func sampleColumns(t *testing.T, conn *sql.Conn, kind dialect.Kind) []string {
	t.Helper()
	switch {
	case isPostgresFamily(kind):
		return lower(liveStrings(t, conn, "SELECT column_name FROM information_schema.columns WHERE table_schema = current_schema() AND table_name = 'sample_tokens' ORDER BY ordinal_position"))
	case kind == dialect.MySQL:
		return lower(liveStrings(t, conn, "SELECT column_name FROM information_schema.columns WHERE table_schema = DATABASE() AND table_name = 'sample_tokens' ORDER BY ordinal_position"))
	case kind == dialect.Dameng:
		return lower(liveStrings(t, conn, "SELECT column_name FROM all_tab_columns WHERE owner = SYS_CONTEXT('USERENV', 'CURRENT_SCHEMA') AND table_name = 'SAMPLE_TOKENS' ORDER BY column_id"))
	case kind == dialect.SQLite:
		return lower(liveStrings(t, conn, "SELECT name FROM pragma_table_info('sample_tokens') ORDER BY cid"))
	}
	t.Fatalf("没有 %s 上的列名查询", kind)
	return nil
}

// sampleIndexes 返回 sample_tokens 上显式建出的索引名（小写），不含数据库为主键或唯一约束自动建的索引。
func sampleIndexes(t *testing.T, conn *sql.Conn, kind dialect.Kind) []string {
	t.Helper()
	switch {
	case isPostgresFamily(kind):
		return lower(liveStrings(t, conn, "SELECT indexname FROM pg_indexes WHERE schemaname = current_schema() AND tablename = 'sample_tokens'"))
	case kind == dialect.MySQL:
		return lower(liveStrings(t, conn, "SELECT DISTINCT index_name FROM information_schema.statistics WHERE table_schema = DATABASE() AND table_name = 'sample_tokens'"))
	case kind == dialect.Dameng:
		// 达梦为主键自动建的索引名形如 INDEX34070251。
		return lower(liveStrings(t, conn, "SELECT index_name FROM all_indexes WHERE owner = SYS_CONTEXT('USERENV', 'CURRENT_SCHEMA') AND table_name = 'SAMPLE_TOKENS' AND index_name NOT LIKE 'INDEX%'"))
	case kind == dialect.SQLite:
		return lower(liveStrings(t, conn, "SELECT name FROM pragma_index_list('sample_tokens') WHERE origin = 'c'"))
	}
	t.Fatalf("没有 %s 上的索引名查询", kind)
	return nil
}

// safeText 给出 rollback_safe 在版本表里的文本：1 或 0。
func safeText(kind dialect.Kind, safe bool) string {
	if safe {
		return "1"
	}
	return "0"
}

// liveRows 返回版本表里的全部版本行，每一行写成 "轨道:版本:名称:rollback_safe"。
func liveRows(t *testing.T, conn *sql.Conn, kind dialect.Kind) []string {
	t.Helper()
	rows, err := conn.QueryContext(context.Background(), "SELECT track, version, name, rollback_safe FROM schema_migrations ORDER BY track, version")
	if err != nil {
		t.Fatalf("读取版本行失败: %v", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var (
			track, name, safe string
			version           int
		)
		if err := rows.Scan(&track, &version, &name, &safe); err != nil {
			t.Fatalf("读取版本行失败: %v", err)
		}
		out = append(out, fmt.Sprintf("%s:%d:%s:%s", track, version, name, truthText(t, safe)))
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("读取版本行失败: %v", err)
	}
	return out
}

// truthText 把 rollback_safe 列的取值统一写成 1 或 0：PostgreSQL 系给出 true 或 false，其余数据库给出整数。
func truthText(t *testing.T, value string) string {
	t.Helper()
	switch strings.ToLower(value) {
	case "true", "t", "1":
		return "1"
	case "false", "f", "0":
		return "0"
	}
	t.Fatalf("rollback_safe 列的取值 %q 不是布尔值", value)
	return ""
}

// freshRows 给出示例脚本在一个全新的同库上执行之后应当有的版本行。
func freshRows(kind dialect.Kind) []string {
	return []string{
		"log:1:sample_init:" + safeText(kind, true),
		"main:1:sample_init:" + safeText(kind, true),
		"main:2:sample_guarded:" + safeText(kind, false),
	}
}

// legacyRows 给出示例脚本在一个存量的同库上执行之后应当有的版本行。
func legacyRows(kind dialect.Kind) []string {
	return []string{
		"log:0:baseline:" + safeText(kind, true),
		"log:1:sample_init:" + safeText(kind, true),
		"main:0:baseline:" + safeText(kind, true),
		"main:1:sample_init:" + safeText(kind, true),
		"main:2:sample_guarded:" + safeText(kind, false),
	}
}

// nopLogf 丢弃执行器与迁移锁的日志。
func nopLogf(string, ...any) {}

// liveOptions 给出对 handle 执行示例脚本两条轨道的参数。
func liveOptions(handle *dbstore.Handle) Options {
	return Options{Tracks: bothTracks(), LegacyAppTables: sampleLegacyAppTables(), MainDB: handle, Logf: nopLogf}
}

// holdVersion 给出一个在迁移锁里停留 hold 这么久的 Go 迁移。
func holdVersion(track Track, number int, hold time.Duration) GoVersion {
	return GoVersion{Track: track, Number: number, Name: "hold", Kind: KindSchemaGo, RollbackSafe: RollbackSafeYes,
		Run: func(Context) error {
			time.Sleep(hold)
			return nil
		}}
}

// legacySampleStatements 按版本 1 的旧结构建出示例表，模拟旧版本程序留下的、还没有版本表的库。
func legacySampleStatements(kind dialect.Kind) []string {
	key := "key"
	if kind == dialect.MySQL {
		key = "`key`"
	} else if kind == dialect.Dameng {
		key = "\"key\""
	}
	integer := "INTEGER"
	if kind == dialect.MySQL || kind == dialect.Dameng {
		integer = "INT"
	}
	return []string{
		"CREATE TABLE sample_tokens (id " + integer + " PRIMARY KEY, " + key + " VARCHAR(64) NOT NULL, name VARCHAR(64), reason VARCHAR(32))",
		"CREATE INDEX sample_tokens_old_idx ON sample_tokens (name)",
		"CREATE TABLE sample_logs (id " + integer + " PRIMARY KEY, message TEXT)",
	}
}

// TestLiveRunSampleScriptsTwice 是示例脚本在一个空库上连续执行两遍：第一遍建出全部结构，第二遍不报错、
// 不下发任何语句、结构不变。把版本 2 的版本行去掉、强迫它再执行一遍时，处在守卫之内的语句都不下发，
// 结果不变。
func TestLiveRunSampleScriptsTwice(t *testing.T) {
	handle, kind := openLive(t)
	conn := liveConn(t, livePool(t, handle))
	plan := samplePlan(t)
	var first recorder
	if err := Run(context.Background(), plan, handle, first.options(handle)); err != nil {
		t.Fatalf("第一遍执行失败: %v", err)
	}
	if got, want := liveRows(t, conn, kind), freshRows(kind); !slices.Equal(got, want) {
		t.Errorf("第一遍之后的版本行 = %v, want %v", got, want)
	}
	if got, want := sampleColumns(t, conn, kind), wantSampleColumns(kind); !slices.Equal(got, want) {
		t.Errorf("第一遍之后 sample_tokens 的列 = %v, want %v", got, want)
	}
	indexes := sampleIndexes(t, conn, kind)
	if !slices.Contains(indexes, "sample_tokens_key_idx") || slices.Contains(indexes, "sample_tokens_old_idx") {
		t.Errorf("第一遍之后 sample_tokens 的索引 = %v, want 含 sample_tokens_key_idx、不含 sample_tokens_old_idx", indexes)
	}
	tables := sampleTables(t, conn, kind)
	for _, want := range []string{"sample_tokens", "sample_logs", "schema_migrations"} {
		if !slices.Contains(tables, want) {
			t.Errorf("第一遍之后库里没有表 %s：%v", want, tables)
		}
	}

	var second recorder
	if err := Run(context.Background(), plan, handle, second.options(handle)); err != nil {
		t.Fatalf("第二遍执行失败: %v", err)
	}
	if len(second.sent) != 0 {
		t.Errorf("第二遍下发了语句：%q", second.sent)
	}
	if got, want := liveRows(t, conn, kind), freshRows(kind); !slices.Equal(got, want) {
		t.Errorf("第二遍之后的版本行 = %v, want %v", got, want)
	}
	assertSampleStructure(t, conn, kind)

	// 第三遍：去掉版本 2 的版本行，强迫版本 2 再执行一遍。
	liveExec(t, conn, "DELETE FROM schema_migrations WHERE track = 'main' AND version = 2")
	var third recorder
	if err := Run(context.Background(), plan, handle, third.options(handle)); err != nil {
		t.Fatalf("第三遍执行失败: %v", err)
	}
	// 带 IF NOT EXISTS 的语句不在守卫之内，每一遍都下发；MySQL 的目录里没有这样的语句。
	repeatable := 0
	for _, statement := range third.sent {
		if !strings.Contains(strings.ToUpper(statement), "IF NOT EXISTS") {
			t.Errorf("重复执行版本 2 时下发了处在守卫之内的语句：%q", statement)
		}
		repeatable++
	}
	// MySQL 的目录里没有带 IF NOT EXISTS 的改表与建索引语句，只有一条带它的建表语句。
	wantRepeatable := map[dialect.Kind]int{dialect.SQLite: 1, dialect.MySQL: 1, dialect.PostgreSQL: 2, dialect.OpenGauss: 2, dialect.Kingbase: 2, dialect.Dameng: 2}[kind]
	if repeatable != wantRepeatable {
		t.Errorf("重复执行版本 2 时下发了 %d 条语句, want %d：%q", repeatable, wantRepeatable, third.sent)
	}
	if got, want := liveRows(t, conn, kind), freshRows(kind); !slices.Equal(got, want) {
		t.Errorf("第三遍之后的版本行 = %v, want %v", got, want)
	}
	assertSampleStructure(t, conn, kind)
}

// officialScripts 给出正式脚本目录：ScriptFS 的 sql 子目录，数据库种类目录是它的直接子目录。
func officialScripts(t *testing.T) fs.FS {
	t.Helper()
	fsys, err := fs.Sub(ScriptFS, "sql")
	if err != nil {
		t.Fatalf("取出正式脚本目录失败: %v", err)
	}
	return fsys
}

// officialStatements 给出 fsys 这个脚本目录里 kind 这个数据库、track 这条轨道上实际执行的脚本里的全部语句，按
// 执行的先后，每条写成 "轨道:版本:序号:文本"：序号是语句块在脚本里的序号，文本是语句块去掉注释与首尾空白之后
// 的内容，空白已压缩。
func officialStatements(t *testing.T, fsys fs.FS, kind dialect.Kind, track Track) []string {
	t.Helper()
	scripts, err := LoadScripts(fsys)
	if err != nil {
		t.Fatalf("读取正式脚本目录失败: %v", err)
	}
	var out []string
	for _, s := range scripts.scripts[kind][track] {
		for i, block := range s.blocks {
			text, err := stripSQLComments(block)
			if err != nil {
				t.Fatalf("正式脚本 %s 的第 %d 个语句块：%v", s.Path, i+1, err)
			}
			out = append(out, fmt.Sprintf("%s:%d:%d:%s", track, s.Version, i+1, squash(strings.TrimSpace(text))))
		}
	}
	return out
}

// firstDifference 给出 got 与 want 从哪一项开始不同；两者相同时返回空串。
func firstDifference(got, want []string) string {
	for i := 0; i < len(got) && i < len(want); i++ {
		if got[i] != want[i] {
			return fmt.Sprintf("第 %d 条不同：交出 %q，脚本里是 %q", i+1, got[i], want[i])
		}
	}
	if len(got) != len(want) {
		return fmt.Sprintf("条数不同：交出 %d 条，脚本里是 %d 条", len(got), len(want))
	}
	return ""
}

// TestLiveOfficialScriptStatementsObserved 是语句观测入口在正式脚本目录上的结果：全新的库上执行一次正式脚本目录，
// 交给 ObserveStatement 的语句与当前数据库、主库轨道的正式脚本逐条一致（轨道、版本、序号与文本），日志库轨道的
// 版本 1 在同库上不执行、直接记为已应用；紧接着再执行一次时没有尚未应用的版本，没有语句交给它。
func TestLiveOfficialScriptStatementsObserved(t *testing.T) {
	handle, kind := openLive(t)
	scripts := officialScripts(t)
	plan, err := NewPlan(scripts, nil)
	if err != nil {
		t.Fatalf("用正式脚本目录构造计划失败: %v", err)
	}
	var first recorder
	opts := first.options(handle)
	// 判断全新库还是存量库用的应用表名取正式脚本建出的表：主库轨道是主库轨道的版本 1 建出的表，日志库轨道只有 logs。
	opts.LegacyAppTables = map[Track][]string{
		TrackMain: {"options", "users", "channels", "tokens", "logs"},
		TrackLog:  {"logs"},
	}
	if err := Run(context.Background(), plan, handle, opts); err != nil {
		t.Fatalf("在全新的库上执行正式脚本失败: %v", err)
	}
	if got, want := describeStatements(first.seen), officialStatements(t, scripts, kind, TrackMain); !slices.Equal(got, want) {
		t.Errorf("全新的库上交给 ObserveStatement 的语句与正式脚本不一致：%s", firstDifference(got, want))
	}
	wantRows := []string{"log:1:init:" + safeText(kind, true), "main:1:init:" + safeText(kind, true)}
	if got := liveRows(t, liveConn(t, livePool(t, handle)), kind); !slices.Equal(got, wantRows) {
		t.Errorf("版本行 = %v, want %v", got, wantRows)
	}

	var second recorder
	opts.ObserveStatement = func(s Statement) {
		second.seen = append(second.seen, s)
		second.sent = append(second.sent, s.Text)
	}
	if err := Run(context.Background(), plan, handle, opts); err != nil {
		t.Fatalf("第二次执行失败: %v", err)
	}
	if len(second.sent) != 0 {
		t.Errorf("第二次执行没有尚未应用的版本，仍然下发了脚本语句：%q", second.sent)
	}
}

// sampleTables 返回当前库（达梦是当前模式）里的表名，小写。
func sampleTables(t *testing.T, conn *sql.Conn, kind dialect.Kind) []string {
	t.Helper()
	switch {
	case isPostgresFamily(kind):
		return lower(liveStrings(t, conn, "SELECT table_name FROM information_schema.tables WHERE table_schema = current_schema() AND table_type = 'BASE TABLE'"))
	case kind == dialect.MySQL:
		return lower(liveStrings(t, conn, "SELECT table_name FROM information_schema.tables WHERE table_schema = DATABASE() AND table_type = 'BASE TABLE'"))
	case kind == dialect.Dameng:
		return lower(liveStrings(t, conn, "SELECT table_name FROM all_tables WHERE owner = SYS_CONTEXT('USERENV', 'CURRENT_SCHEMA')"))
	case kind == dialect.SQLite:
		return lower(liveStrings(t, conn, "SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%'"))
	}
	t.Fatalf("没有 %s 上的表名查询", kind)
	return nil
}

// wantSampleColumns 给出示例脚本全部执行之后 sample_tokens 的列：加上了 expired_at；reason 列的类型在
// 其余数据库上从 VARCHAR(32) 改成 VARCHAR(64)，在 SQLite 上不能修改列的类型，改为按旧类型加出一个
// 配套的列 reason_wide。
func wantSampleColumns(kind dialect.Kind) []string {
	if kind == dialect.SQLite {
		return []string{"id", "key", "name", "reason", "expired_at", "reason_wide"}
	}
	return []string{"id", "key", "name", "reason", "expired_at"}
}

// assertSampleStructure 核对示例脚本全部执行之后的结构：列与 wantSampleColumns 相同，reason 列的类型已经
// 改变（SQLite 上这一列已经删除），旧索引删除，新索引建出。
func assertSampleStructure(t *testing.T, conn *sql.Conn, kind dialect.Kind) {
	t.Helper()
	if got, want := sampleColumns(t, conn, kind), wantSampleColumns(kind); !slices.Equal(got, want) {
		t.Errorf("sample_tokens 的列 = %v, want %v", got, want)
	}
	if kind != dialect.SQLite {
		guards, err := newGuards(context.Background(), kind, conn)
		if err != nil {
			t.Fatalf("构造守卫失败: %v", err)
		}
		wantType := map[dialect.Kind]string{
			dialect.MySQL: "varchar(64)", dialect.PostgreSQL: "character varying(64)", dialect.OpenGauss: "character varying(64)",
			dialect.Kingbase: "character varying(64 char)", dialect.Dameng: "varchar(64)",
		}[kind]
		if got, err := guards.columnType("sample_tokens", "reason"); err != nil || got != wantType {
			t.Errorf("reason 列的类型 = %q, %v, want %q", got, err, wantType)
		}
	}
	indexes := sampleIndexes(t, conn, kind)
	if !slices.Contains(indexes, "sample_tokens_key_idx") || slices.Contains(indexes, "sample_tokens_old_idx") {
		t.Errorf("sample_tokens 的索引 = %v, want 含 sample_tokens_key_idx、不含 sample_tokens_old_idx", indexes)
	}
}

// TestLiveRunLegacyDatabase 是存量的库：不发任何建表改表语句，只写版本表（基线行与版本 1 的行），然后执行
// 尚未应用的版本 2。
func TestLiveRunLegacyDatabase(t *testing.T) {
	handle, kind := openLive(t)
	conn := liveConn(t, livePool(t, handle))
	for _, statement := range legacySampleStatements(kind) {
		liveExec(t, conn, statement)
	}
	var re recorder
	if err := Run(context.Background(), samplePlan(t), handle, re.options(handle)); err != nil {
		t.Fatalf("执行迁移失败: %v", err)
	}
	if got, want := liveRows(t, conn, kind), legacyRows(kind); !slices.Equal(got, want) {
		t.Errorf("版本行 = %v, want %v", got, want)
	}
	for _, statement := range re.sent {
		// 存量的库不执行版本 1：示例表与日志表都不是执行器建出来的。
		if head := strings.ToUpper(squash(statement)); strings.HasPrefix(head, "CREATE TABLE SAMPLE_TOKENS") || strings.HasPrefix(head, "CREATE TABLE SAMPLE_LOGS") {
			t.Errorf("存量的库上执行了版本 1 的建表语句：%q", statement)
		}
	}
	// 版本 2 的改动全部生效。
	assertSampleStructure(t, conn, kind)
	wantStatements := map[dialect.Kind]int{dialect.MySQL: 5}[kind]
	if wantStatements == 0 {
		wantStatements = 4
	}
	if got := len(re.sent); got != wantStatements {
		t.Errorf("存量的库上下发了 %d 条语句, want %d：%q", got, wantStatements, re.sent)
	}
}

// openRival 打开当前测试库的另一个句柄并返回它的连接池：它与 openLive 打开的句柄各有各的连接池，
// 相当于另一个进程的连接。
func openRival(t *testing.T, kind dialect.Kind) *sql.DB {
	t.Helper()
	target := storetest.Current(t)
	handle, err := dbstore.Open(kind, target.DSN)
	if err != nil {
		t.Fatalf("打开 %s 库的另一个句柄失败: %v", kind, err)
	}
	t.Cleanup(func() {
		if err := handle.Close(); err != nil {
			t.Errorf("关闭句柄失败: %v", err)
		}
	})
	return livePool(t, handle)
}

// TestLiveGuards 是四个守卫函数在真实库上的取值：存在与不存在两种结果，列名按整个名字比较（表里另有以
// 被查列名结尾的列时不算这一列存在），视图不算表，columnType 按各库的写法给出类型名。
func TestLiveGuards(t *testing.T) {
	handle, kind := openLive(t)
	conn := liveConn(t, livePool(t, handle))
	liveExec(t, conn, "CREATE TABLE sample_tokens (id INTEGER PRIMARY KEY, reason VARCHAR(32), expired_reason VARCHAR(32))")
	liveExec(t, conn, "CREATE INDEX sample_tokens_key_idx ON sample_tokens (id)")
	if kind != dialect.SQLite {
		liveExec(t, conn, "CREATE VIEW sample_tokens_view AS SELECT * FROM sample_tokens")
		// MySQL 与达梦上清空库的底座只删表，视图由这个用例自己删除。
		t.Cleanup(func() { liveExec(t, conn, "DROP VIEW sample_tokens_view") })
	}
	guards, err := newGuards(context.Background(), kind, conn)
	if err != nil {
		t.Fatalf("构造守卫失败: %v", err)
	}
	check := func(name string, got, want bool, err error) {
		t.Helper()
		if err != nil || got != want {
			t.Errorf("%s = %v, %v, want %v", name, got, err, want)
		}
	}
	table, err := guards.HasTable("sample_tokens")
	check("hasTable sample_tokens", table, true, err)
	table, err = guards.HasTable("sample_tokens_view")
	check("hasTable sample_tokens_view", table, false, err)
	table, err = guards.HasTable("nope")
	check("hasTable nope", table, false, err)

	// 表里有以 reason 结尾的另一列 expired_reason：hasColumn reason 仍然为 true，被查的列不存在时为 false。
	column, err := guards.HasColumn("sample_tokens", "reason")
	check("hasColumn reason", column, true, err)
	column, err = guards.HasColumn("sample_tokens", "expired_reason")
	check("hasColumn expired_reason", column, true, err)
	column, err = guards.HasColumn("sample_tokens", "eason")
	check("hasColumn eason", column, false, err)
	column, err = guards.HasColumn("sample_tokens", "nope")
	check("hasColumn nope", column, false, err)
	column, err = guards.HasColumn("nope", "reason")
	check("hasColumn nope.reason", column, false, err)

	index, err := guards.HasIndex("sample_tokens", "sample_tokens_key_idx")
	check("hasIndex sample_tokens_key_idx", index, true, err)
	index, err = guards.HasIndex("sample_tokens", "sample_tokens_old_idx")
	check("hasIndex sample_tokens_old_idx", index, false, err)
	index, err = guards.HasIndex("nope", "sample_tokens_key_idx")
	check("hasIndex nope.sample_tokens_key_idx", index, false, err)

	wantType := map[dialect.Kind]string{
		dialect.SQLite: "varchar(32)", dialect.MySQL: "varchar(32)", dialect.PostgreSQL: "character varying(32)",
		dialect.OpenGauss: "character varying(32)", dialect.Kingbase: "character varying(32 char)", dialect.Dameng: "varchar(32)",
	}[kind]
	for _, c := range []struct{ table, column, want string }{
		{"sample_tokens", "reason", wantType},
		{"sample_tokens", "nope", ""},
		{"nope", "reason", ""},
	} {
		if got, err := guards.columnType(c.table, c.column); err != nil || got != c.want {
			t.Errorf("columnType %s.%s = %q, %v, want %q", c.table, c.column, got, err, c.want)
		}
	}
}

// skipSQLite 让只在网络数据库上运行的用例在 SQLite 上跳过，coveredBy 说明覆盖同一情形的 SQLite 用例。
func skipSQLite(t *testing.T, kind dialect.Kind, coveredBy string) {
	t.Helper()
	if kind == dialect.SQLite {
		t.Skipf("SQLite 上写事务本身就是迁移锁，这个情形由 %s 覆盖", coveredBy)
	}
}

// probeLockSettings 给出真实库用例里取迁移锁用的设置：保活间隔 1 秒，持锁连接的空闲超时 3 秒。
func probeLockSettings(wait time.Duration) lockSettings {
	return lockSettings{wait: wait, keepAlive: time.Second, idle: 3 * time.Second, applicationName: "nookmux-migration:test"}
}

// takeLiveLock 在 pool 上取迁移锁，失败时判测试失败。
func takeLiveLock(t *testing.T, pool *sql.DB, kind dialect.Kind, settings lockSettings, onLost func(error)) *migrationLock {
	t.Helper()
	lock, err := acquireMigrationLock(context.Background(), pool, kind, settings, nopLogf, onLost)
	if err != nil {
		t.Fatalf("取迁移锁失败: %v", err)
	}
	return lock
}

// neighborDatabase 给出同一个实例上另一个库的库名（PostgreSQL 系与 MySQL）；达梦按模式区分，返回空串。
func neighborDatabase(kind dialect.Kind) string {
	switch kind {
	case dialect.PostgreSQL, dialect.OpenGauss:
		return "postgres"
	case dialect.Kingbase:
		return "test"
	case dialect.MySQL:
		return "information_schema"
	}
	return ""
}

// ownSession 返回 conn 所在会话的标识：PostgreSQL 系是会话号，MySQL 是连接号，达梦是会话标识。
func ownSession(t *testing.T, conn *sql.Conn, kind dialect.Kind) string {
	t.Helper()
	switch {
	case isPostgresFamily(kind):
		return liveString(t, conn, "SELECT pg_backend_pid()")
	case kind == dialect.MySQL:
		return liveString(t, conn, "SELECT CONNECTION_ID()")
	case kind == dialect.Dameng:
		return liveString(t, conn, "SELECT SYS_CONTEXT('USERENV', 'SID') FROM DUAL")
	}
	t.Fatalf("%s 上没有会话标识", kind)
	return ""
}

// lockSession 从迁移锁的日志行「已取得迁移锁（…）」里取出持锁会话的标识，取不出时返回空串。
func lockSession(kind dialect.Kind, line string) string {
	pattern := map[dialect.Kind]string{
		dialect.PostgreSQL: `会话号 (\d+)`, dialect.OpenGauss: `会话号 (\d+)`, dialect.Kingbase: `会话号 (\d+)`,
		dialect.MySQL: `连接号 (\d+)`, dialect.Dameng: `会话标识 (\d+)`,
	}[kind]
	found := regexp.MustCompile(pattern).FindStringSubmatch(line)
	if found == nil {
		return ""
	}
	return found[1]
}

// killSession 从 pool 的一条连接上结束标识为 sessionID 的数据库会话。
func killSession(t *testing.T, pool *sql.DB, kind dialect.Kind, sessionID string) {
	t.Helper()
	if !regexp.MustCompile(`^\d+$`).MatchString(sessionID) {
		t.Fatalf("会话标识 %q 不是数字", sessionID)
	}
	conn := liveConn(t, pool)
	switch {
	case isPostgresFamily(kind):
		liveExec(t, conn, "SELECT pg_terminate_backend("+sessionID+")")
	case kind == dialect.MySQL:
		liveExec(t, conn, "KILL "+sessionID)
	case kind == dialect.Dameng:
		liveExec(t, conn, "CALL SP_CLOSE_SESSION("+sessionID+")")
	}
}

// TestLiveLockScope 是迁移锁的作用范围：同一个库（达梦上是同一个模式）上的另一个会话在等待上限到期时
// 得到包装 ErrLockHeld 的错误，错误里带着等待时长与持锁会话；同一实例的另一个库或模式不受影响，立即
// 取到；持锁会话释放之后，等待的会话取到锁。
func TestLiveLockScope(t *testing.T) {
	handle, kind := openLive(t)
	skipSQLite(t, kind, "TestLiveSQLiteLockBetweenProcesses")
	holder := takeLiveLock(t, livePool(t, handle), kind, probeLockSettings(5*time.Second), nil)
	rival := openRival(t, kind)

	started := time.Now()
	_, err := acquireMigrationLock(context.Background(), rival, kind, probeLockSettings(2*time.Second), nopLogf, nil)
	elapsed := time.Since(started)
	if !errors.Is(err, ErrLockHeld) {
		t.Fatalf("同一个库上的第二个会话取锁：报错 = %v, want 包装 ErrLockHeld", err)
	}
	if elapsed < 2*time.Second || elapsed > 10*time.Second {
		t.Errorf("等待上限 2 秒，取锁在 %v 之后返回", elapsed)
	}
	holderHint := map[dialect.Kind]string{
		dialect.PostgreSQL: "pid=", dialect.OpenGauss: "pid=", dialect.Kingbase: "pid=",
		dialect.MySQL: "连接号", dialect.Dameng: "达梦的咨询锁在数据字典里查不到",
	}[kind]
	if !strings.Contains(err.Error(), "已等待 2 秒") || !strings.Contains(err.Error(), holderHint) {
		t.Errorf("ErrLockHeld 的错误里没有等待时长或持锁会话：%v", err)
	}

	var neighbor *sql.DB
	if database := neighborDatabase(kind); database != "" {
		neighbor = livePool(t, openNeighbor(t, kind, database, ""))
	} else {
		neighbor = livePool(t, openNeighbor(t, kind, "", "SYSDBA"))
	}
	started = time.Now()
	other, err := acquireMigrationLock(context.Background(), neighbor, kind, probeLockSettings(5*time.Second), nopLogf, nil)
	if err != nil {
		t.Fatalf("同一实例的另一个库或模式上取锁失败：%v", err)
	}
	if elapsed := time.Since(started); elapsed > time.Second {
		t.Errorf("另一个库或模式上的取锁等了 %v：它受同一个实例上迁移锁的影响", elapsed)
	}
	if err := other.Release(); err != nil {
		t.Errorf("释放另一个库或模式上的迁移锁失败：%v", err)
	}
	if err := holder.Release(); err != nil {
		t.Fatalf("释放迁移锁失败：%v", err)
	}
	lock := takeLiveLock(t, rival, kind, probeLockSettings(5*time.Second), nil)
	if err := lock.Release(); err != nil {
		t.Errorf("释放迁移锁失败：%v", err)
	}
}

// TestLiveLockWaitsUntilReleased 是迁移锁被别的会话持有时一直等待，对方释放之后才取到。
func TestLiveLockWaitsUntilReleased(t *testing.T) {
	handle, kind := openLive(t)
	skipSQLite(t, kind, "TestLiveSQLiteLockBetweenProcesses")
	holder := takeLiveLock(t, livePool(t, handle), kind, probeLockSettings(5*time.Second), nil)
	rival := openRival(t, kind)
	released := make(chan time.Time, 1)
	go func() {
		time.Sleep(1200 * time.Millisecond)
		released <- time.Now()
		if err := holder.Release(); err != nil {
			t.Errorf("释放迁移锁失败：%v", err)
		}
	}()
	started := time.Now()
	lock, err := acquireMigrationLock(context.Background(), rival, kind, probeLockSettings(10*time.Second), nopLogf, nil)
	if err != nil {
		t.Fatalf("等待中的取锁失败：%v", err)
	}
	acquired := time.Now()
	if err := lock.Release(); err != nil {
		t.Errorf("释放迁移锁失败：%v", err)
	}
	// 取到锁的时刻不早于对方开始释放的时刻，也不早于等待的时长。
	if acquired.Before(<-released) {
		t.Errorf("对方释放之前就取到了锁")
	}
	if elapsed := acquired.Sub(started); elapsed < 1200*time.Millisecond {
		t.Errorf("只等了 %v 就取到了锁", elapsed)
	}
}

// TestLiveLockKeepAlive 是持锁期间的保活：保活间隔比空闲超时短的持锁连接不会被数据库结束；没有保活的
// 持锁连接在空闲超时之后被数据库结束，锁随会话释放。达梦没有会话空闲超时，只核对前一半。
func TestLiveLockKeepAlive(t *testing.T) {
	handle, kind := openLive(t)
	skipSQLite(t, kind, "TestLiveSQLiteLockBetweenProcesses")
	pool := livePool(t, handle)

	holder := takeLiveLock(t, pool, kind, probeLockSettings(5*time.Second), nil)
	time.Sleep(7 * time.Second)
	if err := holder.Release(); err != nil {
		t.Fatalf("保活期间持锁连接被结束或者锁丢失：%v", err)
	}
	if kind == dialect.Dameng {
		return
	}

	// 对照：保活间隔比空闲超时长得多，持锁连接在空闲超时之后被数据库结束。
	silent := probeLockSettings(5 * time.Second)
	silent.keepAlive = time.Minute
	holder = takeLiveLock(t, pool, kind, silent, nil)
	time.Sleep(6 * time.Second)
	if err := holder.Release(); !errors.Is(err, ErrLockLost) {
		t.Fatalf("没有保活的持锁连接被结束之后，Release 的错误 = %v, want 包装 ErrLockLost", err)
	}
	// 锁随会话一起释放：另一个会话不必等待就取到锁。
	lock := takeLiveLock(t, openRival(t, kind), kind, probeLockSettings(3*time.Second), nil)
	if err := lock.Release(); err != nil {
		t.Errorf("释放迁移锁失败：%v", err)
	}
}

// TestLiveLockSessionKilled 是持锁会话被数据库结束时保活发现锁丢失：onLost 被调用，Release 返回包装
// ErrLockLost 的错误，另一个会话随后取到锁。
func TestLiveLockSessionKilled(t *testing.T) {
	handle, kind := openLive(t)
	skipSQLite(t, kind, "TestLiveSQLiteLockBetweenProcesses")
	lost := make(chan error, 1)
	holder := takeLiveLock(t, livePool(t, handle), kind, probeLockSettings(5*time.Second), func(err error) { lost <- err })
	rival := openRival(t, kind)
	killSession(t, rival, kind, ownSession(t, holder.conn, kind))
	select {
	case <-lost:
	case <-time.After(6 * time.Second):
		t.Fatalf("持锁会话被结束 %v 之后保活仍然没有发现锁丢失", 6*time.Second)
	}
	if err := holder.Release(); !errors.Is(err, ErrLockLost) {
		t.Fatalf("保活出错之后 Release 的错误 = %v, want 包装 ErrLockLost", err)
	}
	lock := takeLiveLock(t, rival, kind, probeLockSettings(3*time.Second), nil)
	if err := lock.Release(); err != nil {
		t.Errorf("释放迁移锁失败：%v", err)
	}
}

// TestLiveRunWaitsForLock 是执行器取不到迁移锁时的表现：等待上限到期后以包装 ErrLockHeld 的错误结束，
// 不在库里做任何事；持锁的一方释放之后再执行成功。
func TestLiveRunWaitsForLock(t *testing.T) {
	handle, kind := openLive(t)
	skipSQLite(t, kind, "TestLiveSQLiteLockBetweenProcesses")
	holder := takeLiveLock(t, livePool(t, handle), kind, probeLockSettings(5*time.Second), nil)
	target := storetest.Current(t)
	rivalHandle, err := dbstore.Open(kind, target.DSN)
	if err != nil {
		t.Fatalf("打开 %s 库的另一个句柄失败: %v", kind, err)
	}
	t.Cleanup(func() {
		if err := rivalHandle.Close(); err != nil {
			t.Errorf("关闭句柄失败: %v", err)
		}
	})

	opts := liveOptions(rivalHandle)
	opts.LockWait = 2 * time.Second
	started := time.Now()
	err = Run(context.Background(), samplePlan(t), rivalHandle, opts)
	elapsed := time.Since(started)
	if !errors.Is(err, ErrLockHeld) {
		t.Fatalf("取不到迁移锁时报错 = %v, want 包装 ErrLockHeld", err)
	}
	if elapsed < 2*time.Second || elapsed > 10*time.Second {
		t.Errorf("等待上限 2 秒，执行器在 %v 之后返回", elapsed)
	}
	if tables := sampleTables(t, liveConn(t, livePool(t, rivalHandle)), kind); slices.Contains(tables, "schema_migrations") {
		t.Errorf("没有取到迁移锁的执行建了版本表：%v", tables)
	}
	if err := holder.Release(); err != nil {
		t.Fatalf("释放迁移锁失败: %v", err)
	}
	if err := Run(context.Background(), samplePlan(t), rivalHandle, liveOptions(rivalHandle)); err != nil {
		t.Fatalf("持锁的一方释放之后执行迁移失败: %v", err)
	}
}

// awaitLockWaiter 等到有会话在等这个库（达梦上是这个模式）的迁移锁：每 50 毫秒从 observer 上查一次，查到时返回。
// 20 秒之内没有等到时判测试失败。PostgreSQL 系查 pg_locks 里没有获准的这把咨询锁；MySQL 查 processlist 里等用户锁、
// 语句是 GET_LOCK 的线程；达梦查 V$SESSIONS 里正在执行 DBMS_LOCK.REQUEST 的会话。
func awaitLockWaiter(t *testing.T, observer *sql.Conn, kind dialect.Kind) {
	t.Helper()
	var query string
	switch {
	case isPostgresFamily(kind):
		query = fmt.Sprintf("SELECT count(*) FROM pg_locks WHERE locktype = 'advisory' AND classid = %d AND objid = %d AND objsubid = 1 AND NOT granted",
			pgAdvisoryKey>>32, pgAdvisoryKey&0xFFFFFFFF)
	case kind == dialect.MySQL:
		query = "SELECT count(*) FROM information_schema.processlist WHERE db = DATABASE() AND state = 'User lock' AND info LIKE 'SELECT GET_LOCK(%'"
	case kind == dialect.Dameng:
		query = "SELECT count(*) FROM V$SESSIONS WHERE CURR_SCH = SYS_CONTEXT('USERENV', 'CURRENT_SCHEMA') AND STATE = 'ACTIVE' AND SQL_TEXT LIKE 'SELECT DBMS_LOCK.REQUEST(%'"
	}
	deadline := time.Now().Add(20 * time.Second)
	for liveString(t, observer, query) == "0" {
		if time.Now().After(deadline) {
			t.Fatalf("20 秒之内没有会话在等迁移锁")
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// TestLiveRunCancelledWhileWaitingForLock 是调用方在等迁移锁期间结束了这次迁移：调用方取消上下文，或者调用方给定的期限
// 已到。另一个会话持有迁移锁期间，执行器取锁的语句在等待，此时执行器的错误包装上下文的错误（context.Canceled 或
// context.DeadlineExceeded），写明等迁移锁时被取消，不是 ErrLockHeld，也不是 ErrLockLost，后面不附带收尾的报错。执行器
// 没有在库里做任何事，连接池里没有在用的连接；被取消的取锁没有留下迁移锁，另一个会话随后取到它，持锁的一方释放之后
// 再执行迁移成功。
//
// 各库取锁语句被取消后的返回不同：PostgreSQL、openGauss、金仓与 MySQL 上取锁语句随取消返回（MySQL 上留在服务端的
// GET_LOCK 仍在等，随连接的关闭结束）；达梦上 DBMS_LOCK.REQUEST 的等待不随取消中断，持锁的一方释放之后才返回。
func TestLiveRunCancelledWhileWaitingForLock(t *testing.T) {
	for _, end := range callerEnds {
		t.Run(end.name, func(t *testing.T) {
			handle, kind := openLive(t)
			skipSQLite(t, kind, "TestLiveSQLiteLockBetweenProcesses")
			pool := livePool(t, handle)
			holderPool := openRival(t, kind)
			holder := takeLiveLock(t, holderPool, kind, probeLockSettings(time.Minute), nil)
			observer := liveConn(t, holderPool)
			release := func() {
				t.Helper()
				if holder == nil {
					return
				}
				if err := holder.Release(); err != nil {
					t.Fatalf("释放持锁会话的迁移锁失败: %v", err)
				}
				holder = nil
			}
			defer release()

			opts := liveOptions(handle)
			// 等待上限远长于用例的时长：取锁语句只因为调用方结束上下文而返回。
			opts.LockWait = time.Minute
			ctx, endCaller := end.start()
			defer endCaller()
			done := make(chan error, 1)
			go func() { done <- Run(ctx, samplePlan(t), handle, opts) }()
			awaitLockWaiter(t, observer, kind)
			endCaller()
			var err error
			select {
			case err = <-done:
			case <-time.After(5 * time.Second):
				// 达梦上取锁语句不随取消中断：持锁的一方释放之后才返回。
				release()
				err = awaitRun(t, done)
			}
			if !errors.Is(err, end.want) || !strings.Contains(err.Error(), "等迁移锁时"+end.what) {
				t.Fatalf("调用方结束上下文之后执行器的错误 = %v, want 包装 %v 并写明等迁移锁时被取消", err, end.want)
			}
			for _, absent := range []error{ErrLockHeld, ErrLockLost} {
				if errors.Is(err, absent) {
					t.Errorf("调用方结束了这次迁移，执行器的错误却被归成了 %v：%v", absent, err)
				}
			}
			if strings.Contains(err.Error(), "\n") {
				t.Errorf("执行器的错误后面附带了收尾的报错：%v", err)
			}
			if inUse := pool.Stats().InUse; inUse != 0 {
				t.Errorf("迁移结束之后连接池里还有 %d 条在用的连接", inUse)
			}
			if tables := sampleTables(t, observer, kind); slices.Contains(tables, "schema_migrations") {
				t.Errorf("没有取到迁移锁的执行建了版本表：%v", tables)
			}

			release()
			started := time.Now()
			lock := takeLiveLock(t, openRival(t, kind), kind, probeLockSettings(5*time.Second), nil)
			if err := lock.Release(); err != nil {
				t.Errorf("被取消的取锁留下迁移锁之后，另一个会话释放它失败：%v", err)
			}
			if elapsed := time.Since(started); elapsed > 3*time.Second {
				t.Errorf("持锁的一方释放之后，另一个会话等了 %v 才取到迁移锁", elapsed)
			}
			if err := Run(context.Background(), samplePlan(t), handle, liveOptions(handle)); err != nil {
				t.Fatalf("持锁的一方释放之后再执行迁移失败: %v", err)
			}
			if got, want := liveRows(t, liveConn(t, pool), kind), freshRows(kind); !slices.Equal(got, want) {
				t.Errorf("版本行 = %v, want %v", got, want)
			}
		})
	}
}

// blockVersionsTable 让 rival 上的一个会话把版本表锁成排他，返回结束这个锁的函数。PostgreSQL 系与达梦是一个锁表的
// 事务，MySQL 是 LOCK TABLES … WRITE。
func blockVersionsTable(t *testing.T, rival *sql.DB, kind dialect.Kind) (end func()) {
	t.Helper()
	switch {
	case kind == dialect.MySQL:
		conn := liveConn(t, rival)
		liveExec(t, conn, "LOCK TABLES "+MigrationsTable+" WRITE")
		return func() { liveExec(t, conn, "UNLOCK TABLES") }
	case isPostgresFamily(kind):
		tx, err := rival.BeginTx(context.Background(), nil)
		if err != nil {
			t.Fatalf("开启锁住版本表的事务失败: %v", err)
		}
		if _, err := tx.ExecContext(context.Background(), "LOCK TABLE "+MigrationsTable+" IN ACCESS EXCLUSIVE MODE"); err != nil {
			t.Fatalf("锁住版本表失败: %v", err)
		}
		return func() {
			if err := tx.Rollback(); err != nil && !errors.Is(err, sql.ErrTxDone) {
				t.Errorf("结束锁住版本表的事务失败: %v", err)
			}
		}
	}
	tx, err := rival.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatalf("开启锁住版本表的事务失败: %v", err)
	}
	if _, err := tx.ExecContext(context.Background(), "LOCK TABLE "+MigrationsTable+" IN EXCLUSIVE MODE"); err != nil {
		t.Fatalf("锁住版本表失败: %v", err)
	}
	return func() {
		if err := tx.Rollback(); err != nil && !errors.Is(err, sql.ErrTxDone) {
			t.Errorf("结束锁住版本表的事务失败: %v", err)
		}
	}
}

// awaitVersionsReader 等到执行器读版本表的语句开始等版本表上的锁：PostgreSQL 系查 pg_locks 里等 schema_migrations 的
// 会话，MySQL 查 processlist 里等元数据锁的会话，达梦查 V$TRXWAIT 里等待的事务。
func awaitVersionsReader(t *testing.T, observer *sql.Conn, kind dialect.Kind) {
	t.Helper()
	var query string
	switch {
	case isPostgresFamily(kind):
		awaitTableLockWaiter(t, observer, MigrationsTable)
		return
	case kind == dialect.MySQL:
		query = "SELECT count(*) FROM information_schema.processlist WHERE db = DATABASE() AND state = 'Waiting for table metadata lock' AND info LIKE 'SELECT%version%name%checksum%state%FROM%schema_migrations%'"
	case kind == dialect.Dameng:
		query = "SELECT count(*) FROM V$TRXWAIT"
	}
	deadline := time.Now().Add(20 * time.Second)
	for liveString(t, observer, query) == "0" {
		if time.Now().After(deadline) {
			t.Fatalf("20 秒之内没有会话在等版本表上的锁")
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// TestLiveRunCancelledBeforeVersions 是取到迁移锁之后、执行版本之前的一个步骤被调用方取消上下文：另一个会话把版本表锁成
// 排他，执行器读版本表的语句在等锁（确认系统表是否存在，或者读取版本行），调用方取消上下文之后执行器的错误包装
// context.Canceled，写明这个步骤被取消并带出数据库返回的错误，不是 ErrLockLost，也不是 ErrStatementBlocked，后面不附带
// 收尾的报错。库里的版本行没有变化，连接上的设置与迁移之前相同，迁移锁没有被留下，锁解除之后再执行迁移成功。
//
// PostgreSQL、金仓、MySQL 与达梦上先被挡住的是读取版本行的语句，openGauss 上是确认系统表是否存在的查询。达梦上正在执行
// 的语句不随取消中断：这条语句等到锁解除才返回，返回时驱动报告连接不可再用。
func TestLiveRunCancelledBeforeVersions(t *testing.T) {
	handle, kind := openLive(t)
	skipSQLite(t, kind, "TestLiveSQLiteLockBetweenProcesses")
	pool := livePool(t, handle)
	pool.SetMaxOpenConns(2)
	if err := Run(context.Background(), samplePlan(t), handle, liveOptions(handle)); err != nil {
		t.Fatalf("准备一个已经迁移过的库失败: %v", err)
	}
	before := pooledSettings(t, pool, kind)
	rival := openRival(t, kind)
	observer := liveConn(t, rival)
	endBlock := blockVersionsTable(t, rival, kind)
	defer endBlock()

	addColumn := GoVersion{Track: TrackMain, Number: 3, Name: "add_column", Kind: KindSchemaGo, RollbackSafe: RollbackSafeYes,
		Run: func(c Context) error {
			return c.DB().Exec("ALTER TABLE ? ADD ? INT", clause.Table{Name: "sample_tokens"}, clause.Column{Name: "cancelled_col"}).Error
		}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	opts := liveOptions(handle)
	opts.Tracks, opts.StatementWait = []Track{TrackMain}, 20*time.Second
	done := make(chan error, 1)
	go func() { done <- Run(ctx, samplePlan(t, addColumn), handle, opts) }()
	awaitVersionsReader(t, observer, kind)
	cancel()
	var err error
	returned := true
	select {
	case err = <-done:
	case <-time.After(5 * time.Second):
		returned = false
		endBlock()
		err = awaitRun(t, done)
	}
	// 版本表上的锁解除之前，别的会话读不到版本行。
	endBlock()
	if kind != dialect.Dameng && !returned {
		t.Errorf("调用方取消上下文之后，执行器在 5 秒之内没有返回：%v", err)
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("读版本表的语句等锁期间调用方取消上下文，执行器的错误 = %v, want 包装 context.Canceled", err)
	}
	steps := []string{"确认系统表 " + MigrationsTable + " 是否存在时这次迁移被调用方取消", "读取轨道 " + string(TrackMain) + " 的版本行时这次迁移被调用方取消"}
	if !strings.Contains(err.Error(), steps[0]) && !strings.Contains(err.Error(), steps[1]) {
		t.Fatalf("读版本表的语句等锁期间调用方取消上下文，执行器的错误 = %v, want 写明被取消的步骤（%q 之一）", err, steps)
	}
	for _, absent := range []error{ErrLockLost, ErrStatementBlocked, ErrLockHeld} {
		if errors.Is(err, absent) {
			t.Errorf("调用方取消了这次迁移，执行器的错误却被归成了 %v：%v", absent, err)
		}
	}
	if strings.Contains(err.Error(), "\n") {
		t.Errorf("执行器的错误后面附带了收尾的报错：%v", err)
	}
	if got, want := liveRows(t, observer, kind), freshRows(kind); !slices.Equal(got, want) {
		t.Errorf("版本行 = %v, want %v", got, want)
	}
	if after := pooledSettings(t, pool, kind); !slices.Equal(before, after) {
		t.Errorf("迁移结束之后连接上的设置与迁移之前不同：迁移前 %q，迁移后 %q", before, after)
	}
	if lock := takeLiveLock(t, openRival(t, kind), kind, probeLockSettings(5*time.Second), nil); lock.Release() != nil {
		t.Errorf("迁移结束之后迁移锁仍然被持有，或者释放它失败")
	}
	if err := Run(context.Background(), samplePlan(t, addColumn), handle, opts); err != nil {
		t.Fatalf("锁解除之后执行迁移失败: %v", err)
	}
	if got, want := liveRows(t, observer, kind), append(slices.Clone(freshRows(kind)), "main:3:add_column:1"); !slices.Equal(got, want) {
		t.Errorf("版本行 = %v, want %v", got, want)
	}
}

// TestLiveRunCancelledDuringGuardQuery 是执行版本时求值守卫的查询被挡住期间调用方结束了这次迁移（取消上下文，或者调用方
// 给定的期限已到）。openGauss 的 information_schema.tables 视图读取表的大小与自增值，这些函数要打开表：另一个会话的事务以
// ACCESS EXCLUSIVE 锁住这张表时，hasTable 守卫的查询跟着等锁（PostgreSQL 与金仓上同一个查询不等锁，被挡住的是语句本身）。
// 此时调用方结束这次迁移，执行器的错误包装上下文的错误，写明正在执行的语句与求值守卫失败时数据库返回的错误，不是
// ErrLockLost，也不是 ErrStatementBlocked，后面不附带收尾的报错。被中断的版本没有版本行、没有改动结构，连接上的设置与
// 迁移之前相同，连接池里没有在用的连接，迁移锁没有被留下；锁解除之后再执行迁移成功。
func TestLiveRunCancelledDuringGuardQuery(t *testing.T) {
	for _, end := range callerEnds {
		t.Run(end.name, func(t *testing.T) {
			handle, kind := openLive(t)
			if kind != dialect.OpenGauss {
				t.Skip("只有 openGauss 上 hasTable 守卫的查询等表上的锁，这个用例只在 openGauss 上执行")
			}
			pool := livePool(t, handle)
			pool.SetMaxOpenConns(2)
			const table = "sample_guarded_table"
			initPath := scriptPath("postgres", TrackMain, 1, "init")
			// plan 给出一个计划：版本 1 建出示例表；version2 非空时还有内容为它的版本 2。
			plan := func(version2 string) *Plan {
				t.Helper()
				files := fstest.MapFS{initPath: &fstest.MapFile{Data: []byte(script("true", "CREATE TABLE "+table+" (id INTEGER PRIMARY KEY)"))}}
				if version2 != "" {
					files[scriptPath("postgres", TrackMain, 2, "change")] = &fstest.MapFile{Data: []byte(script("true", version2))}
				}
				plan, err := NewPlan(files, nil)
				if err != nil {
					t.Fatalf("构造计划失败: %v", err)
				}
				return plan
			}
			// 版本 2 只有一条语句，它处在 hasTable 与 hasColumn 两个守卫之内；先求值的 hasTable 查询被表上的锁挡住。
			change := "{{- if hasTable \"" + table + "\"}}{{- if not (hasColumn \"" + table + "\" \"added_col\")}}\nALTER TABLE " + table + " ADD COLUMN added_col INTEGER\n{{- end }}{{- end }}"
			opts := liveOptions(handle)
			opts.Tracks, opts.StatementWait = []Track{TrackMain}, 30*time.Second
			if err := Run(context.Background(), plan(""), handle, opts); err != nil {
				t.Fatalf("准备一个已经执行过版本 1 的库失败: %v", err)
			}
			before := pooledSettings(t, pool, kind)

			rival := openRival(t, kind)
			observer := liveConn(t, rival)
			versions := func() []string {
				return liveStrings(t, observer, "SELECT version FROM "+MigrationsTable+" WHERE track = 'main' ORDER BY version")
			}
			addedColumns := func() string {
				return liveString(t, observer, "SELECT count(*) FROM information_schema.columns WHERE table_schema = current_schema() AND table_name = $1 AND column_name = 'added_col'", table)
			}
			tx, err := rival.BeginTx(context.Background(), nil)
			if err != nil {
				t.Fatalf("开启锁住示例表的事务失败: %v", err)
			}
			defer func() { _ = tx.Rollback() }()
			if _, err := tx.ExecContext(context.Background(), "LOCK TABLE "+table+" IN ACCESS EXCLUSIVE MODE"); err != nil {
				t.Fatalf("锁住示例表失败: %v", err)
			}

			ctx, endCaller := end.start()
			defer endCaller()
			done := make(chan error, 1)
			go func() { done <- Run(ctx, plan(change), handle, opts) }()
			awaitTableLockWaiter(t, observer, table)
			endCaller()
			var runErr error
			select {
			case runErr = <-done:
			case <-time.After(5 * time.Second):
				t.Fatalf("调用方结束了这次迁移，执行器 5 秒之内没有返回")
			}
			_ = tx.Rollback()
			if !errors.Is(runErr, end.want) || !strings.Contains(runErr.Error(), "执行main 轨道的版本 2（change）的第 1 条语句时"+end.what) {
				t.Fatalf("守卫查询等锁期间调用方结束了这次迁移，执行器的错误 = %v, want 包装 %v 并写明被取消的语句", runErr, end.want)
			}
			for _, note := range []string{"数据库返回的错误：", "第 1 个语句块求值失败", "error calling hasTable"} {
				if !strings.Contains(runErr.Error(), note) {
					t.Errorf("执行器的错误里没有 %q：%v", note, runErr)
				}
			}
			for _, absent := range []error{ErrLockLost, ErrStatementBlocked, ErrLockHeld} {
				if errors.Is(runErr, absent) {
					t.Errorf("调用方结束了这次迁移，执行器的错误却被归成了 %v：%v", absent, runErr)
				}
			}
			if strings.Contains(runErr.Error(), "\n") {
				t.Errorf("执行器的错误后面附带了收尾的报错：%v", runErr)
			}
			if got, want := versions(), []string{"1"}; !slices.Equal(got, want) {
				t.Errorf("被中断的版本留下了版本行：版本行 = %v, want %v", got, want)
			}
			if got := addedColumns(); got != "0" {
				t.Errorf("被中断的版本留下了结构改动：示例表上 added_col 列的个数 = %s, want 0", got)
			}
			if after := pooledSettings(t, pool, kind); !slices.Equal(before, after) {
				t.Errorf("迁移结束之后连接上的设置与迁移之前不同：迁移前 %q，迁移后 %q", before, after)
			}
			if inUse := pool.Stats().InUse; inUse != 0 {
				t.Errorf("迁移结束之后连接池里还有 %d 条在用的连接", inUse)
			}
			if lock := takeLiveLock(t, openRival(t, kind), kind, probeLockSettings(5*time.Second), nil); lock.Release() != nil {
				t.Errorf("迁移结束之后迁移锁仍然被持有，或者释放它失败")
			}
			if err := Run(context.Background(), plan(change), handle, opts); err != nil {
				t.Fatalf("锁解除之后执行迁移失败: %v", err)
			}
			if got, want := versions(), []string{"1", "2"}; !slices.Equal(got, want) {
				t.Errorf("版本行 = %v, want %v", got, want)
			}
			if got := addedColumns(); got != "1" {
				t.Errorf("锁解除之后执行的迁移没有加上列：示例表上 added_col 列的个数 = %s, want 1", got)
			}
		})
	}
}

// killLockDuringRun 在 handle 上后台执行 plan，等执行器取到迁移锁、被打断的版本发出 started 信号之后，从 rival 上
// 结束持锁会话。opts 是这次执行的参数。返回的通道给出执行器的错误。
func killLockDuringRun(t *testing.T, handle *dbstore.Handle, kind dialect.Kind, rival *sql.DB, plan *Plan, opts Options, started <-chan struct{}) <-chan error {
	t.Helper()
	locked := make(chan string, 1)
	logf := opts.Logf
	opts.Logf = func(format string, args ...any) {
		line := fmt.Sprintf(format, args...)
		if logf != nil {
			logf(format, args...)
		}
		if strings.HasPrefix(line, "已取得迁移锁") {
			locked <- lockSession(kind, line)
		}
	}
	done := make(chan error, 1)
	go func() { done <- Run(context.Background(), plan, handle, opts) }()
	var sessionID string
	select {
	case sessionID = <-locked:
	case <-time.After(20 * time.Second):
		t.Fatalf("执行器没有取到迁移锁")
	}
	if sessionID == "" {
		t.Fatalf("日志里没有持锁会话的标识")
	}
	// 等被打断的版本开始执行：保活发现锁丢失时，执行器取消的必须是正在执行的版本。
	select {
	case <-started:
	case <-time.After(30 * time.Second):
		t.Fatalf("被打断的版本没有开始执行")
	}
	killSession(t, rival, kind, sessionID)
	return done
}

// awaitRun 等待执行器结束并返回它的错误；超过 40 秒还没有结束时判测试失败。
func awaitRun(t *testing.T, done <-chan error) error {
	t.Helper()
	select {
	case err := <-done:
		return err
	case <-time.After(40 * time.Second):
		t.Fatalf("执行器在 40 秒之内没有返回")
		return nil
	}
}

// assertLockLost 核对迁移因为锁丢失而中止时执行器的错误：包装 ErrLockLost，后面不附带收尾的报错。
func assertLockLost(t *testing.T, err error) {
	t.Helper()
	if !errors.Is(err, ErrLockLost) {
		t.Fatalf("持锁会话被结束之后执行器的错误 = %v, want 包装 ErrLockLost", err)
	}
	for _, line := range strings.Split(err.Error(), "\n") {
		if !strings.Contains(line, ErrLockLost.Error()) {
			t.Errorf("ErrLockLost 的错误后面附带了收尾的报错：%v", err)
		}
	}
}

// TestLiveRunAbortsWhenLockLost 是迁移进行期间持锁会话被数据库结束：保活发现锁丢失，执行器取消正在执行的
// 版本并返回包装 ErrLockLost 的错误，被打断的版本没有版本行，后面的日志库轨道没有开始。被打断的版本开始执行
// 之后才结束持锁会话，分两种版本各验证一次：提交单元之外逐条执行的语句，以及单事务的数据版本里正在执行的
// 一条语句。后者的事务随取消回滚：它写入的行不留下，执行迁移语句的连接上的设置在收尾时复原。
func TestLiveRunAbortsWhenLockLost(t *testing.T) {
	t.Run("提交单元之外的语句", func(t *testing.T) {
		handle, kind := openLive(t)
		skipSQLite(t, kind, "TestLiveSQLiteLockBetweenProcesses")
		rival := openRival(t, kind)
		aborted := make(chan struct{}, 1)
		// started 在版本 3 的第一条语句执行之后收到信号。
		started := make(chan struct{}, 1)
		slow := GoVersion{Track: TrackMain, Number: 3, Name: "slow", Kind: KindSchemaGo, RollbackSafe: RollbackSafeYes,
			Run: func(c Context) error {
				// 一直发语句，直到执行器取消这个版本的上下文。
				deadline := time.Now().Add(30 * time.Second)
				for time.Now().Before(deadline) {
					var one int
					if err := c.DB().Raw("SELECT 1").Scan(&one).Error; err != nil {
						aborted <- struct{}{}
						return err
					}
					select {
					case started <- struct{}{}:
					default:
					}
					time.Sleep(20 * time.Millisecond)
				}
				return errors.New("等不到执行器取消这个版本")
			}}
		opts := liveOptions(handle)
		opts.keepAlive = time.Second
		assertLockLost(t, awaitRun(t, killLockDuringRun(t, handle, kind, rival, samplePlan(t, slow), opts, started)))
		select {
		case <-aborted:
		default:
			t.Errorf("正在执行的版本没有被取消")
		}
		// 主库轨道的版本 1、版本 2 已经完成；被打断的版本 3 没有版本行，后面的日志库轨道没有开始。
		assertInterrupted(t, handle, kind, freshRows(kind)[1:])
	})

	t.Run("事务里正在执行的语句", func(t *testing.T) {
		handle, kind := openLive(t)
		skipSQLite(t, kind, "TestLiveSQLiteLockBetweenProcesses")
		pool := livePool(t, handle)
		pool.SetMaxOpenConns(2)
		seed := GoVersion{Track: TrackMain, Number: 3, Name: "seed", Kind: KindDataBatch, RollbackSafe: RollbackSafeYes,
			Run: func(c Context) error {
				return c.DB().Exec("INSERT INTO ? (?, ?) VALUES (1, 'k')", clause.Table{Name: "sample_tokens"}, clause.Column{Name: "id"}, clause.Column{Name: "key"}).Error
			}}
		if err := Run(context.Background(), samplePlan(t, seed), handle, liveOptions(handle)); err != nil {
			t.Fatalf("准备一个有一行数据的库失败: %v", err)
		}
		before := pooledSettings(t, pool, kind)

		// 挡住迁移语句的会话：一个改了这一行、还没有提交的事务，它持有这一行的行锁。
		rival := openRival(t, kind)
		blocker, err := rival.BeginTx(context.Background(), nil)
		if err != nil {
			t.Fatalf("开启事务失败: %v", err)
		}
		defer func() { _ = blocker.Rollback() }()
		if _, err := blocker.ExecContext(context.Background(), "UPDATE sample_tokens SET name = 'blocker' WHERE id = 1"); err != nil {
			t.Fatalf("改这一行失败: %v", err)
		}

		entered := make(chan struct{}, 1)
		aborted := make(chan struct{}, 1)
		slow := GoVersion{Track: TrackMain, Number: 4, Name: "slow", Kind: KindDataTx, RollbackSafe: RollbackSafeYes,
			Run: func(c Context) error {
				// 这个版本的事务里先写入一行，再执行一条被挡住的语句：事务回滚时这一行也不留下。
				if err := c.DB().Exec("INSERT INTO ? (?, ?) VALUES (2, 'k')", clause.Table{Name: "sample_tokens"}, clause.Column{Name: "id"}, clause.Column{Name: "key"}).Error; err != nil {
					return err
				}
				entered <- struct{}{}
				if err := c.DB().Exec("UPDATE ? SET ? = 'migrated' WHERE ? = 1", clause.Table{Name: "sample_tokens"}, clause.Column{Name: "name"}, clause.Column{Name: "id"}).Error; err != nil {
					aborted <- struct{}{}
					return err
				}
				return nil
			}}
		opts := liveOptions(handle)
		opts.keepAlive = time.Second
		done := killLockDuringRun(t, handle, kind, rival, samplePlan(t, seed, slow), opts, entered)
		select {
		case <-aborted:
		case <-time.After(5 * time.Second):
			// 正在执行的语句不随取消停止的数据库上（达梦），被挡住的语句要等挡住它的事务结束才返回。
			_ = blocker.Rollback()
		}
		assertLockLost(t, awaitRun(t, done))
		if err := blocker.Rollback(); err != nil && !errors.Is(err, sql.ErrTxDone) {
			t.Fatalf("结束挡住迁移语句的事务失败: %v", err)
		}
		// 执行迁移语句的连接回到了连接池，上面的设置与迁移之前相同。
		if after := pooledSettings(t, pool, kind); !slices.Equal(before, after) {
			t.Errorf("迁移被打断之后连接上的设置没有复原：迁移前 %q，迁移后 %q", before, after)
		}
		assertInterrupted(t, handle, kind, append(freshRows(kind), "main:3:seed:1"))
		// 这个版本的事务已经回滚：它写入的行与它对已有行的改动都不留下。
		conn := liveConn(t, pool)
		if got, want := liveTokenIDs(t, conn), []string{"1"}; !slices.Equal(got, want) {
			t.Errorf("被打断的版本事务里写入的行留了下来：sample_tokens 的行 = %v, want %v", got, want)
		}
		if got := liveString(t, conn, "SELECT COALESCE(name, '') FROM sample_tokens WHERE id = 1"); got != "" {
			t.Errorf("被打断的版本事务对已有行的改动留了下来：sample_tokens 里 id 为 1 的行 name = %q, want 空串", got)
		}
	})
}

// assertInterrupted 核对被打断的迁移留下的版本行与 want 相同，并且执行迁移语句的连接已经回到了连接池。
func assertInterrupted(t *testing.T, handle *dbstore.Handle, kind dialect.Kind, want []string) {
	t.Helper()
	pool := livePool(t, handle)
	if inUse := pool.Stats().InUse; inUse != 0 {
		t.Errorf("迁移结束之后连接池里还有 %d 条在用的连接", inUse)
	}
	if got := liveRows(t, liveConn(t, pool), kind); !slices.Equal(got, want) {
		t.Errorf("版本行 = %v, want %v", got, want)
	}
}

// sessionSettings 返回一条连接上与迁移有关的会话级设置，用来比较迁移前后连接上的设置。
func sessionSettings(t *testing.T, conn *sql.Conn, kind dialect.Kind) string {
	t.Helper()
	switch {
	case isPostgresFamily(kind):
		parts := []string{
			liveString(t, conn, "SHOW statement_timeout"),
			liveString(t, conn, "SHOW application_name"),
		}
		if kind != dialect.OpenGauss {
			// openGauss 没有 lock_timeout。
			parts = append(parts, liveString(t, conn, "SHOW lock_timeout"))
		}
		switch kind {
		case dialect.PostgreSQL:
			parts = append(parts, liveString(t, conn, "SHOW idle_session_timeout"))
		case dialect.OpenGauss:
			parts = append(parts, liveString(t, conn, "SHOW session_timeout"))
		case dialect.Kingbase:
			parts = append(parts, liveString(t, conn, "SHOW client_idle_timeout"))
		}
		return strings.Join(parts, ",")
	case kind == dialect.MySQL:
		return liveString(t, conn, "SELECT concat(@@session.lock_wait_timeout, ',', @@session.innodb_lock_wait_timeout, ',', @@session.wait_timeout, ',', @@session.sql_mode)")
	case kind == dialect.Dameng:
		return liveString(t, conn, "SELECT SF_GET_SESSION_PARA_VALUE('DDL_WAIT_TIME') FROM DUAL") + "," +
			liveString(t, conn, "SELECT SF_GET_SESSION_PARA_VALUE('ALTER_TABLE_OPT') FROM DUAL")
	case kind == dialect.SQLite:
		return liveString(t, conn, "PRAGMA busy_timeout")
	}
	t.Fatalf("没有 %s 上的会话设置查询", kind)
	return ""
}

// pooledSettings 同时取出 pool 里的两条连接，返回它们各自的会话设置（排序之后）。
func pooledSettings(t *testing.T, pool *sql.DB, kind dialect.Kind) []string {
	t.Helper()
	first, second := liveConn(t, pool), liveConn(t, pool)
	settings := []string{sessionSettings(t, first, kind), sessionSettings(t, second, kind)}
	slices.Sort(settings)
	_ = first.Close()
	_ = second.Close()
	return settings
}

// TestLiveSettingsRestoredAfterRun 是执行器在连接上设置的会话级参数在迁移结束后全部复原：一次迁移用到
// 两条连接（取迁移锁的连接与执行迁移语句的连接），迁移前后它们上面的设置相同（MySQL 上包括会话的 sql_mode）。
func TestLiveSettingsRestoredAfterRun(t *testing.T) {
	handle, kind := openLive(t)
	pool := livePool(t, handle)
	pool.SetMaxOpenConns(2)
	before := pooledSettings(t, pool, kind)
	if err := Run(context.Background(), samplePlan(t), handle, liveOptions(handle)); err != nil {
		t.Fatalf("执行迁移失败: %v", err)
	}
	after := pooledSettings(t, pool, kind)
	if !slices.Equal(before, after) {
		t.Errorf("迁移之后连接上的设置没有复原：迁移前 %q，迁移后 %q", before, after)
	}
}

// pooledSQLModes 同时取出 pool 里的两条连接，返回它们各自的会话级 sql_mode（排序之后）。
func pooledSQLModes(t *testing.T, pool *sql.DB) []string {
	t.Helper()
	first, second := liveConn(t, pool), liveConn(t, pool)
	defer first.Close()
	defer second.Close()
	modes := []string{liveString(t, first, mysqlReadSQLMode), liveString(t, second, mysqlReadSQLMode)}
	slices.Sort(modes)
	return modes
}

// setPooledSQLModes 把 pool 里的两条连接的会话级 sql_mode 都设成 sqlMode。
func setPooledSQLModes(t *testing.T, pool *sql.DB, sqlMode string) {
	t.Helper()
	first, second := liveConn(t, pool), liveConn(t, pool)
	defer first.Close()
	defer second.Close()
	for _, conn := range []*sql.Conn{first, second} {
		liveExec(t, conn, mysqlRestoreSQLMode(sqlMode))
	}
}

// liveWarnings 给出 conn 上最近一条语句产生的警告，每一条写成 "级别 代码 文本"。
func liveWarnings(t *testing.T, conn *sql.Conn) []string {
	t.Helper()
	rows, err := conn.QueryContext(context.Background(), "SHOW WARNINGS")
	if err != nil {
		t.Fatalf("读取警告失败: %v", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var level, message string
		var code int
		if err := rows.Scan(&level, &code, &message); err != nil {
			t.Fatalf("读取警告失败: %v", err)
		}
		out = append(out, fmt.Sprintf("%s %d %s", level, code, message))
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("读取警告失败: %v", err)
	}
	return out
}

// checkStrictSQLMode 核对迁移期间读出的 sql_mode：含 STRICT_TRANS_TABLES，起始取值 original 的各项仍在，没有重复，
// 除 STRICT_TRANS_TABLES 之外没有多出的项。不断言取值的字符串形式：服务器读回时按固定的次序排列各项。
func checkStrictSQLMode(t *testing.T, during, original string) {
	t.Helper()
	seen, want := map[string]bool{}, map[string]bool{}
	for _, mode := range strings.Split(during, ",") {
		if mode == "" {
			continue
		}
		if seen[mode] {
			t.Errorf("迁移期间的 sql_mode %q 里 %s 出现了两次", during, mode)
		}
		seen[mode] = true
	}
	for _, mode := range strings.Split(original, ",") {
		if mode != "" {
			want[mode] = true
		}
	}
	want["STRICT_TRANS_TABLES"] = true
	for mode := range want {
		if !seen[mode] {
			t.Errorf("迁移期间的 sql_mode %q 缺少 %s（迁移之前是 %q）", during, mode, original)
		}
	}
	for mode := range seen {
		if !want[mode] {
			t.Errorf("迁移期间的 sql_mode %q 多出了 %s（迁移之前是 %q）", during, mode, original)
		}
	}
}

// TestLiveMySQLSessionSQLMode 是 MySQL 上执行迁移语句的连接的 sql_mode：取到迁移锁之后、执行第一条迁移语句之前，
// 这条连接的 sql_mode 含 STRICT_TRANS_TABLES，原有各项仍在、没有重复；全部脚本执行期间保持不变（日志库轨道的一个
// 结构脚本版本前后各读一次）；迁移成功或失败之后，连接池里两条连接的 sql_mode 都恢复成迁移之前读出的取值。起始取值
// 分别取含严格模式的、不含严格模式的与空串三种。起始取值含 NO_ZERO_DATE 等三个旧模式之一而不含严格模式时，把它写回
// 会话的恢复语句带着警告 3135 执行，迁移照样成功：执行器只以语句是否报错判断成败。
func TestLiveMySQLSessionSQLMode(t *testing.T) {
	for _, c := range []struct {
		name, start string
		// restoreWarns 为 true 的起始取值上核对用例前提：把 sql_mode 设回这个取值的语句带着一条警告 3135 执行。
		restoreWarns bool
	}{
		{"含严格模式的取值", "STRICT_TRANS_TABLES,NO_ENGINE_SUBSTITUTION", false},
		{"不含严格模式的取值", "ONLY_FULL_GROUP_BY,NO_ZERO_IN_DATE", true},
		{"空串", "", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			handle, kind := openLive(t)
			if kind != dialect.MySQL {
				t.Skipf("迁移连接上设置严格模式的是 MySQL，当前是 %s", kind)
			}
			pool := livePool(t, handle)
			pool.SetMaxOpenConns(2)
			// 用例前提：恢复 sql_mode 的语句可以带着警告执行。起始取值含 NO_ZERO_DATE、NO_ZERO_IN_DATE、
			// ERROR_FOR_DIVISION_BY_ZERO 之一而不含严格模式时（这三个模式应当与严格模式一起使用），把它写回会话的语句
			// 有一条警告 3135。核对用的连接取自另一个句柄：连接池的两条连接留给执行器。
			if c.restoreWarns {
				verify := liveConn(t, openRival(t, kind))
				liveExec(t, verify, mysqlRestoreSQLMode(c.start))
				if got := liveWarnings(t, verify); len(got) != 1 || !strings.HasPrefix(got[0], "Warning 3135 ") {
					t.Fatalf("用例前提：把 sql_mode 设成 %q 时服务器的警告 = %q, want 一条 3135", c.start, got)
				}
			}
			setPooledSQLModes(t, pool, c.start)
			before := pooledSQLModes(t, pool)
			if len(before) != 2 || before[0] != before[1] {
				t.Fatalf("迁移之前连接池里两条连接的 sql_mode = %q, want 相同", before)
			}

			// probe 读出执行迁移语句的连接上的 sql_mode；beforeScript 与 afterScript 是日志库轨道版本 2 的结构脚本前后的
			// 两个探针。主库轨道与日志库轨道同库，日志库轨道的版本排在主库轨道的版本之后，所以 beforeScript 放在主库轨道上。
			probe := func(track Track, number int, into *string) GoVersion {
				return GoVersion{Track: track, Number: number, Name: "probe", Kind: KindDataTx, RollbackSafe: RollbackSafeYes, Run: func(c Context) error {
					return c.DB().Raw(mysqlReadSQLMode).Scan(into).Error
				}}
			}
			var beforeScript, afterScript string
			// change 给日志表加上一列再删掉它：两条语句各处在守卫之内，声明为 rollback_safe false。
			const change = "-- @rollback_safe false\n" +
				"-- @statement\n{{- if not (hasColumn \"sample_logs\" \"note\")}}\nALTER TABLE sample_logs ADD COLUMN note varchar(16)\n{{- end }}\n" +
				"-- @statement\n{{- if hasColumn \"sample_logs\" \"note\"}}\nALTER TABLE sample_logs DROP COLUMN note\n{{- end }}\n"
			// 这个脚本放在日志库轨道的版本 2 上，四个脚本目录各放一份（PostgreSQL 系三个数据库共用 postgres 目录的那一份）；
			// 主库轨道只留版本 1 的脚本，两个探针才能排在它的前后。
			files := map[string]string{}
			for _, dir := range []string{"mysql", "postgres", "sqlite", "dameng"} {
				files[dir+"/log/0002_change.sql"] = change
			}
			scripts, ok := sampleScriptsWith(t, files).(fstest.MapFS)
			if !ok {
				t.Fatalf("示例脚本的文件系统不是内存文件系统")
			}
			for name := range scripts {
				if path.Base(name) == "0002_sample_guarded.sql" {
					delete(scripts, name)
				}
			}
			plan, err := NewPlan(scripts, []GoVersion{probe(TrackMain, 2, &beforeScript), probe(TrackLog, 3, &afterScript)})
			if err != nil {
				t.Fatalf("构造计划失败: %v", err)
			}
			if err := Run(context.Background(), plan, handle, liveOptions(handle)); err != nil {
				t.Fatalf("执行迁移失败: %v", err)
			}
			for _, during := range []string{beforeScript, afterScript} {
				checkStrictSQLMode(t, during, before[0])
			}
			if beforeScript != afterScript {
				t.Errorf("结构脚本版本前后的 sql_mode 不同：之前 %q，之后 %q", beforeScript, afterScript)
			}
			if got := pooledSQLModes(t, pool); !slices.Equal(got, before) {
				t.Errorf("迁移之后连接上的 sql_mode = %q, want %q", got, before)
			}

			// 迁移中途失败之后同样恢复。
			boom := errors.New("模拟的迁移失败")
			var duringFailure string
			failing := GoVersion{Track: TrackMain, Number: 3, Name: "failing", Kind: KindDataTx, RollbackSafe: RollbackSafeYes, Run: func(c Context) error {
				if err := c.DB().Raw(mysqlReadSQLMode).Scan(&duringFailure).Error; err != nil {
					return err
				}
				return boom
			}}
			failingPlan, err := NewPlan(scripts, []GoVersion{probe(TrackMain, 2, &beforeScript), probe(TrackLog, 3, &afterScript), failing})
			if err != nil {
				t.Fatalf("构造计划失败: %v", err)
			}
			if err := Run(context.Background(), failingPlan, handle, liveOptions(handle)); !errors.Is(err, boom) {
				t.Fatalf("让迁移中途失败：报错 = %v, want 包装注入的错误", err)
			}
			checkStrictSQLMode(t, duringFailure, before[0])
			if got := pooledSQLModes(t, pool); !slices.Equal(got, before) {
				t.Errorf("迁移失败之后连接上的 sql_mode = %q, want %q", got, before)
			}
		})
	}
}

// TestLiveStatementBlocked 是迁移语句被别的会话挡住时的表现：迁移语句在语句等锁上限到期时以包装
// ErrStatementBlocked 的错误结束，这个版本没有版本行、没有留下结构改动；挡住它的会话仍在时，同一张表上
// 排在后面的读取在上限到期之后恢复。达梦上读取不排在 DDL 后面。
func TestLiveStatementBlocked(t *testing.T) {
	handle, kind := openLive(t)
	skipSQLite(t, kind, "TestLiveSQLiteLockBetweenProcesses")
	if err := Run(context.Background(), samplePlan(t), handle, liveOptions(handle)); err != nil {
		t.Fatalf("准备一个已经迁移过的库失败: %v", err)
	}
	rival := openRival(t, kind)
	blocker := liveConn(t, rival)
	addColumn := GoVersion{Track: TrackMain, Number: 3, Name: "add_column", Kind: KindSchemaGo, RollbackSafe: RollbackSafeYes,
		Run: func(c Context) error {
			return c.DB().Exec("ALTER TABLE ? ADD ? INT", clause.Table{Name: "sample_tokens"}, clause.Column{Name: "blocked_col"}).Error
		}}

	// 挡住迁移语句的会话：一个没有结束的事务，在表上持有与 ALTER TABLE 冲突的锁。
	var unblock func()
	if kind == dialect.MySQL {
		// LOCK TABLES 会挡住一切读取，所以用事务里的 FOR UPDATE：它持有表的元数据共享锁，不挡普通读取。
		tx, err := blocker.BeginTx(context.Background(), nil)
		if err != nil {
			t.Fatalf("开启事务失败: %v", err)
		}
		if _, err := tx.ExecContext(context.Background(), "SELECT count(*) FROM sample_tokens FOR UPDATE"); err != nil {
			t.Fatalf("加锁失败: %v", err)
		}
		unblock = func() { _ = tx.Rollback() }
	} else if kind == dialect.Dameng {
		tx, err := blocker.BeginTx(context.Background(), nil)
		if err != nil {
			t.Fatalf("开启事务失败: %v", err)
		}
		if _, err := tx.ExecContext(context.Background(), "INSERT INTO sample_tokens (id, \"key\") VALUES (1, 'k')"); err != nil {
			t.Fatalf("写入失败: %v", err)
		}
		unblock = func() { _ = tx.Rollback() }
	} else {
		tx, err := blocker.BeginTx(context.Background(), nil)
		if err != nil {
			t.Fatalf("开启事务失败: %v", err)
		}
		if _, err := tx.ExecContext(context.Background(), "SELECT count(*) FROM sample_tokens"); err != nil {
			t.Fatalf("读取失败: %v", err)
		}
		unblock = func() { _ = tx.Rollback() }
	}
	defer unblock()

	opts := liveOptions(handle)
	opts.Tracks, opts.LockWait, opts.StatementWait = []Track{TrackMain}, 20*time.Second, 2*time.Second
	done := make(chan error, 1)
	go func() { done <- Run(context.Background(), samplePlan(t, addColumn), handle, opts) }()
	// 让迁移语句先进入等锁，再从另一个会话读同一张表。
	time.Sleep(700 * time.Millisecond)
	read := make(chan error, 1)
	go func() {
		conn, err := rival.Conn(context.Background())
		if err != nil {
			read <- err
			return
		}
		defer conn.Close()
		var count int64
		read <- conn.QueryRowContext(context.Background(), "SELECT count(*) FROM sample_tokens").Scan(&count)
	}()
	select {
	case err := <-done:
		if !errors.Is(err, ErrStatementBlocked) {
			t.Fatalf("迁移语句被挡住时报错 = %v, want 包装 ErrStatementBlocked", err)
		}
		if !strings.Contains(err.Error(), "main 轨道的版本 3（add_column）") || !strings.Contains(err.Error(), "2s") {
			t.Errorf("ErrStatementBlocked 的错误里没有版本或等锁上限：%v", err)
		}
		if isPostgresFamily(kind) {
			// PostgreSQL 系的错误里带着挡住这条语句的会话：就是上面开着事务的那条连接。
			if want := "挡住它的会话：pid=" + ownSession(t, blocker, kind) + " "; !strings.Contains(err.Error(), want) {
				t.Errorf("ErrStatementBlocked 的错误里没有挡住语句的会话 %q：%v", want, err)
			}
		}
	case <-time.After(60 * time.Second):
		t.Fatalf("迁移语句被挡住之后执行器没有在等锁上限到期时返回")
	}
	if err := <-read; err != nil {
		t.Fatalf("同一张表上的读取没有恢复: %v", err)
	}

	conn := liveConn(t, livePool(t, handle))
	if got, want := liveRows(t, conn, kind), freshRows(kind); !slices.Equal(got, want) {
		t.Errorf("版本行 = %v, want %v", got, want)
	}
	if columns := sampleColumns(t, conn, kind); slices.Contains(columns, "blocked_col") {
		t.Errorf("被挡住的迁移语句改动了结构：%v", columns)
	}
	unblock()
	if err := Run(context.Background(), samplePlan(t, addColumn), handle, opts); err != nil {
		t.Fatalf("挡住它的会话结束之后执行迁移失败: %v", err)
	}
	if columns := sampleColumns(t, conn, kind); !slices.Contains(columns, "blocked_col") {
		t.Errorf("再一次执行之后结构里没有 blocked_col：%v", columns)
	}
}

// awaitTableLockWaiter 等到有会话在等表 table 上的锁：每 50 毫秒从 conn 上查一次 pg_locks，这张表上出现没有获准的
// 锁时返回。20 秒之内没有出现时判测试失败。
func awaitTableLockWaiter(t *testing.T, conn *sql.Conn, table string) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for {
		waiting := liveString(t, conn, "SELECT count(*) FROM pg_locks WHERE locktype = 'relation' AND relation = $1::regclass AND NOT granted", table)
		if waiting != "0" {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("20 秒之内没有会话在等表 %s 上的锁", table)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// TestLiveOpenGaussCallerCancelsWaitingStatement 是 openGauss 上迁移语句等锁期间调用方取消上下文时的归类。openGauss
// 上被取消的语句与等锁到期的语句是同一个错误码（SQLSTATE 57014）：另一个会话的事务挡住迁移语句期间调用方取消
// 上下文，执行器的错误包装 context.Canceled，写明这次迁移被调用方取消，不是 ErrStatementBlocked，也不是
// ErrLockLost，后面不附带收尾的报错。被打断的版本没有版本行、没有改动结构；迁移结束后连接池里连接上的设置与迁移
// 之前相同，迁移锁可以重新取到；挡住它的会话结束之后再执行迁移成功。
func TestLiveOpenGaussCallerCancelsWaitingStatement(t *testing.T) {
	handle, kind := openLive(t)
	if kind != dialect.OpenGauss {
		t.Skip("只有 openGauss 把被取消的语句与等锁到期的语句报成同一个错误码，这个用例只在 openGauss 上执行")
	}
	pool := livePool(t, handle)
	pool.SetMaxOpenConns(2)
	if err := Run(context.Background(), samplePlan(t), handle, liveOptions(handle)); err != nil {
		t.Fatalf("准备一个已经迁移过的库失败: %v", err)
	}
	before := pooledSettings(t, pool, kind)

	// 挡住迁移语句的会话：一个读过表、还没有结束的事务，它持有表上的锁，与 ALTER TABLE 冲突。
	rival := openRival(t, kind)
	observer := liveConn(t, rival)
	blocker, err := rival.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatalf("开启事务失败: %v", err)
	}
	defer func() { _ = blocker.Rollback() }()
	if _, err := blocker.ExecContext(context.Background(), "SELECT count(*) FROM sample_tokens"); err != nil {
		t.Fatalf("读取失败: %v", err)
	}

	addColumn := GoVersion{Track: TrackMain, Number: 3, Name: "add_column", Kind: KindSchemaGo, RollbackSafe: RollbackSafeYes,
		Run: func(c Context) error {
			return c.DB().Exec("ALTER TABLE ? ADD ? INT", clause.Table{Name: "sample_tokens"}, clause.Column{Name: "cancelled_col"}).Error
		}}
	opts := liveOptions(handle)
	opts.Tracks, opts.LockWait, opts.StatementWait = []Track{TrackMain}, 20*time.Second, 20*time.Second
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- Run(ctx, samplePlan(t, addColumn), handle, opts) }()
	awaitTableLockWaiter(t, observer, "sample_tokens")
	cancel()
	err = awaitRun(t, done)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("调用方取消上下文之后执行器的错误 = %v, want 包装 context.Canceled", err)
	}
	if errors.Is(err, ErrStatementBlocked) || errors.Is(err, ErrLockLost) {
		t.Errorf("调用方取消了这次迁移，执行器的错误却被归成了迁移语句被挡住或者迁移锁丢失：%v", err)
	}
	for _, want := range []string{
		"main 轨道的版本 3（add_column）", "这次迁移被调用方取消",
		// 数据库对这条语句报的是应用请求的取消：它与等锁到期时的取消是同一个错误码，只在原因上不同。
		"数据库返回的错误：pq: canceling statement due to user request",
	} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("执行器的错误里没有 %q：%v", want, err)
		}
	}
	if strings.Contains(err.Error(), "\n") {
		t.Errorf("执行器的错误后面附带了收尾的报错：%v", err)
	}

	if err := blocker.Rollback(); err != nil && !errors.Is(err, sql.ErrTxDone) {
		t.Fatalf("结束挡住迁移语句的事务失败: %v", err)
	}
	if got, want := liveRows(t, observer, kind), freshRows(kind); !slices.Equal(got, want) {
		t.Errorf("版本行 = %v, want %v", got, want)
	}
	if columns := sampleColumns(t, observer, kind); slices.Contains(columns, "cancelled_col") {
		t.Errorf("被取消的迁移语句改动了结构：%v", columns)
	}
	if after := pooledSettings(t, pool, kind); !slices.Equal(before, after) {
		t.Errorf("迁移结束之后连接上的设置与迁移之前不同：迁移前 %q，迁移后 %q", before, after)
	}
	lock := takeLiveLock(t, openRival(t, kind), kind, probeLockSettings(3*time.Second), nil)
	if err := lock.Release(); err != nil {
		t.Errorf("迁移结束之后迁移锁仍然被持有，或者释放它失败：%v", err)
	}
	if err := Run(context.Background(), samplePlan(t, addColumn), handle, opts); err != nil {
		t.Fatalf("挡住它的会话结束之后执行迁移失败: %v", err)
	}
	if got, want := liveRows(t, observer, kind), append(slices.Clone(freshRows(kind)), "main:3:add_column:1"); !slices.Equal(got, want) {
		t.Errorf("版本行 = %v, want %v", got, want)
	}
	if columns := sampleColumns(t, observer, kind); !slices.Contains(columns, "cancelled_col") {
		t.Errorf("再一次执行之后结构里没有 cancelled_col：%v", columns)
	}
}

// liveTokenIDs 返回 sample_tokens 里全部行的 id，按从小到大。
func liveTokenIDs(t *testing.T, conn *sql.Conn) []string {
	t.Helper()
	rows, err := conn.QueryContext(context.Background(), "SELECT id FROM sample_tokens ORDER BY id")
	if err != nil {
		t.Fatalf("读取 sample_tokens 的行失败: %v", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id int
		if err := rows.Scan(&id); err != nil {
			t.Fatalf("读取 sample_tokens 的行失败: %v", err)
		}
		out = append(out, strconv.Itoa(id))
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("读取 sample_tokens 的行失败: %v", err)
	}
	return out
}

// TestLiveGoMigrationTransactions 是 Go 迁移经上下文拿到的句柄上的事务语义。句柄上返回错误的 Transaction
// 被回滚；Batch 的函数返回错误时这个批次被回滚，之前的批次保留；Batch 里返回错误的 Transaction 被回滚，
// Batch 的其余语句随批次提交；单事务的数据版本在最后出错时，它发出的全部语句连同版本行一起回滚。MySQL
// 上结构版本逐条执行，所以这些语义在 MySQL 上取决于 Go 迁移拿到的句柄是否在真正的 BEGIN 到 COMMIT 里。
func TestLiveGoMigrationTransactions(t *testing.T) {
	handle, kind := openLive(t)
	conn := liveConn(t, livePool(t, handle))
	abort := errors.New("事务作废")
	// insert 经句柄 h 往 sample_tokens 里插入一行。
	insert := func(h *dbstore.Handle, id int) error {
		return h.Exec("INSERT INTO ? (?, ?) VALUES (?, 'k')", clause.Table{Name: "sample_tokens"}, clause.Column{Name: "id"}, clause.Column{Name: "key"}, id).Error
	}
	// failedTransaction 在句柄 h 上执行一个插入一行之后返回 abort 的 Transaction，核对它把 abort 返回给了调用方。
	failedTransaction := func(h *dbstore.Handle, id int) error {
		err := h.Transaction(func(tx *dbstore.Handle) error {
			if err := insert(tx, id); err != nil {
				return err
			}
			return abort
		})
		if !errors.Is(err, abort) {
			return fmt.Errorf("返回错误的 Transaction 的返回值 = %v, want %v", err, abort)
		}
		return nil
	}
	backfill := GoVersion{Track: TrackMain, Number: 3, Name: "backfill", Kind: KindDataBatch, RollbackSafe: RollbackSafeYes,
		Run: func(c Context) error {
			if err := failedTransaction(c.DB(), 1); err != nil {
				return err
			}
			err := c.Batch(func(c Context) error {
				if err := insert(c.DB(), 2); err != nil {
					return err
				}
				if err := insert(c.DB(), 3); err != nil {
					return err
				}
				return abort
			})
			if !errors.Is(err, abort) {
				return fmt.Errorf("返回错误的 Batch 的返回值 = %v, want %v", err, abort)
			}
			if err := c.DB().Transaction(func(tx *dbstore.Handle) error {
				if err := insert(tx, 4); err != nil {
					return err
				}
				return insert(tx, 5)
			}); err != nil {
				return fmt.Errorf("成功的 Transaction 失败: %w", err)
			}
			if err := c.Batch(func(c Context) error {
				if err := insert(c.DB(), 6); err != nil {
					return err
				}
				return failedTransaction(c.DB(), 7)
			}); err != nil {
				return fmt.Errorf("带着返回错误的 Transaction 的 Batch 失败: %w", err)
			}
			if err := c.Batch(func(c Context) error { return insert(c.DB(), 8) }); err != nil {
				return fmt.Errorf("成功的 Batch 失败: %w", err)
			}
			return nil
		}}
	if err := Run(context.Background(), samplePlan(t, backfill), handle, liveOptions(handle)); err != nil {
		t.Fatalf("执行分批提交的数据版本失败: %v", err)
	}
	wantRows := append(slices.Clone(freshRows(kind)), "main:3:backfill:1")
	if got, want := liveTokenIDs(t, conn), []string{"4", "5", "6", "8"}; !slices.Equal(got, want) {
		t.Errorf("分批提交的数据版本之后 sample_tokens 的行 = %v, want %v", got, want)
	}
	if got := liveRows(t, conn, kind); !slices.Equal(got, wantRows) {
		t.Errorf("版本行 = %v, want %v", got, wantRows)
	}

	// 单事务的数据版本：成功的 Transaction 与 Batch 都在版本的事务里，版本在最后出错时全部回滚。
	tidy := GoVersion{Track: TrackMain, Number: 4, Name: "tidy", Kind: KindDataTx, RollbackSafe: RollbackSafeYes,
		Run: func(c Context) error {
			if err := insert(c.DB(), 9); err != nil {
				return err
			}
			if err := c.DB().Transaction(func(tx *dbstore.Handle) error { return insert(tx, 10) }); err != nil {
				return fmt.Errorf("版本事务里的 Transaction 失败: %w", err)
			}
			if err := c.Batch(func(c Context) error { return insert(c.DB(), 11) }); err != nil {
				return fmt.Errorf("版本事务里的 Batch 失败: %w", err)
			}
			return abort
		}}
	err := Run(context.Background(), samplePlan(t, backfill, tidy), handle, liveOptions(handle))
	if !errors.Is(err, abort) || !strings.Contains(err.Error(), "main 轨道的版本 4（tidy）") {
		t.Fatalf("单事务的数据版本在最后出错时报错 = %v, want 含「main 轨道的版本 4（tidy）」并包装 %v", err, abort)
	}
	if got, want := liveTokenIDs(t, conn), []string{"4", "5", "6", "8"}; !slices.Equal(got, want) {
		t.Errorf("出错的单事务数据版本之后 sample_tokens 的行 = %v, want %v", got, want)
	}
	if got := liveRows(t, conn, kind); !slices.Equal(got, wantRows) {
		t.Errorf("版本行 = %v, want %v", got, wantRows)
	}
}

// TestLiveRunNeedsTwoConnections 是目标库的连接池最多只允许一条连接时，执行器不等迁移锁、不下发语句，立即
// 以说明原因的错误结束，迁移锁没有被持有；连接池的上限放开之后照常执行。
func TestLiveRunNeedsTwoConnections(t *testing.T) {
	handle, kind := openLive(t)
	if kind == dialect.SQLite {
		t.Skip("SQLite 上整个迁移只使用持有写锁的一条连接")
	}
	pool := livePool(t, handle)
	pool.SetMaxOpenConns(1)
	var re recorder
	started := time.Now()
	err := Run(context.Background(), samplePlan(t), handle, re.options(handle))
	if err == nil || !strings.Contains(err.Error(), "两条连接") {
		t.Fatalf("连接池上限为 1 时报错 = %v, want 含「两条连接」", err)
	}
	if elapsed := time.Since(started); elapsed > 5*time.Second {
		t.Errorf("连接池上限为 1 时执行器在 %v 之后才返回，want 立即返回", elapsed)
	}
	if len(re.sent) != 0 {
		t.Errorf("连接池上限为 1 时仍然下发了语句：%q", re.sent)
	}
	if tables := sampleTables(t, liveConn(t, pool), kind); slices.Contains(tables, "schema_migrations") {
		t.Errorf("连接池上限为 1 时执行建了版本表：%v", tables)
	}
	lock := takeLiveLock(t, openRival(t, kind), kind, probeLockSettings(2*time.Second), nil)
	if err := lock.Release(); err != nil {
		t.Fatalf("连接池上限为 1 的执行结束之后迁移锁仍然被持有，或者释放它失败：%v", err)
	}

	pool.SetMaxOpenConns(0)
	if err := Run(context.Background(), samplePlan(t), handle, re.options(handle)); err != nil {
		t.Fatalf("连接池的上限放开之后执行迁移失败: %v", err)
	}
	if got, want := liveRows(t, liveConn(t, pool), kind), freshRows(kind); !slices.Equal(got, want) {
		t.Errorf("版本行 = %v, want %v", got, want)
	}
}

// TestLiveMySQLRowLockWait 是 MySQL 上执行迁移语句的连接上的两个等锁上限：等元数据锁的上限是 StatementWait，
// 等行锁的上限是较长的 mysqlRowLockWait。数据语句被别的会话的行锁挡住的时间超过 StatementWait 之后仍然
// 等下去，对方提交之后继续执行并提交。
func TestLiveMySQLRowLockWait(t *testing.T) {
	handle, kind := openLive(t)
	if kind != dialect.MySQL {
		t.Skip("等行锁的上限只在 MySQL 上单独设置，这个用例只在 MySQL 上执行")
	}
	conn := liveConn(t, livePool(t, handle))
	if err := Run(context.Background(), samplePlan(t), handle, liveOptions(handle)); err != nil {
		t.Fatalf("准备一个已经迁移过的库失败: %v", err)
	}
	liveExec(t, conn, "INSERT INTO sample_tokens (id, `key`) VALUES (1, 'k')")

	// 挡住迁移语句的会话：一个改了这一行、还没有提交的事务，它持有这一行的行锁。
	rival := openRival(t, kind)
	blocker, err := rival.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatalf("开启事务失败: %v", err)
	}
	defer func() { _ = blocker.Rollback() }()
	if _, err := blocker.ExecContext(context.Background(), "UPDATE sample_tokens SET name = 'blocker' WHERE id = 1"); err != nil {
		t.Fatalf("改这一行失败: %v", err)
	}

	entered := make(chan string, 1)
	rename := GoVersion{Track: TrackMain, Number: 3, Name: "rename", Kind: KindDataBatch, RollbackSafe: RollbackSafeYes,
		Run: func(c Context) error {
			var waits string
			if err := c.DB().Raw("SELECT concat(@@session.lock_wait_timeout, ',', @@session.innodb_lock_wait_timeout)").Scan(&waits).Error; err != nil {
				return fmt.Errorf("读取执行迁移语句的连接上的等锁上限失败: %w", err)
			}
			entered <- waits
			return c.DB().Exec("UPDATE ? SET ? = 'migrated' WHERE ? = 1", clause.Table{Name: "sample_tokens"}, clause.Column{Name: "name"}, clause.Column{Name: "id"}).Error
		}}
	opts := liveOptions(handle)
	opts.Tracks, opts.StatementWait = []Track{TrackMain}, time.Second
	done := make(chan error, 1)
	go func() { done <- Run(context.Background(), samplePlan(t, rename), handle, opts) }()
	var waits string
	select {
	case waits = <-entered:
	case <-time.After(30 * time.Second):
		t.Fatalf("迁移没有开始执行")
	}
	if want := fmt.Sprintf("1,%d", int64(mysqlRowLockWait.Seconds())); waits != want {
		t.Errorf("执行迁移语句的连接上的等锁上限（等元数据锁,等行锁）= %q, want %q", waits, want)
	}
	// 等过等元数据锁的上限之后再让挡住它的会话提交：等行锁的语句不被这个较短的上限打断。
	time.Sleep(2500 * time.Millisecond)
	if err := blocker.Commit(); err != nil {
		t.Fatalf("提交挡住迁移语句的事务失败: %v", err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("等行锁的时间超过等元数据锁的上限之后迁移报错: %v", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatalf("挡住它的会话提交之后迁移没有结束")
	}
	if got, want := liveString(t, conn, "SELECT name FROM sample_tokens WHERE id = 1"), "migrated"; got != want {
		t.Errorf("sample_tokens 里这一行的 name = %q, want %q", got, want)
	}
	wantRows := append(slices.Clone(freshRows(kind)), "main:3:rename:1")
	if got := liveRows(t, conn, kind); !slices.Equal(got, wantRows) {
		t.Errorf("版本行 = %v, want %v", got, wantRows)
	}
}

// TestLiveSQLiteLockHelperProcess 是 TestLiveSQLiteLockBetweenProcesses 起出的子进程的入口：对环境变量
// DBSCHEMA_HELPER_DB 指向的 SQLite 库执行一次示例脚本的迁移，其中版本 3 的 Go 迁移在写事务里停留
// DBSCHEMA_HELPER_HOLD 毫秒。第一条脚本语句下发时向标准输出打印一行 HELD，父进程看到它才开始自己的
// 迁移。
func TestLiveSQLiteLockHelperProcess(t *testing.T) {
	if os.Getenv("DBSCHEMA_HELPER") != "1" {
		t.Skip("这个用例只由 TestLiveSQLiteLockBetweenProcesses 起出的子进程执行")
	}
	hold, err := strconv.Atoi(os.Getenv("DBSCHEMA_HELPER_HOLD"))
	if err != nil {
		fmt.Println("HELPER-FAILED 无法解析停留时长: " + err.Error())
		os.Exit(2)
	}
	handle, err := dbstore.Open(dialect.SQLite, os.Getenv("DBSCHEMA_HELPER_DB"))
	if err != nil {
		fmt.Println("HELPER-FAILED 打开 SQLite 库失败: " + err.Error())
		os.Exit(2)
	}
	defer handle.Close()
	opts := liveOptions(handle)
	opts.ObserveStatement = func(Statement) { fmt.Println("HELD") }
	if err := Run(context.Background(), samplePlan(t, holdVersion(TrackMain, 3, time.Duration(hold)*time.Millisecond)), handle, opts); err != nil {
		fmt.Println("HELPER-FAILED " + err.Error())
		os.Exit(3)
	}
	os.Exit(0)
}

// TestLiveSQLiteLockBetweenProcesses 是两个进程同时迁移同一个 SQLite 库：一个进程在写事务里执行迁移期间，
// 另一个进程的执行器在取锁等待上限到期后以包装 ErrLockHeld 的错误结束，在库里什么都不做；前者提交之后
// 后者再执行成功。
func TestLiveSQLiteLockBetweenProcesses(t *testing.T) {
	kind := storetest.Current(t).Kind
	if kind != dialect.SQLite {
		t.Skip("SQLite 的迁移锁是库文件上的写锁，这个用例只在 SQLite 上执行")
	}
	path := filepath.Join(t.TempDir(), "shared.db")
	dir, err := os.Getwd()
	if err != nil {
		t.Fatalf("读取当前目录失败: %v", err)
	}
	child := osexec.Command(os.Args[0], "-test.run=^TestLiveSQLiteLockHelperProcess$")
	child.Dir = dir
	child.Env = append(os.Environ(), "DBSCHEMA_HELPER=1", "DBSCHEMA_HELPER_DB="+path, "DBSCHEMA_HELPER_HOLD=6000")
	output, err := child.StdoutPipe()
	if err != nil {
		t.Fatalf("取出子进程的输出失败: %v", err)
	}
	child.Stderr = child.Stdout
	if err := child.Start(); err != nil {
		t.Fatalf("起出子进程失败: %v", err)
	}
	exited := make(chan error, 1)
	go func() { exited <- child.Wait() }()

	// 等子进程的迁移开始下发语句：从这一刻起它的写事务一直持有库文件上的写锁。
	lines := make(chan string, 64)
	go func() {
		scanner := bufio.NewScanner(output)
		for scanner.Scan() {
			lines <- scanner.Text()
		}
	}()
	for {
		select {
		case line := <-lines:
			if line == "HELD" {
				goto held
			}
			if strings.HasPrefix(line, "HELPER-FAILED") {
				t.Fatalf("子进程的迁移失败：%s", line)
			}
		case err := <-exited:
			t.Fatalf("子进程提前结束：%v", err)
		case <-time.After(30 * time.Second):
			t.Fatalf("子进程没有开始迁移")
		}
	}
held:
	handle, err := dbstore.Open(dialect.SQLite, path)
	if err != nil {
		t.Fatalf("打开共享的 SQLite 库失败: %v", err)
	}
	defer handle.Close()
	plan := samplePlan(t, holdVersion(TrackMain, 3, 0))
	opts := liveOptions(handle)
	opts.LockWait = 1500 * time.Millisecond
	started := time.Now()
	err = Run(context.Background(), plan, handle, opts)
	elapsed := time.Since(started)
	if !errors.Is(err, ErrLockHeld) {
		t.Fatalf("另一个进程正在迁移时报错 = %v, want 包装 ErrLockHeld", err)
	}
	if elapsed < 1500*time.Millisecond || elapsed > 15*time.Second {
		t.Errorf("取锁等待上限 1.5 秒，执行器在 %v 之后返回", elapsed)
	}
	if !strings.Contains(err.Error(), "另一个进程正在迁移这个库") {
		t.Errorf("ErrLockHeld 的错误里没有原因：%v", err)
	}
	// 子进程的事务还没有提交：父进程看到的库里既没有版本表，也没有示例表。
	conn := liveConn(t, livePool(t, handle))
	if got, want := sampleTables(t, conn, dialect.SQLite), 0; len(got) != want {
		t.Errorf("子进程提交之前库里的表 = %v, want 空", got)
	}

	select {
	case err := <-exited:
		if err != nil {
			t.Fatalf("子进程的迁移失败: %v", err)
		}
	case <-time.After(60 * time.Second):
		t.Fatalf("子进程没有结束")
	}
	opts.LockWait = 30 * time.Second
	if err := Run(context.Background(), plan, handle, opts); err != nil {
		t.Fatalf("子进程结束之后执行迁移失败: %v", err)
	}
	want := append(slices.Clone(freshRows(dialect.SQLite)), "main:3:hold:1")
	if got := liveRows(t, conn, dialect.SQLite); !slices.Equal(got, want) {
		t.Errorf("版本行 = %v, want %v", got, want)
	}
	assertSampleStructure(t, conn, dialect.SQLite)
}

// migrationSetting 给出读取等锁上限的查询，以及 StatementWait 取 7 秒（SQLite 上 LockWait 取 7123 毫秒）时这个上限在
// 执行迁移语句的连接上的取值。连接池里其余的连接不经过执行器的设置，读到的是数据库的默认值。
func migrationSetting(t *testing.T, kind dialect.Kind) (query, want string) {
	t.Helper()
	switch {
	case kind == dialect.OpenGauss:
		return "SHOW statement_timeout", "7s"
	case isPostgresFamily(kind):
		return "SHOW lock_timeout", "7s"
	case kind == dialect.MySQL:
		return "SELECT @@session.lock_wait_timeout", "7"
	case kind == dialect.Dameng:
		return "SELECT SF_GET_SESSION_PARA_VALUE('DDL_WAIT_TIME') FROM DUAL", "7"
	case kind == dialect.SQLite:
		return "PRAGMA busy_timeout", "7123"
	}
	t.Fatalf("没有 %s 上的等锁上限查询", kind)
	return "", ""
}

// TestLiveGoMigrationHandleTakesNoConnection 是迁移专用的句柄不能另取连接。连接池的上限设为 2（迁移锁与执行迁移
// 语句各占一条连接），句柄只要另取连接就取不到。结构 Go 版本、分批提交的数据版本（Batch 里与 Batch 之外）、单事务
// 的数据版本里拿到的句柄上，以及这些句柄上的 Transaction 的回调里的句柄上，SQLDB 与 Connection 立即返回说明原因的
// 错误，经句柄派生的会话仍在执行迁移语句的连接上执行。MySQL 迁移器的 DropTable 在内部另取一条连接，在这些句柄上
// 都立即失败、表还在，MySQL 上删表用句柄的 Exec；其余数据库上它在句柄上执行并删掉表。提交单元之外的句柄上的
// Transaction 是真正的 BEGIN 到 COMMIT：提交的 Transaction 里的语句在返回之后可见，返回错误的 Transaction 里的语句
// 被回滚。迁移结束后迁移锁已经释放。
func TestLiveGoMigrationHandleTakesNoConnection(t *testing.T) {
	handle, kind := openLive(t)
	if err := Run(context.Background(), samplePlan(t), handle, liveOptions(handle)); err != nil {
		t.Fatalf("准备一个已经迁移过的库失败: %v", err)
	}
	const schemaTable, batchTable, callbackTable, txTable = "sample_drop_schema", "sample_drop_batch", "sample_drop_callback", "sample_drop_tx"
	pool := livePool(t, handle)
	plain, err := pool.Conn(context.Background())
	if err != nil {
		t.Fatalf("取出连接失败: %v", err)
	}
	// 连接池里连接上的等锁上限是数据库的默认值，与执行器设在执行迁移语句的连接上的值不同。
	setting, want := migrationSetting(t, kind)
	if got := liveString(t, plain, setting); got == want {
		t.Fatalf("连接池里连接上的等锁上限 %q 与执行器设在执行迁移语句的连接上的值相同，分不出语句落在哪条连接上", got)
	}
	for _, table := range []string{schemaTable, batchTable, callbackTable, txTable} {
		liveExec(t, plain, "CREATE TABLE "+table+" (id INT PRIMARY KEY)")
	}
	if err := plain.Close(); err != nil {
		t.Fatalf("归还连接失败: %v", err)
	}
	pool.SetMaxOpenConns(2)
	// migratorDrop 经迁移器删掉 table。MySQL 迁移器的 DropTable 在内部调用 Connection 另取一条连接，在迁移专用的
	// 句柄上立即失败。
	migratorDrop := func(db *dbstore.Handle, table string) error {
		err := db.Migrator().DropTable(table)
		switch {
		case kind == dialect.MySQL:
			if !errors.Is(err, errNoConnectionPool) {
				return fmt.Errorf("MySQL 上迁移器的 DropTable = %v, want 包装 errNoConnectionPool 的错误", err)
			}
		case err != nil:
			return fmt.Errorf("迁移器的 DropTable = %v, want nil", err)
		}
		return nil
	}
	abort := errors.New("事务作废")
	// insert 经句柄 h 往 sample_tokens 里插入一行。
	insert := func(h *dbstore.Handle, id int) error {
		return h.Exec("INSERT INTO ? (?, ?) VALUES (?, 'k')", clause.Table{Name: "sample_tokens"}, clause.Column{Name: "id"}, clause.Column{Name: "key"}, id).Error
	}
	schema := GoVersion{Track: TrackMain, Number: 3, Name: "schema_handle", Kind: KindSchemaGo, RollbackSafe: RollbackSafeNo,
		Run: func(c Context) error {
			checkMigrationHandle(t, c.DB(), setting, want)
			if err := migratorDrop(c.DB(), schemaTable); err != nil {
				return err
			}
			// MySQL 上删表用句柄的 Exec：它落在执行迁移语句的连接上。
			if err := c.DB().Exec("DROP TABLE IF EXISTS ?", clause.Table{Name: schemaTable}).Error; err != nil {
				return err
			}
			// 句柄上的 Transaction 的回调里的句柄同样不能另取连接。
			return c.DB().Transaction(func(tx *dbstore.Handle) error {
				checkMigrationHandle(t, tx, setting, want)
				return migratorDrop(tx, callbackTable)
			})
		}}
	batch := GoVersion{Track: TrackMain, Number: 4, Name: "batch_handle", Kind: KindDataBatch, RollbackSafe: RollbackSafeYes,
		Run: func(c Context) error {
			checkMigrationHandle(t, c.DB(), setting, want)
			if err := c.Batch(func(c Context) error {
				checkMigrationHandle(t, c.DB(), setting, want)
				return migratorDrop(c.DB(), batchTable)
			}); err != nil {
				return err
			}
			// Batch 之外，句柄上的 Transaction 是执行迁移语句的连接上真正的 BEGIN 到 COMMIT，回调里的句柄同样不能另取连接。
			if err := c.DB().Transaction(func(tx *dbstore.Handle) error {
				checkMigrationHandle(t, tx, setting, want)
				return insert(tx, 31)
			}); err != nil {
				return err
			}
			err := c.DB().Transaction(func(tx *dbstore.Handle) error {
				checkMigrationHandle(t, tx, setting, want)
				if err := insert(tx, 32); err != nil {
					return err
				}
				return abort
			})
			if !errors.Is(err, abort) {
				return fmt.Errorf("返回错误的 Transaction 的返回值 = %v, want %v", err, abort)
			}
			return nil
		}}
	single := GoVersion{Track: TrackMain, Number: 5, Name: "tx_handle", Kind: KindDataTx, RollbackSafe: RollbackSafeYes,
		Run: func(c Context) error {
			checkMigrationHandle(t, c.DB(), setting, want)
			// 版本事务里的 Transaction 是保存点，回调里拿到的句柄同样不能另取连接。
			if err := c.DB().Transaction(func(tx *dbstore.Handle) error {
				checkMigrationHandle(t, tx, setting, want)
				return nil
			}); err != nil {
				return err
			}
			return migratorDrop(c.DB(), txTable)
		}}
	opts := liveOptions(handle)
	opts.Tracks, opts.StatementWait, opts.LockWait = []Track{TrackMain}, 7*time.Second, 7123*time.Millisecond
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	started := time.Now()
	if err := Run(ctx, samplePlan(t, schema, batch, single), handle, opts); err != nil {
		t.Fatalf("执行迁移失败: %v", err)
	}
	if elapsed := time.Since(started); elapsed > 20*time.Second {
		t.Errorf("执行器在 %v 之后才结束：有语句在等连接池里的另一条连接", elapsed)
	}
	pool.SetMaxOpenConns(0)
	observer := liveConn(t, pool)
	remaining := sampleTables(t, observer, kind)
	// 经句柄的 Exec 删掉的表在六个数据库上都不在了；迁移器的 DropTable 只在 MySQL 之外删掉它所在的版本里的表。
	var wantRemaining []string
	if kind == dialect.MySQL {
		wantRemaining = []string{batchTable, callbackTable, txTable}
	}
	var gotRemaining []string
	for _, table := range []string{schemaTable, batchTable, callbackTable, txTable} {
		if slices.Contains(remaining, table) {
			gotRemaining = append(gotRemaining, table)
		}
	}
	if !slices.Equal(gotRemaining, wantRemaining) {
		t.Errorf("迁移之后还在的表 = %v, want %v", gotRemaining, wantRemaining)
	}
	wantRows := append(slices.Clone(freshRows(kind)), "main:3:schema_handle:0", "main:4:batch_handle:1", "main:5:tx_handle:1")
	if got := liveRows(t, observer, kind); !slices.Equal(got, wantRows) {
		t.Errorf("版本行 = %v, want %v", got, wantRows)
	}
	// 提交的 Transaction 里的语句已经生效，返回错误的 Transaction 里的语句被回滚。
	if got := liveTokenIDs(t, observer); !slices.Contains(got, "31") || slices.Contains(got, "32") {
		t.Errorf("分批提交的数据版本里句柄上的 Transaction 之后 sample_tokens 的行 = %v, want 含 31、不含 32", got)
	}
	if kind == dialect.SQLite {
		// SQLite 上迁移结束后写锁已经释放：另一条连接可以写入。
		liveExec(t, liveConn(t, pool), "INSERT INTO sample_tokens (id, key) VALUES (1, 'k')")
		return
	}
	lock := takeLiveLock(t, openRival(t, kind), kind, probeLockSettings(3*time.Second), nil)
	if err := lock.Release(); err != nil {
		t.Errorf("迁移结束之后迁移锁仍然被持有，或者释放它失败：%v", err)
	}
}

// TestLiveGoMigrationMainDBOnSameDatabase 是日志库与主库在同一个库上时 Go 迁移经 Context 的 MainDB 读主库：MainDB 与 DB
// 是同一个句柄，读主库落在执行迁移语句的那条连接上，不另取连接。全新的库上，主库轨道的版本 1 在这次迁移里才建出
// sample_tokens，主库轨道的 Go 版本往里写入行；日志库轨道的结构 Go 版本、分批提交的数据版本（Batch 之外与 Batch 的
// 函数里）与单事务的数据版本经 MainDB 读到这张表与这些行，连同它们自己刚写入的行；MainDB 取不到连接池，它上面的等锁
// 上限是执行器设在执行迁移语句的连接上的值。网络数据库上目标库连接池的上限设为 2（迁移锁与执行迁移语句各占一条
// 连接），读主库另取连接就取不到。迁移结束后迁移锁已经释放。
func TestLiveGoMigrationMainDBOnSameDatabase(t *testing.T) {
	handle, kind := openLive(t)
	pool := livePool(t, handle)
	if kind != dialect.SQLite {
		pool.SetMaxOpenConns(2)
	}
	setting, want := migrationSetting(t, kind)
	// tokenIDs 经句柄 h 读出 sample_tokens 里全部行的 id，按从小到大。
	tokenIDs := func(h *dbstore.Handle) ([]int, error) {
		var ids []int
		err := h.Raw("SELECT ? FROM ? ORDER BY ?", clause.Column{Name: "id"}, clause.Table{Name: "sample_tokens"}, clause.Column{Name: "id"}).Scan(&ids).Error
		return ids, err
	}
	// insert 经句柄 h 往 sample_tokens 里插入一行。
	insert := func(h *dbstore.Handle, id int) error {
		return h.Exec("INSERT INTO ? (?, ?) VALUES (?, 'k')", clause.Table{Name: "sample_tokens"}, clause.Column{Name: "id"}, clause.Column{Name: "key"}, id).Error
	}
	// reads 按先后记下日志库轨道的迁移里每一处经 MainDB 读到的行。
	var reads []string
	// readMain 经 c 的 MainDB 读出 sample_tokens 的全部行：MainDB 与 DB 是同一个句柄，取不到连接池，语句落在执行迁移语句
	// 的连接上。where 说明读的位置。
	readMain := func(c Context, where string) error {
		mainDB := c.MainDB()
		if mainDB == nil || mainDB != c.DB() {
			return fmt.Errorf("%s：MainDB 与 DB 不是同一个句柄（MainDB 为 nil = %v）", where, mainDB == nil)
		}
		checkMigrationHandle(t, mainDB, setting, want)
		ids, err := tokenIDs(mainDB)
		if err != nil {
			return fmt.Errorf("%s：经 MainDB 读取 sample_tokens 失败: %w", where, err)
		}
		text := make([]string, len(ids))
		for i, id := range ids {
			text[i] = strconv.Itoa(id)
		}
		reads = append(reads, strings.Join(text, ","))
		return nil
	}
	seed := GoVersion{Track: TrackMain, Number: 3, Name: "seed", Kind: KindDataBatch, RollbackSafe: RollbackSafeYes,
		Run: func(c Context) error {
			if err := insert(c.DB(), 1); err != nil {
				return err
			}
			return c.Batch(func(c Context) error { return insert(c.DB(), 2) })
		}}
	schemaRead := GoVersion{Track: TrackLog, Number: 2, Name: "read_schema", Kind: KindSchemaGo, RollbackSafe: RollbackSafeYes,
		Run: func(c Context) error {
			if err := readMain(c, "结构 Go 版本里"); err != nil {
				return err
			}
			// 日志库轨道的迁移经 DB 写入主库轨道的表之后，经 MainDB 读得到这一行。
			return insert(c.DB(), 3)
		}}
	batchRead := GoVersion{Track: TrackLog, Number: 3, Name: "read_batch", Kind: KindDataBatch, RollbackSafe: RollbackSafeYes,
		Run: func(c Context) error {
			if err := readMain(c, "分批提交的数据版本里、Batch 之外"); err != nil {
				return err
			}
			return c.Batch(func(c Context) error {
				if err := insert(c.DB(), 4); err != nil {
					return err
				}
				// Batch 的函数里 MainDB 是这个提交单元的句柄：读得到这一批写入、还没有提交的行。
				return readMain(c, "分批提交的数据版本里、Batch 的函数里")
			})
		}}
	txRead := GoVersion{Track: TrackLog, Number: 4, Name: "read_tx", Kind: KindDataTx, RollbackSafe: RollbackSafeYes,
		Run: func(c Context) error {
			if err := insert(c.DB(), 5); err != nil {
				return err
			}
			// 单事务的数据版本里 MainDB 是版本事务的句柄：读得到这个事务里写入、还没有提交的行。
			return readMain(c, "单事务的数据版本里")
		}}
	plan := samplePlan(t, seed, schemaRead, batchRead, txRead)
	opts := liveOptions(handle)
	opts.StatementWait, opts.LockWait = 7*time.Second, 7123*time.Millisecond
	done := make(chan error, 1)
	go func() { done <- Run(context.Background(), plan, handle, opts) }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("执行迁移失败: %v", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatalf("执行器在 30 秒之内没有返回：经 MainDB 读主库另取了连接，连接池上限为 2 时取不到")
	}
	if got, want := reads, []string{"1,2", "1,2,3", "1,2,3,4", "1,2,3,4,5"}; !slices.Equal(got, want) {
		t.Errorf("日志库轨道的迁移里经 MainDB 读到的 sample_tokens 的行 = %q, want %q", got, want)
	}
	if kind != dialect.SQLite {
		pool.SetMaxOpenConns(0)
	}
	observer := liveConn(t, pool)
	if got, want := liveTokenIDs(t, observer), []string{"1", "2", "3", "4", "5"}; !slices.Equal(got, want) {
		t.Errorf("迁移之后 sample_tokens 的行 = %v, want %v", got, want)
	}
	wantRows := []string{
		freshRows(kind)[0], "log:2:read_schema:1", "log:3:read_batch:1", "log:4:read_tx:1",
		freshRows(kind)[1], freshRows(kind)[2], "main:3:seed:1",
	}
	if got := liveRows(t, observer, kind); !slices.Equal(got, wantRows) {
		t.Errorf("版本行 = %v, want %v", got, wantRows)
	}
	if kind == dialect.SQLite {
		return
	}
	lock := takeLiveLock(t, openRival(t, kind), kind, probeLockSettings(3*time.Second), nil)
	if err := lock.Release(); err != nil {
		t.Errorf("迁移结束之后迁移锁仍然被持有，或者释放它失败：%v", err)
	}
}

// TestLiveDamengLockHeldByOwnSession 是达梦上取锁的连接所在的会话已经持有这把迁移锁（DBMS_LOCK.REQUEST 返回 4）：
// 取锁以说明原因的错误结束，这条连接被丢弃，错误后面不附带收尾的报错；锁随连接的关闭而释放，另一个会话随后取到它。
func TestLiveDamengLockHeldByOwnSession(t *testing.T) {
	handle, kind := openLive(t)
	if kind != dialect.Dameng {
		t.Skip("只有达梦的 DBMS_LOCK.REQUEST 会报告本会话已经持有这把锁，这个用例只在达梦上执行")
	}
	pool := livePool(t, handle)
	pool.SetMaxOpenConns(1)
	holder := takeLiveLock(t, pool, kind, probeLockSettings(2*time.Second), nil)
	// 持有迁移锁的连接没有释放锁就回到了连接池：咨询锁是会话级的，这个会话仍然持有它。
	if err := holder.conn.Close(); err != nil {
		t.Fatalf("归还持有迁移锁的连接失败: %v", err)
	}
	_, err := acquireMigrationLock(context.Background(), pool, kind, probeLockSettings(2*time.Second), nopLogf, nil)
	if err == nil || !strings.Contains(err.Error(), "本会话已经持有这把迁移锁") {
		t.Fatalf("本会话已经持有迁移锁时取锁的报错 = %v, want 含「本会话已经持有这把迁移锁」", err)
	}
	if strings.Contains(err.Error(), "\n") {
		t.Errorf("取锁的报错后面附带了收尾的报错：%v", err)
	}
	lock := takeLiveLock(t, openRival(t, kind), kind, probeLockSettings(3*time.Second), nil)
	if err := lock.Release(); err != nil {
		t.Errorf("带着迁移锁的连接被丢弃之后，另一个会话取锁或者释放它失败：%v", err)
	}
}

// sampleScriptsWith 把测试数据目录复制成一个内存文件系统，再加上 files 里的脚本（路径是相对脚本目录的路径）。
func sampleScriptsWith(t *testing.T, files map[string]string) fs.FS {
	t.Helper()
	var first string
	for p := range files {
		first = p
		break
	}
	fsys := scriptsWith(t, first, files[first])
	if more, ok := fsys.(fstest.MapFS); ok {
		for p, body := range files {
			more[p] = &fstest.MapFile{Data: []byte(body)}
		}
	}
	return fsys
}

// TestLiveColumnAndConstraintGuards 是 hasConstraint、columnNullable、columnDefault、columnCollation、primaryKeyName 与
// hasSequence 在真实库上的取值：约束按名字判断，主键、唯一约束、检查约束、外键都算；可空性、默认值与排序规则按列
// 读出，默认值返回统一形式（没有默认值时为空串，写成 DEFAULT NULL 的列与去掉默认值之后同样读成空串，默认值是空串时
// 是两个单引号）；结构改动之后取值随之变化。只能在
// 部分数据库上取数的函数在其余数据库上返回错误。
func TestLiveColumnAndConstraintGuards(t *testing.T) {
	handle, kind := openLive(t)
	conn := liveConn(t, livePool(t, handle))
	liveExec(t, conn, strings.Join([]string{
		"CREATE TABLE sample_guard_cols (",
		"\tid INTEGER PRIMARY KEY,",
		"\tname VARCHAR(32) NOT NULL,",
		"\tnote VARCHAR(32),",
		"\tstatus INTEGER DEFAULT 2,",
		"\tenabled INTEGER DEFAULT 1,",
		"\tlabel VARCHAR(8) DEFAULT '',",
		"\tblank INTEGER DEFAULT NULL,",
		"\tCONSTRAINT uk_sample_guard_cols_name UNIQUE (name),",
		"\tCONSTRAINT ck_sample_guard_cols_status CHECK (status > 0)",
		")",
	}, "\n"))
	liveExec(t, conn, "CREATE TABLE sample_guard_parent (id INTEGER PRIMARY KEY)")
	guards, err := newGuards(context.Background(), kind, conn)
	if err != nil {
		t.Fatalf("构造守卫失败: %v", err)
	}
	check := func(name, got string, want string, err error) {
		t.Helper()
		if err != nil || got != want {
			t.Errorf("%s = %q, %v, want %q", name, got, err, want)
		}
	}
	checkBool := func(name string, got, want bool, err error) {
		t.Helper()
		if err != nil || got != want {
			t.Errorf("%s = %v, %v, want %v", name, got, err, want)
		}
	}
	// checkError 断言调用返回的错误里含 want。
	checkError := func(name string, err error, want string) {
		t.Helper()
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s 的错误 = %v, want 含 %q", name, err, want)
		}
	}

	// 可空性与默认值。
	for _, c := range []struct {
		column string
		want   bool
	}{{"name", false}, {"note", true}, {"status", true}, {"nope", false}} {
		nullable, err := guards.ColumnNullable("sample_guard_cols", c.column)
		checkBool("columnNullable sample_guard_cols."+c.column, nullable, c.want, err)
	}
	for _, c := range []struct {
		column, want string
	}{{"status", "2"}, {"enabled", "1"}, {"label", "''"}, {"blank", ""}, {"note", ""}, {"name", ""}, {"nope", ""}} {
		def, err := guards.ColumnDefault("sample_guard_cols", c.column)
		check("columnDefault sample_guard_cols."+c.column, def, c.want, err)
	}
	// 排序规则：只有 MySQL 逐列设置排序规则，字符列读出它的小写形式，非字符列、不存在的列与其余数据库返回空串。
	collation, err := guards.ColumnCollation("sample_guard_cols", "name")
	if err != nil {
		t.Fatalf("columnDefault sample_guard_cols.name 出错: %v", err)
	}
	switch kind {
	case dialect.MySQL:
		want := strings.ToLower(liveString(t, conn, "SELECT collation_name FROM information_schema.columns WHERE table_schema = DATABASE() AND table_name = 'sample_guard_cols' AND column_name = 'name'"))
		if collation == "" || collation != want {
			t.Errorf("columnCollation sample_guard_cols.name = %q, want %q", collation, want)
		}
	default:
		check("columnCollation sample_guard_cols.name", collation, "", err)
	}
	def, err := guards.ColumnCollation("sample_guard_cols", "status")
	check("columnCollation sample_guard_cols.status", def, "", err)
	def, err = guards.ColumnCollation("sample_guard_cols", "nope")
	check("columnCollation sample_guard_cols.nope", def, "", err)

	// 约束与主键约束名：SQLite 不支持这三个函数。
	if kind == dialect.SQLite {
		_, err := guards.HasConstraint("sample_guard_cols", "uk_sample_guard_cols_name")
		checkError("hasConstraint", err, "守卫函数 hasConstraint 不能在 sqlite 上求值")
		_, err = guards.PrimaryKeyName("sample_guard_cols")
		checkError("primaryKeyName", err, "守卫函数 primaryKeyName 不能在 sqlite 上求值")
	} else {
		for _, c := range []struct {
			name string
			want bool
		}{{"uk_sample_guard_cols_name", true}, {"ck_sample_guard_cols_status", true}, {"nope", false}} {
			found, err := guards.HasConstraint("sample_guard_cols", c.name)
			checkBool("hasConstraint sample_guard_cols."+c.name, found, c.want, err)
		}
		// 约束名按原样精确比较：只差大小写的名字不是同一个约束。MySQL 的约束名不区分大小写；达梦的测试实例不区分
		// 大小写，按原样比较由区分大小写的实例上的探针验证（probe-dameng.md 2.5）。
		if kind != dialect.MySQL && kind != dialect.Dameng {
			found, err := guards.HasConstraint("sample_guard_cols", "UK_SAMPLE_GUARD_COLS_NAME")
			checkBool("hasConstraint sample_guard_cols.UK_SAMPLE_GUARD_COLS_NAME", found, false, err)
		}
		switch {
		case isPostgresFamily(kind):
			name, err := guards.PrimaryKeyName("sample_guard_cols")
			check("primaryKeyName sample_guard_cols", name, "sample_guard_cols_pkey", err)
		case kind == dialect.MySQL:
			found, err := guards.HasConstraint("sample_guard_cols", "PRIMARY")
			checkBool("hasConstraint PRIMARY", found, true, err)
			_, err = guards.PrimaryKeyName("sample_guard_cols")
			checkError("primaryKeyName", err, "守卫函数 primaryKeyName 不能在 mysql 上求值")
		case kind == dialect.Dameng:
			// 达梦为主键约束自动起名：守卫读出的就是字典里的那个名字。
			want := liveString(t, conn, "SELECT constraint_name FROM all_constraints WHERE owner = SYS_CONTEXT('USERENV', 'CURRENT_SCHEMA') AND table_name = 'sample_guard_cols' AND constraint_type = 'P'")
			name, err := guards.PrimaryKeyName("sample_guard_cols")
			check("primaryKeyName sample_guard_cols", name, want, err)
		}
		// 外键也算约束：加上之后存在，删除之后不存在。
		liveExec(t, conn, "ALTER TABLE sample_guard_cols ADD CONSTRAINT fk_sample_guard_cols_status FOREIGN KEY (status) REFERENCES sample_guard_parent (id)")
		found, err := guards.HasConstraint("sample_guard_cols", "fk_sample_guard_cols_status")
		checkBool("hasConstraint fk_sample_guard_cols_status", found, true, err)
		if kind == dialect.MySQL {
			liveExec(t, conn, "ALTER TABLE sample_guard_cols DROP FOREIGN KEY fk_sample_guard_cols_status")
		} else {
			liveExec(t, conn, "ALTER TABLE sample_guard_cols DROP CONSTRAINT fk_sample_guard_cols_status")
		}
		found, err = guards.HasConstraint("sample_guard_cols", "fk_sample_guard_cols_status")
		checkBool("hasConstraint fk_sample_guard_cols_status（删除之后）", found, false, err)
	}

	// 序列：只有 PostgreSQL 系用序列。
	if isPostgresFamily(kind) {
		liveExec(t, conn, "CREATE SEQUENCE sample_guard_seq")
		t.Cleanup(func() { liveExec(t, conn, "DROP SEQUENCE sample_guard_seq") })
		found, err := guards.HasSequence("sample_guard_seq")
		checkBool("hasSequence sample_guard_seq", found, true, err)
		found, err = guards.HasSequence("sample_guard_nope")
		checkBool("hasSequence sample_guard_nope", found, false, err)
	} else {
		_, err := guards.HasSequence("sample_guard_seq")
		checkError("hasSequence", err, "守卫函数 hasSequence 不能在 "+string(kind)+" 上求值")
	}

	// 结构改动之后取值随之变化。
	if kind != dialect.SQLite {
		liveExec(t, conn, "ALTER TABLE sample_guard_cols ALTER COLUMN status DROP DEFAULT")
		def, err := guards.ColumnDefault("sample_guard_cols", "status")
		check("columnDefault sample_guard_cols.status（去掉默认值之后）", def, "", err)
	}
	if kind == dialect.Dameng {
		// 达梦上用 MODIFY … DEFAULT NULL 去掉默认值之后，字典里留下文本 NULL：同样是没有默认值。
		liveExec(t, conn, "ALTER TABLE sample_guard_cols MODIFY enabled INTEGER DEFAULT NULL")
		def, err := guards.ColumnDefault("sample_guard_cols", "enabled")
		check("columnDefault sample_guard_cols.enabled（MODIFY … DEFAULT NULL 之后）", def, "", err)
	}
	switch kind {
	case dialect.MySQL, dialect.Dameng:
		liveExec(t, conn, "ALTER TABLE sample_guard_cols MODIFY note VARCHAR(32) NOT NULL")
	default:
		liveExec(t, conn, "ALTER TABLE sample_guard_cols ALTER COLUMN note SET NOT NULL")
	}
	nullable, err := guards.ColumnNullable("sample_guard_cols", "note")
	checkBool("columnNullable sample_guard_cols.note（加非空之后）", nullable, false, err)
	if !dirIs(kindDirs[kind], dialect.MySQL, dialect.Dameng) {
		liveExec(t, conn, "ALTER TABLE sample_guard_cols ALTER COLUMN note DROP NOT NULL")
		nullable, err = guards.ColumnNullable("sample_guard_cols", "note")
		checkBool("columnNullable sample_guard_cols.note（去非空之后）", nullable, true, err)
	}
	switch {
	case isPostgresFamily(kind):
		liveExec(t, conn, "ALTER TABLE sample_guard_cols RENAME CONSTRAINT sample_guard_cols_pkey TO pk_sample_guard_cols")
		name, err := guards.PrimaryKeyName("sample_guard_cols")
		check("primaryKeyName sample_guard_cols（改名之后）", name, "pk_sample_guard_cols", err)
	case kind == dialect.Dameng:
		liveExec(t, conn, "ALTER TABLE sample_guard_cols DROP PRIMARY KEY")
		name, err := guards.PrimaryKeyName("sample_guard_cols")
		check("primaryKeyName sample_guard_cols（删除主键约束之后）", name, "", err)
		liveExec(t, conn, "ALTER TABLE sample_guard_cols ADD CONSTRAINT pk_sample_guard_cols PRIMARY KEY (id)")
		name, err = guards.PrimaryKeyName("sample_guard_cols")
		check("primaryKeyName sample_guard_cols（重建之后）", name, "pk_sample_guard_cols", err)
	}
}

// TestLiveDamengEmptyStringDefaultDisplay 是达梦上空串默认值在系统视图里的显示形式与 columnDefault 的返回值：
// 文本列带 DEFAULT ” 时，ALL_TAB_COLUMNS.DATA_DEFAULT 的原文经归一化之后是带引号的两个单引号，去默认值的守卫成立；
// 用 ALTER COLUMN … DROP DEFAULT 去掉默认值之后返回空字符串，守卫不再成立。列的类型取阶段 2 的脚本里带空串默认值的
// 两种写法（VARCHAR(n CHAR) 与 varchar(n)）。
func TestLiveDamengEmptyStringDefaultDisplay(t *testing.T) {
	handle, kind := openLive(t)
	if kind != dialect.Dameng {
		t.Skip("空串默认值的显示形式由达梦的系统视图决定，这个用例只在达梦上执行")
	}
	const table = "sample_empty_default"
	pool := livePool(t, handle)
	conn := liveConn(t, pool)
	liveExec(t, conn, strings.Join([]string{
		"CREATE TABLE " + quoteIdent(kind, table) + " (",
		"\t\"id\" BIGINT PRIMARY KEY,",
		"\t\"label_char\" VARCHAR(255 CHAR) DEFAULT '',",
		"\t\"label_byte\" varchar(255) DEFAULT '',",
		"\t\"word\" VARCHAR(255 CHAR) DEFAULT 'x',",
		"\t\"note\" VARCHAR(255 CHAR)",
		")",
	}, "\n"))
	guards, err := newGuards(context.Background(), kind, conn)
	if err != nil {
		t.Fatalf("构造守卫失败: %v", err)
	}
	// rawDefault 读出这一列在 ALL_TAB_COLUMNS 里的 DATA_DEFAULT 原文。
	rawDefault := func(column string) sql.NullString {
		t.Helper()
		var value sql.NullString
		err := conn.QueryRowContext(context.Background(),
			"SELECT data_default FROM all_tab_columns WHERE owner = SYS_CONTEXT('USERENV', 'CURRENT_SCHEMA') AND table_name = ? AND column_name = ?",
			table, column).Scan(&value)
		if err != nil {
			t.Fatalf("读取 %s.%s 的 DATA_DEFAULT 失败: %v", table, column, err)
		}
		return value
	}
	// columnDefault 是 columnDefault 在这一列上的返回值；guard 是去默认值的守卫（返回值不等于空字符串）。
	columnDefault := func(column string) string {
		t.Helper()
		def, err := guards.ColumnDefault(table, column)
		if err != nil {
			t.Fatalf("读取 %s.%s 的默认值失败: %v", table, column, err)
		}
		return def
	}
	for _, c := range []struct{ column, want string }{
		{"label_char", "''"}, {"label_byte", "''"}, {"word", "x"}, {"note", ""},
	} {
		def := columnDefault(c.column)
		if def != c.want {
			t.Errorf("columnDefault %s.%s = %q, want %q", table, c.column, def, c.want)
		}
		raw := rawDefault(c.column)
		t.Logf("U37|%s.%s|DATA_DEFAULT 原文 %q（是空值 %v）|columnDefault %q", table, c.column, raw.String, !raw.Valid, def)
	}
	// 去默认值的守卫在带默认值的列上成立（返回值不等于空字符串），在没有默认值的列上不成立。
	for _, column := range []string{"label_char", "label_byte", "word"} {
		if columnDefault(column) == "" {
			t.Errorf("带默认值的列 %s 上去默认值的守卫不成立", column)
		}
	}
	if columnDefault("note") != "" {
		t.Errorf("没有默认值的列 note 上去默认值的守卫成立")
	}
	for _, column := range []string{"label_char", "label_byte"} {
		liveExec(t, conn, "ALTER TABLE "+quoteIdent(kind, table)+" ALTER COLUMN "+quoteIdent(kind, column)+" DROP DEFAULT")
		if def := columnDefault(column); def != "" {
			t.Errorf("去掉默认值之后 columnDefault %s.%s = %q, want 空字符串", table, column, def)
		}
		if raw := rawDefault(column); raw.Valid {
			t.Logf("U37|%s.%s|DROP DEFAULT 之后 DATA_DEFAULT 原文 %q", table, column, raw.String)
		}
	}
}

// TestLiveOpenGaussStatementTimeout 是 openGauss 上 -- @statement_timeout 的执行效果：等锁上限是 1 秒时，一条用时
// 超过 1 秒的语句在没有声明的版本里超时、以包装 ErrStatementBlocked 的错误结束；同一个版本在 opengauss 目录里的
// 脚本带上声明之后执行成功，写一条放宽时限的日志，版本结束之后连接上的 statement_timeout 恢复成迁移之前的值。
func TestLiveOpenGaussStatementTimeout(t *testing.T) {
	handle, kind := openLive(t)
	if kind != dialect.OpenGauss {
		t.Skipf("-- @statement_timeout 只在 openGauss 上生效，当前是 %s", kind)
	}
	pool := livePool(t, handle)
	pool.SetMaxOpenConns(2)
	// 准备与核对用的连接取自另一个句柄：连接池的两条连接留给执行器。
	verify := liveConn(t, openRival(t, kind))
	liveExec(t, verify, "CREATE TABLE sample_slow (id INTEGER PRIMARY KEY)")
	liveExec(t, verify, "INSERT INTO sample_slow (id) VALUES (1), (2), (3), (4)")
	before := pooledSettings(t, pool, kind)

	// 加检查约束时对每一行求一次条件，条件里有一次半秒的等待：四行一共约 2 秒。
	const slow = "-- @rollback_safe false\n\n-- 加检查约束时对表里的每一行求一次条件。\n-- @statement\n" +
		"{{- if not (hasConstraint \"sample_slow\" \"ck_sample_slow\")}}\nALTER TABLE sample_slow ADD CONSTRAINT ck_sample_slow CHECK (pg_sleep(0.5 + id * 0) IS NULL OR id > 0)\n{{- end }}\n"
	const relaxed = "-- @rollback_safe false\n-- @statement_timeout 20s\n\n-- 加检查约束时对表里的每一行求一次条件。\n-- @statement\n" +
		"{{- if not (hasConstraint \"sample_slow\" \"ck_sample_slow\")}}\nALTER TABLE sample_slow ADD CONSTRAINT ck_sample_slow CHECK (pg_sleep(0.5 + id * 0) IS NULL OR id > 0)\n{{- end }}\n"
	opts := Options{
		Tracks: bothTracks(), LegacyAppTables: sampleLegacyAppTables(), MainDB: handle, StatementWait: time.Second,
		Logf: func(string, ...any) {},
	}
	// 没有声明：语句超过等锁上限，版本回滚。
	err := Run(context.Background(), planFrom(t, sampleScriptsWith(t, map[string]string{"postgres/main/0003_relax.sql": slow})), handle, opts)
	if !errors.Is(err, ErrStatementBlocked) || !strings.Contains(err.Error(), "语句超过 1s 没有完成") {
		t.Fatalf("没有声明的版本：报错 = %v, want 包装 ErrStatementBlocked 并写明语句超过 1s", err)
	}
	if got, want := liveStrings(t, verify, "SELECT name FROM schema_migrations WHERE track = 'main' AND version = 3"), []string(nil); !slices.Equal(got, want) {
		t.Errorf("失败的版本留下了版本行：%q", got)
	}
	// 带声明：时限放宽到 20 秒，语句执行成功。
	var logs []string
	opts.Logf = func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) }
	if err := Run(context.Background(), planFrom(t, sampleScriptsWith(t, map[string]string{
		"postgres/main/0003_relax.sql": slow, "opengauss/main/0003_relax.sql": relaxed,
	})), handle, opts); err != nil {
		t.Fatalf("带声明的版本执行失败: %v", err)
	}
	if got := liveString(t, verify, "SELECT name FROM schema_migrations WHERE track = 'main' AND version = 3"); got != "relax" {
		t.Errorf("版本 3 的版本行：%q", got)
	}
	if got := liveString(t, verify, "SELECT count(*) FROM pg_constraint WHERE conname = 'ck_sample_slow'"); got != "1" {
		t.Errorf("加检查约束的语句没有生效：%s", got)
	}
	if !slices.Contains(logs, "迁移：main 轨道的版本 3（relax）按脚本的声明把每条语句的时限放宽为 20s") {
		t.Errorf("日志里没有放宽时限的一行：%q", logs)
	}
	if after := pooledSettings(t, pool, kind); !slices.Equal(before, after) {
		t.Errorf("迁移之后连接上的设置没有复原：迁移前 %q，迁移后 %q", before, after)
	}
}

// TestLiveOpenGaussRowLockTimeout 是 openGauss 上等行锁的上限由实例参数 update_lockwait_timeout 决定：数据语句被别的会话
// 的行锁挡住、等到这个上限时报 YY003，执行器按语句被挡住归类，错误里写明等行锁到达了实例参数的上限，不写连接上的语句
// 时限。用例把迁移语句的时限调到比实例参数长，语句时限才不会先到；实例参数超过四分钟时跳过（用例要等到它到期）。
func TestLiveOpenGaussRowLockTimeout(t *testing.T) {
	handle, kind := openLive(t)
	if kind != dialect.OpenGauss {
		t.Skip("等行锁的上限是 openGauss 的实例参数 update_lockwait_timeout，这个用例只在 openGauss 上执行")
	}
	conn := liveConn(t, livePool(t, handle))
	limit := openGaussRowLockLimit(t, conn)
	if limit > 4*time.Minute {
		t.Skipf("实例参数 update_lockwait_timeout 是 %s，用例不等到它到期", limit)
	}
	if err := Run(context.Background(), samplePlan(t), handle, liveOptions(handle)); err != nil {
		t.Fatalf("准备一个已经迁移过的库失败: %v", err)
	}
	liveExec(t, conn, "INSERT INTO sample_tokens (id, key) VALUES (1, 'k')")

	// 挡住迁移语句的会话：一个改了这一行、还没有提交的事务，它持有这一行的行锁。
	rival := openRival(t, kind)
	blocker, err := rival.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatalf("开启事务失败: %v", err)
	}
	defer func() { _ = blocker.Rollback() }()
	if _, err := blocker.ExecContext(context.Background(), "UPDATE sample_tokens SET name = 'blocker' WHERE id = 1"); err != nil {
		t.Fatalf("改这一行失败: %v", err)
	}

	rename := GoVersion{Track: TrackMain, Number: 3, Name: "rename", Kind: KindDataBatch, RollbackSafe: RollbackSafeYes,
		Run: func(c Context) error {
			return c.DB().Exec("UPDATE ? SET ? = 'migrated' WHERE ? = 1", clause.Table{Name: "sample_tokens"}, clause.Column{Name: "name"}, clause.Column{Name: "id"}).Error
		}}
	opts := liveOptions(handle)
	opts.Tracks, opts.StatementWait = []Track{TrackMain}, limit+time.Minute
	started := time.Now()
	err = Run(context.Background(), samplePlan(t, rename), handle, opts)
	if waited := time.Since(started); waited < limit/2 {
		t.Errorf("迁移语句等了 %s 就结束，没有等到实例参数 update_lockwait_timeout（%s）到期", waited.Round(time.Millisecond), limit)
	}
	if !errors.Is(err, ErrStatementBlocked) || !strings.Contains(err.Error(), "语句等行锁到达了实例参数 update_lockwait_timeout 的上限") {
		t.Fatalf("等行锁到达实例参数的上限：报错 = %v, want 包装 ErrStatementBlocked 并写明等行锁到达了实例参数的上限", err)
	}
	if strings.Contains(err.Error(), "语句超过") {
		t.Errorf("报错把等行锁到期写成了语句超过时限：%v", err)
	}
	if got := liveString(t, conn, "SELECT count(*) FROM schema_migrations WHERE track = 'main' AND version = 3"); got != "0" {
		t.Errorf("失败的版本留下了版本行：%s", got)
	}
	if err := blocker.Rollback(); err != nil {
		t.Fatalf("回滚挡住迁移语句的事务失败: %v", err)
	}

	// 挡住它的会话结束之后，同一个版本执行成功。
	if err := Run(context.Background(), samplePlan(t, rename), handle, liveOptions(handle)); err != nil {
		t.Fatalf("行锁释放之后执行迁移失败: %v", err)
	}
	if got := liveString(t, conn, "SELECT name FROM sample_tokens WHERE id = 1"); got != "migrated" {
		t.Errorf("sample_tokens 里这一行的 name = %q, want migrated", got)
	}
}

// openGaussRowLockLimit 读出实例参数 update_lockwait_timeout 的时长（SHOW 给出的写法是数字加单位 ms、s、min 或 h）。
func openGaussRowLockLimit(t *testing.T, conn *sql.Conn) time.Duration {
	t.Helper()
	// SHOW 的结果以数字加单位写成；按第一个不是数字的字符切开。
	shown := strings.TrimSpace(liveString(t, conn, "SHOW update_lockwait_timeout"))
	i := strings.IndexFunc(shown, func(r rune) bool { return r < '0' || r > '9' })
	if i <= 0 {
		t.Fatalf("读出的实例参数 update_lockwait_timeout = %q，不是数字加单位", shown)
	}
	number, unit := shown[:i], strings.TrimSpace(shown[i:])
	value, err := strconv.ParseFloat(number, 64)
	if err != nil {
		t.Fatalf("读出的实例参数 update_lockwait_timeout = %q，不是数字加单位", shown)
	}
	switch unit {
	case "ms":
		return time.Duration(value * float64(time.Millisecond))
	case "s":
		return time.Duration(value * float64(time.Second))
	case "min":
		return time.Duration(value * float64(time.Minute))
	case "h":
		return time.Duration(value * float64(time.Hour))
	}
	t.Fatalf("读出的实例参数 update_lockwait_timeout = %q，不认识它的单位 %q", shown, unit)
	return 0
}

// TestLiveMySQLForeignKeyChecks 是 MySQL 上 -- @foreign_key_checks off 的执行效果：子表里有一行指向不存在的父行时，
// 加外键的语句在没有声明的版本里被外键检查拦下；同一个版本带上声明之后执行成功，版本结束之后连接上的
// foreign_key_checks 恢复成 1，版本执行失败时同样恢复。
func TestLiveMySQLForeignKeyChecks(t *testing.T) {
	handle, kind := openLive(t)
	if kind != dialect.MySQL {
		t.Skipf("-- @foreign_key_checks off 只在 MySQL 上生效，当前是 %s", kind)
	}
	pool := livePool(t, handle)
	pool.SetMaxOpenConns(2)
	conn := liveConn(t, pool)
	liveExec(t, conn, "CREATE TABLE sample_parent (id INT PRIMARY KEY)")
	liveExec(t, conn, "CREATE TABLE sample_child (id INT PRIMARY KEY, parent_id INT NOT NULL)")
	liveExec(t, conn, "INSERT INTO sample_child (id, parent_id) VALUES (1, 99)")
	_ = conn.Close()
	// 查询核对用的连接取自另一个句柄：连接池的两条连接留给执行器。
	verify := liveConn(t, openRival(t, kind))

	// foreignKeyChecks 同时取出连接池里的两条连接，返回它们各自的 foreign_key_checks（排序之后）。
	foreignKeyChecks := func() []string {
		first, second := liveConn(t, pool), liveConn(t, pool)
		values := []string{
			liveString(t, first, "SELECT @@session.foreign_key_checks"),
			liveString(t, second, "SELECT @@session.foreign_key_checks"),
		}
		slices.Sort(values)
		_ = first.Close()
		_ = second.Close()
		return values
	}
	before := foreignKeyChecks()
	if !slices.Equal(before, []string{"1", "1"}) {
		t.Fatalf("迁移之前连接上的 foreign_key_checks = %q, want [1 1]", before)
	}
	const strict = "-- @rollback_safe false\n-- @statement\n" +
		"{{- if not (hasConstraint \"sample_child\" \"fk_sample_child_parent\")}}\nALTER TABLE sample_child ADD CONSTRAINT fk_sample_child_parent FOREIGN KEY (parent_id) REFERENCES sample_parent (id)\n{{- end }}\n"
	const relaxed = "-- @rollback_safe false\n-- @foreign_key_checks off\n-- @statement\n" +
		"{{- if not (hasConstraint \"sample_child\" \"fk_sample_child_parent\")}}\nALTER TABLE sample_child ADD CONSTRAINT fk_sample_child_parent FOREIGN KEY (parent_id) REFERENCES sample_parent (id)\n{{- end }}\n"
	const broken = "-- @rollback_safe false\n-- @foreign_key_checks off\n-- @statement\n" +
		"{{- if not (hasConstraint \"sample_child\" \"fk_sample_broken\")}}\nALTER TABLE sample_child ADD CONSTRAINT fk_sample_broken FOREIGN KEY (nope) REFERENCES sample_parent (id)\n{{- end }}\n"
	opts := Options{Tracks: bothTracks(), LegacyAppTables: sampleLegacyAppTables(), MainDB: handle, Logf: nopLogf}
	const constraint = "SELECT constraint_name FROM information_schema.table_constraints WHERE table_schema = DATABASE() AND table_name = 'sample_child' AND constraint_name = 'fk_sample_child_parent'"
	fk := func() []string { return liveStrings(t, verify, constraint) }

	// 没有声明：子表里的孤儿行让加外键的语句失败，约束没有建立。
	err := Run(context.Background(), planFrom(t, sampleScriptsWith(t, map[string]string{"mysql/main/0003_add_fk.sql": strict})), handle, opts)
	if err == nil || errors.Is(err, ErrStatementBlocked) {
		t.Fatalf("没有声明的版本：报错 = %v, want 外键检查拦下加外键语句的错误", err)
	}
	if got := fk(); len(got) != 0 {
		t.Errorf("失败的版本留下了外键约束：%q", got)
	}
	// 不向后兼容的版本在 MySQL 上逐条执行，失败的那次执行留下它状态为 running 的版本行。
	if got := liveStrings(t, verify, "SELECT state FROM schema_migrations WHERE track = 'main' AND version = 3"); !slices.Equal(got, []string{StateRunning}) {
		t.Errorf("失败的版本留下的版本行 = %q, want 这个版本的一行，状态为 running", got)
	}
	if got := foreignKeyChecks(); !slices.Equal(got, before) {
		t.Errorf("没有声明的版本执行之后连接上的 foreign_key_checks = %q, want %q", got, before)
	}
	// 带声明的是另一份脚本，校验和与失败的那次执行记在 running 行里的不同：换一份脚本重新执行之前删掉这一行。
	liveExec(t, verify, "DELETE FROM schema_migrations WHERE track = 'main' AND version = 3")
	// 带声明：外键检查关闭期间约束建立成功，孤儿行原样保留。
	if err := Run(context.Background(), planFrom(t, sampleScriptsWith(t, map[string]string{"mysql/main/0003_add_fk.sql": relaxed})), handle, opts); err != nil {
		t.Fatalf("带声明的版本执行失败: %v", err)
	}
	if got := fk(); !slices.Equal(got, []string{"fk_sample_child_parent"}) {
		t.Errorf("加外键的语句没有生效：%q", got)
	}
	if got := liveString(t, verify, "SELECT count(*) FROM sample_child WHERE parent_id = 99"); got != "1" {
		t.Errorf("子表里的孤儿行 = %s 行, want 1 行", got)
	}
	if got := foreignKeyChecks(); !slices.Equal(got, before) {
		t.Errorf("带声明的版本执行之后连接上的 foreign_key_checks = %q, want %q", got, before)
	}
	// 带声明的版本执行失败之后同样恢复。
	err = Run(context.Background(), planFrom(t, sampleScriptsWith(t, map[string]string{
		"mysql/main/0003_add_fk.sql": relaxed, "mysql/main/0004_broken.sql": broken,
	})), handle, opts)
	if err == nil {
		t.Fatalf("引用不存在的外键列的语句执行成功")
	}
	if got := foreignKeyChecks(); !slices.Equal(got, before) {
		t.Errorf("带声明的版本执行失败之后连接上的 foreign_key_checks = %q, want %q", got, before)
	}
}
