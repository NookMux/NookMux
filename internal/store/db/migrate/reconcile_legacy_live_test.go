package dbmigrate

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"strings"
	"testing"
	"time"

	dbstore "github.com/NookMux/NookMux/internal/store/db"
	frozenmodels "github.com/NookMux/NookMux/internal/store/db/migrate/frozenmodels"
	dbschema "github.com/NookMux/NookMux/internal/store/db/schema"
	"github.com/NookMux/NookMux/internal/store/dialect"
	"github.com/NookMux/NookMux/internal/store/storetest"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	gormlogger "gorm.io/gorm/logger"
)

// openReconcileHandle 清空当前测试库并打开它的句柄，测试结束时关闭。
func openReconcileHandle(t *testing.T) (*dbstore.Handle, dialect.Kind) {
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

// canonicalMainCache 是本进程所连那种库的规范结构；一个测试进程只连一种库，读出一次即可。
var canonicalMainCache []string

// canonicalMainStructure 给出规范结构：空库上以主节点身份执行生产启动路径 InitDB 之后读出的应用表的表、列、索引与
// 约束。版本表 schema_migrations 是执行器的系统表，不在其中。
func canonicalMainStructure(t *testing.T) []string {
	t.Helper()
	if canonicalMainCache != nil {
		return canonicalMainCache
	}
	storetest.Boot(t)
	storetest.RunAsMaster(t)
	if err := InitDB(); err != nil {
		t.Fatalf("InitDB 失败: %v", err)
	}
	canonicalMainCache = readAppStructure(t, dbstore.DB.DB, dbstore.DB.Kind())
	return canonicalMainCache
}

// readAppStructure 读出 g 所连库里应用表的结构：版本表 schema_migrations 不在其中。
func readAppStructure(t *testing.T, g *gorm.DB, kind dialect.Kind) []string {
	t.Helper()
	return withoutInitTable(readInitStructure(t, g, kind), dbschema.MigrationsTable)
}

// withoutInitTable 取出 lines 里不属于表 table 的结构文本行。
func withoutInitTable(lines []string, table string) []string {
	return slices.DeleteFunc(slices.Clone(lines), func(line string) bool {
		return line == initTableLine(table) || strings.HasPrefix(line, "列 "+table+".") ||
			strings.HasPrefix(line, "索引 "+table+".") || strings.HasPrefix(line, "约束 "+table+".")
	})
}

// reconcileLegacyAppTables 是用例判定全新库还是存量库所用的应用表名清单，按轨道给出：主库轨道是主库轨道的版本 1
// 建出的表，日志库轨道只有 logs。
var reconcileLegacyAppTables = map[dbschema.Track][]string{
	dbschema.TrackMain: {"options", "users", "channels", "tokens", "logs"},
	dbschema.TrackLog:  {"logs"},
}

// nopReconcileLog 丢弃执行器的日志。
func nopReconcileLog(string, ...any) {}

// reconcileOptions 给出对句柄执行 tracks 这几条轨道的参数，日志交给 logf。
func reconcileOptions(logf func(string, ...any), tracks ...dbschema.Track) dbschema.Options {
	return dbschema.Options{Tracks: tracks, LegacyAppTables: reconcileLegacyAppTables, Logf: logf}
}

// reconcilePlan 用内嵌的脚本目录与 goVersions 构造计划：脚本目录的根是 sql/。
func reconcilePlan(t *testing.T, goVersions []dbschema.GoVersion) *dbschema.Plan {
	t.Helper()
	scripts, err := fs.Sub(dbschema.ScriptFS, initScriptRoot)
	if err != nil {
		t.Fatalf("取出内嵌的脚本目录失败: %v", err)
	}
	plan, err := dbschema.NewPlan(scripts, goVersions)
	if err != nil {
		t.Fatalf("构造迁移计划失败: %v", err)
	}
	return plan
}

// runReconcile 对 handle 执行一次迁移。
func runReconcile(t *testing.T, plan *dbschema.Plan, handle *dbstore.Handle, opts dbschema.Options) error {
	t.Helper()
	return dbschema.Run(context.Background(), plan, handle, opts)
}

// initScriptChecksum 返回 kind 库、track 轨道的版本 1 脚本内容的 SHA-256（十六进制）。
func initScriptChecksum(t *testing.T, kind dialect.Kind, track dbschema.Track) string {
	t.Helper()
	raw, err := fs.ReadFile(dbschema.ScriptFS, initScriptPath(t, kind, string(track)))
	if err != nil {
		t.Fatalf("读取版本 1 脚本失败: %v", err)
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// wantApplied 是一行期望的版本：版本号、名称与校验和。
type wantApplied struct {
	version int
	name    string
	// checksum 是脚本版本的版本行里的校验和（脚本的 SHA-256）；没有给出时取占位值。
	checksum string
	// state 是这一行期望的状态；没有给出时是 done。
	state string
	// unsafe 表示这一行的版本声明为不向后兼容（rollback_safe 为 false）；没有给出时按向后兼容比较。
	unsafe bool
}

// baselineVersionRow 与 initVersionRow 是存量库打基线之后一定有的两行：版本 0 的基线行与版本 1 的行。
var (
	baselineVersionRow = wantApplied{version: dbschema.BaselineVersion, name: dbschema.BaselineName}
	initVersionRow     = wantApplied{version: 1, name: "init"}
)

// reconcileRow 是对账迁移的版本行。
var reconcileRow = wantApplied{version: reconcileLegacyVersion, name: reconcileLegacyName}

// assertVersionRows 断言 track 轨道的版本行与 want 逐行相同：名称、校验和与 rollback_safe 声明。
// 版本 1 的校验和是这个库种类版本 1 脚本的 SHA-256；其余版本给出 checksum 时是它，没有给出时取 Go 迁移与基线的
// 占位值。
func assertVersionRows(t *testing.T, handle *dbstore.Handle, track dbschema.Track, kind dialect.Kind, want []wantApplied) {
	t.Helper()
	applied, exists, err := dbschema.ReadApplied(context.Background(), handle, track)
	if err != nil {
		t.Fatalf("读取 %s 轨道的版本行失败: %v", track, err)
	}
	if !exists {
		t.Fatalf("%s 轨道没有版本表", track)
	}
	wantRows := make([]dbschema.Applied, 0, len(want))
	for _, w := range want {
		row := dbschema.Applied{Version: w.version, Name: w.name, Checksum: dbschema.ChecksumPlaceholder, RollbackSafe: !w.unsafe, State: dbschema.StateDone}
		if w.state != "" {
			row.State = w.state
		}
		switch {
		case w.version == 1:
			row.Checksum = initScriptChecksum(t, kind, track)
		case w.checksum != "":
			row.Checksum = w.checksum
		}
		wantRows = append(wantRows, row)
	}
	if !slices.Equal(applied, wantRows) {
		t.Errorf("%s 轨道的版本行不对：\n 实际 %v\n 期望 %v", track, applied, wantRows)
	}
}

// assertNoVersionTable 断言 handle 所连的库里没有版本表。
func assertNoVersionTable(t *testing.T, handle *dbstore.Handle, track dbschema.Track) {
	t.Helper()
	_, exists, err := dbschema.ReadApplied(context.Background(), handle, track)
	if err != nil {
		t.Fatalf("读取 %s 轨道的版本行失败: %v", track, err)
	}
	if exists {
		t.Errorf("%s 轨道的版本表还在", track)
	}
}

// assertSameStructure 断言 got 与 want 逐项相同，不同时列出缺少的项与多出的项；what 说明比较的两边。
func assertSameStructure(t *testing.T, what string, want, got []string) {
	t.Helper()
	missing, extra := diffInitLines(want, got)
	if len(missing) == 0 && len(extra) == 0 {
		return
	}
	t.Errorf("%s不一致：缺少 %d 项，多出 %d 项\n缺少:\n%s\n多出:\n%s",
		what, len(missing), len(extra), strings.Join(missing, "\n"), strings.Join(extra, "\n"))
}

// assertLogged 断言执行器的日志 lines 里有一条以 want 开头。
func assertLogged(t *testing.T, lines []string, want string) {
	t.Helper()
	if !slices.ContainsFunc(lines, func(line string) bool { return strings.HasPrefix(line, want) }) {
		t.Errorf("执行器的日志里没有以「%s」开头的行：%q", want, lines)
	}
}

// recordedLog 收集执行器的日志。
type recordedLog []string

func (l *recordedLog) logf(format string, args ...any) {
	*l = append(*l, fmt.Sprintf(format, args...))
}

// TestLiveReconcileFreshInstallSameDatabase 是日志库与主库同库的全新安装：空库上经执行器执行两条轨道的
// 全部版本，结构与启动迁移在空库上建出的规范结构逐项一致。对账迁移只对存量库执行，在全新库上不执行、
// 直接记为已应用；日志库轨道的版本 1 也不执行，logs 表已由主库轨道的版本 1 建出。
func TestLiveReconcileFreshInstallSameDatabase(t *testing.T) {
	// 规范结构要先读：读它要走的 InitDB 作用在一个空库上，读之前 storetest.Boot 会清空当前库。
	canonical := canonicalMainStructure(t)
	handle, kind := openReconcileHandle(t)
	var logs recordedLog
	opts := reconcileOptions(logs.logf, dbschema.TrackMain, dbschema.TrackLog)
	opts.MainDB = handle
	if err := runReconcile(t, reconcilePlan(t, GoVersions()), handle, opts); err != nil {
		t.Fatalf("执行迁移失败: %v", err)
	}
	assertSameStructure(t, "全新安装的结构与规范结构", canonical, readAppStructure(t, handle.DB, kind))
	assertVersionRows(t, handle, dbschema.TrackMain, kind, freshRows(dbschema.TrackMain))
	assertVersionRows(t, handle, dbschema.TrackLog, kind, freshRows(dbschema.TrackLog))
	for _, track := range []dbschema.Track{dbschema.TrackMain, dbschema.TrackLog} {
		assertLogged(t, logs, fmt.Sprintf("迁移：%s 轨道的版本 2（%s）不执行，直接记为已应用（它只对存量库执行）", track, reconcileLegacyName))
	}
	assertLogged(t, logs, "迁移：log 轨道的版本 1（init）不执行，直接记为已应用（日志库与主库同库，表已经由主库轨道的版本 1 建出）")
}

// openLogPeerHandle 清空另一种数据库并打开它的句柄，充当独立部署的日志库，测试结束时关闭。
// 进程里没有其它种类的数据库时返回 false。
func openLogPeerHandle(t *testing.T) (*dbstore.Handle, dialect.Kind, bool) {
	t.Helper()
	target, ok := storetest.PickLogPeer(t)
	if !ok {
		return nil, "", false
	}
	handle, err := dbstore.Open(target.Kind, target.DSN)
	if err != nil {
		t.Fatalf("打开日志库 %s 失败: %v", target.Kind, err)
	}
	t.Cleanup(func() {
		if err := handle.Close(); err != nil {
			t.Errorf("关闭日志库 %s 的句柄失败: %v", target.Kind, err)
		}
	})
	storetest.DropAllTables(t, handle.DB)
	return handle, target.Kind, true
}

// canonicalLogStructure 给出 kind 库上日志库的规范结构：在空库上执行 kind 库日志库轨道的版本 1 脚本之后
// 读出的 logs 表结构（脚本的语句就是这个库上启动迁移建出 logs 表时发出的语句），读出之后库再清空。
func canonicalLogStructure(t *testing.T, g *gorm.DB, kind dialect.Kind) []string {
	t.Helper()
	for i, statement := range initScriptStatements(t, kind, initTrackLog) {
		if err := g.Exec(statement).Error; err != nil {
			t.Fatalf("在空库上执行 %s 库日志库轨道版本 1 脚本的第 %d 条语句失败: %v", kind, i+1, err)
		}
	}
	structure := readInitStructure(t, g, kind)
	storetest.DropAllTables(t, g)
	return structure
}

// TestLiveReconcileFreshInstallIndependentLog 是日志库独立部署的全新安装：主库执行主库轨道，日志库执行
// 日志库轨道，两个库的结构都与规范结构逐项一致。独立日志库上日志库轨道的版本 1 照常执行（建出 logs 表），
// 对账迁移不执行、直接记为已应用。
func TestLiveReconcileFreshInstallIndependentLog(t *testing.T) {
	logHandle, logKind, ok := openLogPeerHandle(t)
	if !ok {
		t.Skip("没有其它种类的数据库可以充当独立部署的日志库")
	}
	canonicalLog := canonicalLogStructure(t, logHandle.DB, logKind)
	canonical := canonicalMainStructure(t)
	mainHandle, mainKind := openReconcileHandle(t)
	var logs recordedLog
	if err := runReconcile(t, reconcilePlan(t, GoVersions()), mainHandle, reconcileOptions(logs.logf, dbschema.TrackMain)); err != nil {
		t.Fatalf("主库执行迁移失败: %v", err)
	}
	logOptions := reconcileOptions(logs.logf, dbschema.TrackLog)
	logOptions.MainDB = mainHandle
	if err := runReconcile(t, reconcilePlan(t, GoVersions()), logHandle, logOptions); err != nil {
		t.Fatalf("日志库执行迁移失败: %v", err)
	}
	assertSameStructure(t, "主库全新安装的结构与规范结构", canonical, readAppStructure(t, mainHandle.DB, mainKind))
	assertSameStructure(t, "日志库全新安装的结构与 logs 表的规范结构", canonicalLog, readAppStructure(t, logHandle.DB, logKind))
	assertVersionRows(t, mainHandle, dbschema.TrackMain, mainKind, freshRows(dbschema.TrackMain))
	assertVersionRows(t, logHandle, dbschema.TrackLog, logKind, freshRows(dbschema.TrackLog))
	assertLogged(t, logs, "迁移：log 轨道的版本 2（reconcile_legacy）不执行，直接记为已应用（它只对存量库执行）")
}

// TestLiveReconcileKeepsFreshStructure 是全新安装得到的库上用冻结结构再对账一次：去掉两条轨道上对账迁移
// 「只对存量库执行」的登记并删掉它们的版本行，让执行器在已经有全部结构的库上执行一次对账迁移，结构
// 按设计第 4 节的口径不变。日志库与主库同库，两条轨道的对账迁移各执行一次。
func TestLiveReconcileKeepsFreshStructure(t *testing.T) {
	handle, kind := openReconcileHandle(t)
	installOptions := reconcileOptions(nopReconcileLog, dbschema.TrackMain, dbschema.TrackLog)
	installOptions.MainDB = handle
	if err := runReconcile(t, reconcilePlan(t, GoVersions()), handle, installOptions); err != nil {
		t.Fatalf("全新安装失败: %v", err)
	}
	before := readAppStructure(t, handle.DB, kind)

	versions := slices.Clone(reconcileVersions())
	for i := range versions {
		versions[i].LegacyOnly = false
	}
	if err := handle.Exec("DELETE FROM ? WHERE ? = ?", clause.Table{Name: dbschema.MigrationsTable}, clause.Column{Name: "version"}, reconcileLegacyVersion).Error; err != nil {
		t.Fatalf("删除对账迁移的版本行失败: %v", err)
	}
	if err := runReconcile(t, reconcilePlan(t, versions), handle, installOptions); err != nil {
		t.Fatalf("在全新安装得到的库上执行对账迁移失败: %v", err)
	}
	after := readAppStructure(t, handle.DB, kind)
	if missing, extra := diffInitLines(before, after); len(missing) != 0 || len(extra) != 0 {
		t.Errorf("全新安装得到的库再对账一次之后结构变了：缺少 %d 项，多出 %d 项\n缺少:\n%s\n多出:\n%s",
			len(missing), len(extra), strings.Join(missing, "\n"), strings.Join(extra, "\n"))
	}
	assertVersionRows(t, handle, dbschema.TrackMain, kind, freshRows(dbschema.TrackMain))
	assertVersionRows(t, handle, dbschema.TrackLog, kind, freshRows(dbschema.TrackLog))
}

// legacyOAuthProvider 与 legacyOAuthBinding 是已下线的自定义 OAuth 留下的两张表的模型，只供存量夹具建表。
type legacyOAuthProvider struct {
	ID       int64  `gorm:"primaryKey"`
	Name     string `gorm:"type:varchar(64)"`
	ClientID string `gorm:"column:client_id;type:varchar(128)"`
	Enabled  bool
}

func (legacyOAuthProvider) TableName() string { return "custom_oauth_providers" }

type legacyOAuthBinding struct {
	ID                int64  `gorm:"primaryKey"`
	UserID            int    `gorm:"column:user_id"`
	Provider          string `gorm:"type:varchar(64)"`
	ProviderAccountID string `gorm:"column:provider_account_id;type:varchar(128)"`
}

func (legacyOAuthBinding) TableName() string { return "user_oauth_bindings" }

// legacyOAuthTables 是已下线的自定义 OAuth 留下的两张表。
var legacyOAuthTables = []string{"custom_oauth_providers", "user_oauth_bindings"}

// fixtureExec 在夹具库上执行一条语句，表名与列名由实参里的 clause.Table 与 clause.Column 按库的写法引用。
func fixtureExec(t *testing.T, g *gorm.DB, what, statement string, args ...any) {
	t.Helper()
	if err := g.Exec(statement, args...).Error; err != nil {
		t.Fatalf("%s失败: %v", what, err)
	}
}

// dropFixtureIndex 删除夹具里表 table 上的索引 name。
func dropFixtureIndex(t *testing.T, g *gorm.DB, kind dialect.Kind, table, name string) {
	t.Helper()
	what := fmt.Sprintf("删除夹具表 %s 上的索引 %s", table, name)
	if kind == dialect.MySQL {
		fixtureExec(t, g, what, "ALTER TABLE ? DROP INDEX ?", clause.Table{Name: table}, clause.Column{Name: name})
		return
	}
	fixtureExec(t, g, what, "DROP INDEX ?", clause.Column{Name: name})
}

// createFixtureIndex 在夹具的表 table 上建一个索引，unique 为 true 时是唯一索引。
func createFixtureIndex(t *testing.T, g *gorm.DB, unique bool, table, name string, columns ...string) {
	t.Helper()
	args := []any{clause.Column{Name: name}, clause.Table{Name: table}}
	placeholders := make([]string, 0, len(columns))
	for _, column := range columns {
		placeholders = append(placeholders, "?")
		args = append(args, clause.Column{Name: column})
	}
	statement := "CREATE INDEX ? ON ? (" + strings.Join(placeholders, ", ") + ")"
	if unique {
		statement = "CREATE UNIQUE INDEX ? ON ? (" + strings.Join(placeholders, ", ") + ")"
	}
	fixtureExec(t, g, fmt.Sprintf("在夹具表 %s 上建索引 %s", table, name), statement, args...)
}

// fixtureHasLine 报告结构文本行 lines 里有没有以 prefix 开头的行。
func fixtureHasLine(lines []string, prefix string) bool {
	return slices.ContainsFunc(lines, func(line string) bool { return strings.HasPrefix(line, prefix) })
}

// fixtureIndexPrefix 是索引 table.name 在结构文本行里的开头。
func fixtureIndexPrefix(table, name string) string {
	return "索引 " + table + "." + name + " "
}

// legacyVoiceIndexes 把 voices 表上现行的四个索引对应到旧表 minimax_voices 上的旧名字，以及每个旧名字索引所在的列：
// 旧表整表改名之后，旧名字的索引留在 voices 上。
var legacyVoiceIndexes = []struct{ current, legacy, column string }{
	{"idx_voices_created_at", "idx_minimax_voice_created_at", "created_at"},
	{"idx_voices_type", "idx_minimax_voice_type", "type"},
	{"idx_voices_operator_id", "idx_minimax_voice_operator_id", "operator_id"},
	{"uk_voices_voice_id", "uk_minimax_voice_id", "voice_id"},
}

// makeLegacyVoiceFixture 把库里的 voices 表变成旧版本程序留下的旧表 minimax_voices：整表改成旧名字，现行的四个索引
// 换成旧名字的索引。
func makeLegacyVoiceFixture(t *testing.T, g *gorm.DB, kind dialect.Kind) {
	t.Helper()
	for _, index := range legacyVoiceIndexes {
		dropFixtureIndex(t, g, kind, voicesTable, index.current)
	}
	fixtureExec(t, g, "把 voices 改成旧表名", "ALTER TABLE ? RENAME TO ?",
		clause.Table{Name: voicesTable}, clause.Table{Name: legacyMinimaxVoicesTable})
	for _, index := range legacyVoiceIndexes {
		createFixtureIndex(t, g, index.legacy == "uk_minimax_voice_id", legacyMinimaxVoicesTable, index.legacy, index.column)
	}
}

// assertLegacyVoiceRenamed 断言旧表 minimax_voices 整表改名为 voices：旧表名与旧名字的索引不在结构里，夹具里写入的
// 音色（主键 voiceID）原样留在 voices 里。
func assertLegacyVoiceRenamed(t *testing.T, g *gorm.DB, got []string, voiceID int64) {
	t.Helper()
	if fixtureHasLine(got, initTableLine(legacyMinimaxVoicesTable)) || !fixtureHasLine(got, initTableLine(voicesTable)) {
		t.Errorf("对账之后旧表 %s 应当已经改名为 %s", legacyMinimaxVoicesTable, voicesTable)
	}
	for _, index := range legacyVoiceIndexes {
		if fixtureHasLine(got, fixtureIndexPrefix(voicesTable, index.legacy)) {
			t.Errorf("对账之后 voices 上旧名字的索引 %s 还在", index.legacy)
		}
	}
	var voice frozenmodels.Voice
	if err := g.First(&voice, voiceID).Error; err != nil {
		t.Fatalf("读回存量库里的音色失败: %v", err)
	}
	if voice.Id != voiceID || voice.VoiceId != "voice-legacy-1" {
		t.Errorf("读回的音色是 id=%d、voice_id=%q，期望 id=%d、voice_id=voice-legacy-1", voice.Id, voice.VoiceId, voiceID)
	}
}

// legacyDroppedIndexes 是夹具里删掉索引的三张表。tokens 是对账迁移里第 4 个处理的模型，redemptions 是第 8 个，
// audit_logs 是第 24 个。
var legacyDroppedIndexes = []struct{ table, index string }{
	{"tokens", "idx_tokens_user_id"},
	{"redemptions", "idx_redemptions_name"},
	{"audit_logs", "idx_audit_ip"},
}

// legacyRemovedColumns 是夹具里加回来的已下线的列：users 的两列与 quota_data 的三列。
var legacyRemovedColumns = []struct{ table, column string }{
	{"users", "discord_id"},
	{"users", "telegram_id"},
	{"quota_data", "input_tokens"},
	{"quota_data", "cache_hit_tokens"},
	{"quota_data", "cache_creation_tokens"},
}

// legacyChannelJSONColumns 是 PostgreSQL 系的存量夹具里改成 JSON 类型的渠道列与它们的旧类型：旧版本程序把这些列
// 留成了 json 与 jsonb 两种类型，金仓把 json 也存成 jsonb。
var legacyChannelJSONColumns = []struct{ column, dataType string }{
	{"other", "json"},
	{"setting", "jsonb"},
	{"param_override", "json"},
	{"header_override", "jsonb"},
	{"settings", "json"},
}

// legacyFixtureOptions 说明存量夹具带着哪些历史漂移。
type legacyFixtureOptions struct {
	// markers 是写进 options 表的 data_migration.* 旧标记的键名。
	markers []string
	// keepTables 非空时删掉其余的应用表（options 表也在其中），库里只留这几张表与音色表。
	keepTables []string
}

// buildLegacyFixture 按 opts 造出一个存量库，返回写入的音色的主键。旧版本程序建出的库就是冻结结构的
// AutoMigrate 建出的规范结构，历史漂移在它之上制造：
//
//   - 旧表 minimax_voices：voices 整表改成旧名字，现行索引换成旧名字的索引，留下一行音色；
//   - 删掉三个索引，把 tokens.model_limits 改成旧类型 varchar(1024)，PostgreSQL 系上把渠道的 JSON-like 列改成
//     旧类型 json 与 jsonb；
//   - 加回已下线的列与表：users 的 discord_id、telegram_id，quota_data 的三列，两张已下线 OAuth 的表；
//   - 恢复旧名字的唯一索引：旧版 gorm:"uniqueIndex" 在列上建出的唯一索引，PostgreSQL 系上另有 GORM 给同一列上
//     UNIQUE 约束起的名字；
//   - 写入旧标记；opts.keepTables 非空时删掉其余的表。
//
// 旧名字的唯一索引与旧表 minimax_voices 这两类旧结构早于达梦、金仓得到支持的时间，这两种库的夹具不带它们。
// 要由对账迁移删掉的旧列一律用 ALTER TABLE ADD COLUMN 加回去。
func buildLegacyFixture(t *testing.T, g *gorm.DB, kind dialect.Kind, opts legacyFixtureOptions) int64 {
	t.Helper()
	models := append(frozenmodels.Main(), &legacyOAuthProvider{}, &legacyOAuthBinding{})
	if err := g.AutoMigrate(models...); err != nil {
		t.Fatalf("按冻结结构建出存量夹具的规范结构失败: %v", err)
	}
	for _, marker := range opts.markers {
		if err := g.Create(&frozenmodels.Option{Key: marker, Value: "1"}).Error; err != nil {
			t.Fatalf("写入旧标记 %s 失败: %v", marker, err)
		}
	}
	voice := &frozenmodels.Voice{VoiceId: "voice-legacy-1", Type: "created", OperatorKind: "user"}
	if err := g.Create(voice).Error; err != nil {
		t.Fatalf("写入音色失败: %v", err)
	}

	if kind != dialect.Dameng && kind != dialect.Kingbase {
		makeLegacyVoiceFixture(t, g, kind)
	}

	canonical := readInitStructure(t, g, kind)
	for _, drop := range legacyDroppedIndexes {
		if !fixtureHasLine(canonical, fixtureIndexPrefix(drop.table, drop.index)) {
			t.Fatalf("规范结构里没有索引 %s.%s，夹具无从删起", drop.table, drop.index)
		}
		dropFixtureIndex(t, g, kind, drop.table, drop.index)
	}
	switch {
	case kind == dialect.SQLite:
		// SQLite 不支持改列的类型：删掉这一列，再按旧类型加回来。
		fixtureExec(t, g, "从夹具表 tokens 删除列 model_limits", "ALTER TABLE ? DROP COLUMN ?",
			clause.Table{Name: "tokens"}, clause.Column{Name: "model_limits"})
		fixtureExec(t, g, "按旧类型把列 model_limits 加回夹具表 tokens", "ALTER TABLE ? ADD COLUMN ? varchar(1024)",
			clause.Table{Name: "tokens"}, clause.Column{Name: "model_limits"})
	case initFamily(t, kind) == dialect.FamilyPostgreSQL:
		fixtureExec(t, g, "把夹具表 tokens 的列 model_limits 改成旧类型", "ALTER TABLE ? ALTER COLUMN ? TYPE varchar(1024)",
			clause.Table{Name: "tokens"}, clause.Column{Name: "model_limits"})
	case kind == dialect.MySQL:
		fixtureExec(t, g, "把夹具表 tokens 的列 model_limits 改成旧类型", "ALTER TABLE ? MODIFY COLUMN ? varchar(1024)",
			clause.Table{Name: "tokens"}, clause.Column{Name: "model_limits"})
	case kind == dialect.Dameng:
		fixtureExec(t, g, "把夹具表 tokens 的列 model_limits 改成旧类型", "ALTER TABLE ? MODIFY ? varchar(1024)",
			clause.Table{Name: "tokens"}, clause.Column{Name: "model_limits"})
	default:
		t.Fatalf("制造夹具：没有登记数据库种类 %q 的改列类型写法", string(kind))
	}
	if initFamily(t, kind) == dialect.FamilyPostgreSQL {
		for _, column := range legacyChannelJSONColumns {
			fixtureExec(t, g, fmt.Sprintf("把夹具表 channels 的列 %s 改成旧类型 %s", column.column, column.dataType),
				"ALTER TABLE ? ALTER COLUMN ? TYPE "+column.dataType+" USING ?::"+column.dataType, clause.Table{Name: "channels"}, clause.Column{Name: column.column}, clause.Column{Name: column.column})
		}
	}
	for _, column := range legacyRemovedColumns {
		definition := "varchar(255)"
		if column.table == "quota_data" {
			definition = "bigint DEFAULT 0"
		}
		fixtureExec(t, g, fmt.Sprintf("把已下线的列 %s.%s 加回夹具", column.table, column.column),
			"ALTER TABLE ? ADD COLUMN ? "+definition, clause.Table{Name: column.table}, clause.Column{Name: column.column})
	}
	if kind != dialect.Dameng && kind != dialect.Kingbase {
		for _, item := range legacyUniqueConstraints {
			createFixtureIndex(t, g, true, item.table, item.indexes[1], item.column)
			if initFamily(t, kind) == dialect.FamilyPostgreSQL {
				fixtureExec(t, g, fmt.Sprintf("在夹具表 %s 上恢复旧名字的 UNIQUE 约束 %s", item.table, item.indexes[0]),
					"ALTER TABLE ? ADD CONSTRAINT ? UNIQUE (?)", clause.Table{Name: item.table},
					clause.Column{Name: item.indexes[0]}, clause.Column{Name: item.column})
			}
		}
	}
	if len(opts.keepTables) > 0 {
		// 音色表留在库里：达梦、金仓上是 voices，其余数据库上是旧表 minimax_voices。
		voiceTable := voicesTable
		if kind != dialect.Dameng && kind != dialect.Kingbase {
			voiceTable = legacyMinimaxVoicesTable
		}
		tables, err := g.Migrator().GetTables()
		if err != nil {
			t.Fatalf("列出夹具里的数据表失败: %v", err)
		}
		for _, table := range tables {
			// sqlite_sequence 等以 sqlite_ 开头的是 SQLite 自己的内部表，不属于夹具。
			if strings.HasPrefix(table, "sqlite_") || strings.EqualFold(table, voiceTable) ||
				slices.ContainsFunc(opts.keepTables, func(keep string) bool { return strings.EqualFold(keep, table) }) {
				continue
			}
			if err := g.Migrator().DropTable(table); err != nil {
				t.Fatalf("删除夹具表 %s 失败: %v", table, err)
			}
		}
	}
	return voice.Id
}

// assertLegacyFixtureDrifted 断言存量夹具确实带着历史漂移：lines 是它的结构。
func assertLegacyFixtureDrifted(t *testing.T, kind dialect.Kind, lines []string, keepTables []string) {
	t.Helper()
	// keepTables 非空时，不在其中的表已经从夹具里删掉。
	keeps := func(table string) bool { return len(keepTables) == 0 || slices.Contains(keepTables, table) }
	for _, drop := range legacyDroppedIndexes {
		if !keeps(drop.table) {
			continue
		}
		if fixtureHasLine(lines, fixtureIndexPrefix(drop.table, drop.index)) {
			t.Errorf("夹具里的索引 %s.%s 没有删掉", drop.table, drop.index)
		}
	}
	if keeps("channels") && initFamily(t, kind) == dialect.FamilyPostgreSQL {
		for _, column := range legacyChannelJSONColumns {
			if !fixtureHasLine(lines, "列 channels."+column.column+" 类型=json") {
				t.Errorf("夹具里渠道列 channels.%s 的类型不是 json 或 jsonb", column.column)
			}
		}
	}
	if len(keepTables) == 0 {
		for _, column := range legacyRemovedColumns {
			if !fixtureHasLine(lines, "列 "+column.table+"."+column.column+" ") {
				t.Errorf("夹具里没有加回已下线的列 %s.%s", column.table, column.column)
			}
		}
		for _, table := range legacyOAuthTables {
			if !fixtureHasLine(lines, initTableLine(table)) {
				t.Errorf("夹具里没有已下线的表 %s", table)
			}
		}
	}
}

// readLegacyMarkers 读出 options 表里全部 data_migration.* 标记的键名并排好序；表不存在时返回空。
func readLegacyMarkers(t *testing.T, g *gorm.DB) []string {
	t.Helper()
	if !g.Migrator().HasTable(&frozenmodels.Option{}) {
		return nil
	}
	var markers []string
	if err := g.Raw("SELECT ? FROM ? WHERE ? LIKE ?", clause.Column{Name: "key"}, clause.Table{Name: "options"}, clause.Column{Name: "key"}, "data_migration.%").Scan(&markers).Error; err != nil {
		t.Fatalf("读取 options 表里的旧标记失败: %v", err)
	}
	slices.Sort(markers)
	return markers
}

// 示例数据版本用的旧标记。数据版本在第 5 步才登记，这里用测试里登记的示例版本代替，键名取真实的七个数据
// 迁移里主库轨道与日志库轨道各一个；sampleOrphanMarker 是没有对应数据版本的旧标记。
const (
	sampleMainMarker   = "data_migration.email_normalized.v2.done"
	sampleLogMarker    = "data_migration.log_client_headers.v1.done"
	sampleOrphanMarker = "data_migration.email_normalized.v1.done"
)

// 示例数据版本的名称。
const (
	sampleMainMarked   = "sample_marked"
	sampleMainUnmarked = "sample_unmarked"
	sampleLogMarked    = "sample_log_marked"
	sampleLogUnmarked  = "sample_log_unmarked"
)

// sampleRuns 记下每个示例数据版本执行的次数，键是「轨道:名称」。
type sampleRuns map[string]int

// versions 给出测试里登记的示例数据版本：两条轨道各两个，一个带旧标记，一个不带。
func (runs sampleRuns) versions() []dbschema.GoVersion {
	version := func(track dbschema.Track, number int, name, marker string) dbschema.GoVersion {
		return dbschema.GoVersion{
			Track: track, Number: number, Name: name, Kind: dbschema.KindDataBatch,
			RollbackSafe: dbschema.RollbackSafeYes, LegacyMarker: marker,
			Run: func(dbschema.Context) error {
				runs[string(track)+":"+name]++
				return nil
			},
		}
	}
	return []dbschema.GoVersion{
		version(dbschema.TrackMain, 3, sampleMainMarked, sampleMainMarker),
		version(dbschema.TrackMain, 4, sampleMainUnmarked, ""),
		version(dbschema.TrackLog, 3, sampleLogMarked, sampleLogMarker),
		version(dbschema.TrackLog, 4, sampleLogUnmarked, ""),
	}
}

// assert 断言两条轨道上示例数据版本各执行的次数：带旧标记的那一个期望 marked 次，不带的那一个期望 unmarked 次。
func (runs sampleRuns) assert(t *testing.T, marked, unmarked int) {
	t.Helper()
	runs.assertTrack(t, dbschema.TrackMain, marked, unmarked)
	runs.assertTrack(t, dbschema.TrackLog, marked, unmarked)
}

// assertTrack 断言 track 轨道上两个示例数据版本各执行的次数：带旧标记的那一个期望 marked 次，不带的那一个期望
// unmarked 次。
func (runs sampleRuns) assertTrack(t *testing.T, track dbschema.Track, marked, unmarked int) {
	t.Helper()
	markedName, unmarkedName := sampleLogMarked, sampleLogUnmarked
	if track == dbschema.TrackMain {
		markedName, unmarkedName = sampleMainMarked, sampleMainUnmarked
	}
	for name, want := range map[string]int{
		string(track) + ":" + markedName: marked, string(track) + ":" + unmarkedName: unmarked,
	} {
		if got := runs[name]; got != want {
			t.Errorf("示例数据版本 %s 执行了 %d 次，期望 %d 次", name, got, want)
		}
	}
}

// sampleRows 给出示例数据版本的版本行。
var sampleRows = []wantApplied{{version: 3, name: sampleMainMarked}, {version: 4, name: sampleMainUnmarked}}
var sampleLogRows = []wantApplied{{version: 3, name: sampleLogMarked}, {version: 4, name: sampleLogUnmarked}}

// reconcileUnit 记录对账迁移里一个提交单元（一个模型）的耗时与它发出的 DDL 语句。
type reconcileUnit struct {
	duration   time.Duration
	statements []string
}

// reconcileObserver 经 observeContext 观察对账迁移：每个提交单元的耗时与 DDL 语句。failAt 大于 0 时，
// 第 failAt 个提交单元开始之前迁移以 failWith 结束，它之前的提交单元照常执行并提交。
type reconcileObserver struct {
	units    []reconcileUnit
	calls    int
	failAt   int
	failWith error
}

// observeContext 包住执行器传给迁移的上下文，把观察器接在它的 Batch 与 DB 上。提交单元之内的上下文带上了
// 所在单元的下标，单元里的句柄换成带语句记录器的会话。
type observeContext struct {
	dbschema.Context
	observer *reconcileObserver
	index    int
}

// wrap 返回包住 ctx 的上下文。
func (o *reconcileObserver) wrap(ctx dbschema.Context) *observeContext {
	return &observeContext{Context: ctx, observer: o, index: -1}
}

// Batch 让 fn 在一个提交单元里执行，记下这个单元的耗时。
func (c *observeContext) Batch(fn func(dbschema.Context) error) error {
	o := c.observer
	o.calls++
	if o.failAt > 0 && o.calls == o.failAt {
		return o.failWith
	}
	o.units = append(o.units, reconcileUnit{})
	index := len(o.units) - 1
	started := time.Now()
	err := c.Context.Batch(func(inner dbschema.Context) error {
		return fn(&observeContext{Context: inner, observer: o, index: index})
	})
	o.units[index].duration = time.Since(started)
	return err
}

// DB 返回执行语句用的句柄；提交单元之内的句柄带着记录这个单元的 DDL 语句的记录器。
func (c *observeContext) DB() *dbstore.Handle {
	if c.index < 0 {
		return c.Context.DB()
	}
	inner := c.Context.DB()
	return inner.Session(&gorm.Session{Logger: &unitRecorder{Interface: inner.Logger, observer: c.observer, index: c.index}})
}

// unitRecorder 是提交单元里的语句记录器：记下这个单元发出的 DDL 语句，日志原样转给句柄原来的日志器。
type unitRecorder struct {
	gormlogger.Interface
	observer *reconcileObserver
	index    int
}

// LogMode 返回记录器自身：记录器不受日志级别影响。
func (r *unitRecorder) LogMode(gormlogger.LogLevel) gormlogger.Interface { return r }

// Trace 记下 DDL 语句，再把这次追踪转给原来的日志器。
func (r *unitRecorder) Trace(ctx context.Context, begin time.Time, fc func() (string, int64), err error) {
	if statement, _ := fc(); isDDL(statement) {
		unit := &r.observer.units[r.index]
		unit.statements = append(unit.statements, strings.Join(strings.Fields(statement), " "))
	}
	r.Interface.Trace(ctx, begin, fc, err)
}

// isDDL 报告一条语句是不是 DDL：首词是 CREATE、ALTER 或 DROP。
func isDDL(statement string) bool {
	fields := strings.Fields(statement)
	if len(fields) == 0 {
		return false
	}
	return slices.Contains([]string{"CREATE", "ALTER", "DROP"}, strings.ToUpper(fields[0]))
}

// observedReconcileVersions 给出登记的两条轨道的对账迁移，主库轨道的那个经 observer 观察，每执行一次给
// runs 里对应轨道的计数加一。
func observedReconcileVersions(observer *reconcileObserver, runs map[dbschema.Track]int) []dbschema.GoVersion {
	versions := slices.Clone(reconcileVersions())
	for i := range versions {
		run, track := versions[i].Run, versions[i].Track
		versions[i].Run = func(ctx dbschema.Context) error {
			runs[track]++
			if track != dbschema.TrackMain {
				return run(ctx)
			}
			return run(observer.wrap(ctx))
		}
	}
	return versions
}

// logReconcileUnits 记下对账迁移里每个模型的耗时，按处理的先后排列；这些耗时是六个库上存量夹具升级时
// 每张表被独占的时长。
func logReconcileUnits(t *testing.T, kind dialect.Kind, o *reconcileObserver, what string) {
	t.Helper()
	models := frozenmodels.Main()
	if len(o.units) != len(models) {
		t.Fatalf("%s：对账迁移的提交单元有 %d 个，主库模型有 %d 个", what, len(o.units), len(models))
	}
	slowest := 0
	parts := make([]string, 0, len(o.units))
	for i, unit := range o.units {
		parts = append(parts, fmt.Sprintf("%T=%dms", models[i], unit.duration.Milliseconds()))
		if unit.duration > o.units[slowest].duration {
			slowest = i
		}
	}
	t.Logf("RECONCILE_UNITS|%s|%s：最慢的模型是 %T，%d 毫秒|%s", kind, what, models[slowest],
		o.units[slowest].duration.Milliseconds(), strings.Join(parts, " "))
}

// assertReconciled 断言对账迁移在存量库上做过的几件事：已下线的列与表不在了，旧表 minimax_voices 整表改名为
// voices，数据与主键原样保留。canonical 是规范结构，got 是升级之后库的结构。
func assertReconciled(t *testing.T, g *gorm.DB, kind dialect.Kind, canonical, got []string, voiceID int64) {
	t.Helper()
	for _, column := range legacyRemovedColumns {
		if fixtureHasLine(canonical, "列 "+column.table+"."+column.column+" ") {
			t.Fatalf("规范结构里还有已下线的列 %s.%s", column.table, column.column)
		}
		if fixtureHasLine(got, "列 "+column.table+"."+column.column+" ") {
			t.Errorf("对账之后列 %s.%s 还在", column.table, column.column)
		}
	}
	for _, table := range legacyOAuthTables {
		if fixtureHasLine(got, initTableLine(table)) {
			t.Errorf("对账之后表 %s 还在", table)
		}
	}
	if kind != dialect.Dameng && kind != dialect.Kingbase {
		assertLegacyVoiceRenamed(t, g, got, voiceID)
	}
}

// TestLiveReconcileLegacyVoiceTable 是存量实例只有旧表 minimax_voices 的情形：库里只有 logs 表与带着四个旧名字索引、
// 一行音色的旧表。对账迁移把旧表整表改名为 voices，删掉旧名字的索引，再由 AutoMigrate 建齐现行的索引，数据与
// 主键原样保留。六个数据库上各做一次：达梦与金仓的现网实例上没有这张旧表，这里核对的是改名与删旧索引的语句
// 在执行器的句柄上对它们同样可用。
func TestLiveReconcileLegacyVoiceTable(t *testing.T) {
	canonicalVoice := initLinesOfTable(canonicalMainStructure(t), voicesTable)
	handle, kind := openReconcileHandle(t)
	if err := handle.DB.AutoMigrate(append(frozenmodels.LogModels(), &frozenmodels.Voice{})...); err != nil {
		t.Fatalf("建出旧日志表与音色表失败: %v", err)
	}
	voice := &frozenmodels.Voice{VoiceId: "voice-legacy-1", Type: "created", OperatorKind: "user"}
	if err := handle.DB.Create(voice).Error; err != nil {
		t.Fatalf("写入音色失败: %v", err)
	}
	makeLegacyVoiceFixture(t, handle.DB, kind)

	opts := reconcileOptions(nopReconcileLog, dbschema.TrackMain, dbschema.TrackLog)
	opts.MainDB = handle
	if err := runReconcile(t, reconcilePlan(t, GoVersions()), handle, opts); err != nil {
		t.Fatalf("存量库升级失败: %v", err)
	}
	got := readAppStructure(t, handle.DB, kind)
	assertSameStructure(t, "旧表改名之后的 voices 表与规范结构里的 voices 表", canonicalVoice, initLinesOfTable(got, voicesTable))
	assertLegacyVoiceRenamed(t, handle.DB, got, voice.Id)
	assertVersionRows(t, handle, dbschema.TrackMain, kind, legacyRows(dbschema.TrackMain))
	assertVersionRows(t, handle, dbschema.TrackLog, kind, legacyRows(dbschema.TrackLog))
}

// TestLiveReconcileLegacyDatabase 是带历史漂移的存量库（日志库与主库同库）经执行器升级：收敛之后的结构与
// 规范结构逐项一致，基线行与版本行正确，对账迁移把夹具里的历史漂移都处理掉，没有旧标记的数据版本执行
// 一次、有旧标记的不执行。两种夹具各升级一次：options 表带着旧标记的库，与删掉 options 表、只留一部分表的库。
func TestLiveReconcileLegacyDatabase(t *testing.T) {
	canonical := canonicalMainStructure(t)
	cases := []struct {
		name     string
		fixture  legacyFixtureOptions
		marked   int
		unmarked int
	}{
		{name: "带旧标记", fixture: legacyFixtureOptions{markers: []string{sampleMainMarker, sampleLogMarker, sampleOrphanMarker}}, marked: 0, unmarked: 1},
		{name: "只留一部分表", fixture: legacyFixtureOptions{keepTables: []string{"users", "channels", "tokens", "logs"}}, marked: 1, unmarked: 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			handle, kind := openReconcileHandle(t)
			voiceID := buildLegacyFixture(t, handle.DB, kind, tc.fixture)
			assertLegacyFixtureDrifted(t, kind, readInitStructure(t, handle.DB, kind), tc.fixture.keepTables)
			markers := readLegacyMarkers(t, handle.DB)

			runs, reconcileRuns := sampleRuns{}, map[dbschema.Track]int{}
			var observer reconcileObserver
			plan := reconcilePlan(t, append(observedReconcileVersions(&observer, reconcileRuns), runs.versions()...))
			var logs recordedLog
			opts := reconcileOptions(logs.logf, dbschema.TrackMain, dbschema.TrackLog)
			opts.MainDB, opts.ReadLegacyMarkers = handle, func(context.Context, *dbstore.Handle) ([]string, error) { return markers, nil }
			if err := runReconcile(t, plan, handle, opts); err != nil {
				t.Fatalf("存量库升级失败: %v", err)
			}

			got := readAppStructure(t, handle.DB, kind)
			assertSameStructure(t, "存量库升级之后的结构与规范结构", canonical, got)
			assertReconciled(t, handle.DB, kind, canonical, got, voiceID)
			assertVersionRows(t, handle, dbschema.TrackMain, kind, append([]wantApplied{baselineVersionRow, initVersionRow, reconcileRow}, sampleRows...))
			assertVersionRows(t, handle, dbschema.TrackLog, kind, append([]wantApplied{baselineVersionRow, initVersionRow, reconcileRow}, sampleLogRows...))
			runs.assert(t, tc.marked, tc.unmarked)
			for _, track := range []dbschema.Track{dbschema.TrackMain, dbschema.TrackLog} {
				if got := reconcileRuns[track]; got != 1 {
					t.Errorf("%s 轨道的对账迁移执行了 %d 次，期望 1 次", track, got)
				}
			}
			assertLogged(t, logs, "迁移：main 轨道还没有版本行，判定为存量库：不执行建表改表的初始脚本，只写版本表")
			assertLogged(t, logs, "迁移：log 轨道还没有版本行，判定为存量库：不执行建表改表的初始脚本，只写版本表")
			logReconcileUnits(t, kind, &observer, "存量夹具升级")
		})
	}
}

// TestLiveReconcileLegacyIndependentLog 是日志库独立部署时的存量日志库：主库是全新安装的库，日志库里只有
// 旧结构的 logs 表（缺后来加上的两列）。日志库轨道按存量库处理：留下基线行，对账迁移执行一次，升级之后
// logs 表的结构与规范结构一致，日志库里只有 logs 表与版本表；主库没有旧标记，数据版本各执行一次。
func TestLiveReconcileLegacyIndependentLog(t *testing.T) {
	logHandle, logKind, ok := openLogPeerHandle(t)
	if !ok {
		t.Skip("没有其它种类的数据库可以充当独立部署的日志库")
	}
	canonicalLog := canonicalLogStructure(t, logHandle.DB, logKind)
	mainHandle, mainKind := openReconcileHandle(t)
	if err := runReconcile(t, reconcilePlan(t, GoVersions()), mainHandle, reconcileOptions(nopReconcileLog, dbschema.TrackMain)); err != nil {
		t.Fatalf("主库全新安装失败: %v", err)
	}

	// 旧结构的日志库：logs 表是旧版本程序建出的，缺后来加上的两列。
	migrator := logHandle.DB.Migrator()
	if err := logHandle.DB.AutoMigrate(frozenmodels.LogModels()...); err != nil {
		t.Fatalf("按冻结结构建出旧日志库的 logs 表失败: %v", err)
	}
	for _, column := range []string{"channel_name", "platform"} {
		if err := migrator.DropColumn(&frozenmodels.Log{}, column); err != nil {
			t.Fatalf("从旧日志库的 logs 表删除列 %s 失败: %v", column, err)
		}
		if migrator.HasColumn(&frozenmodels.Log{}, column) {
			t.Fatalf("旧日志库的 logs 表里列 %s 还在", column)
		}
	}

	runs, reconcileRuns := sampleRuns{}, map[dbschema.Track]int{}
	plan := reconcilePlan(t, append(observedReconcileVersions(&reconcileObserver{}, reconcileRuns), runs.versions()...))
	var logs recordedLog
	opts := reconcileOptions(logs.logf, dbschema.TrackLog)
	opts.MainDB = mainHandle
	opts.ReadLegacyMarkers = func(context.Context, *dbstore.Handle) ([]string, error) {
		return readLegacyMarkers(t, mainHandle.DB), nil
	}
	if err := runReconcile(t, plan, logHandle, opts); err != nil {
		t.Fatalf("存量日志库升级失败: %v", err)
	}
	assertSameStructure(t, "存量日志库升级之后的结构与 logs 表的规范结构", canonicalLog, readAppStructure(t, logHandle.DB, logKind))
	assertVersionRows(t, logHandle, dbschema.TrackLog, logKind, append([]wantApplied{baselineVersionRow, initVersionRow, reconcileRow}, sampleLogRows...))
	assertVersionRows(t, mainHandle, dbschema.TrackMain, mainKind, freshRows(dbschema.TrackMain))
	// 主库是全新安装的库，日志库轨道的基线行里没有带旧标记的数据版本：日志库轨道上的示例数据版本各执行一次。
	runs.assertTrack(t, dbschema.TrackLog, 1, 1)
	if got := reconcileRuns[dbschema.TrackLog]; got != 1 {
		t.Errorf("日志库轨道的对账迁移执行了 %d 次，期望 1 次", got)
	}
	assertLogged(t, logs, "迁移：log 轨道还没有版本行，判定为存量库：不执行建表改表的初始脚本，只写版本表")
}

// TestLiveReconcileResumesAfterFailure 是对账迁移执行到一半时失败、再次执行：主库轨道的对账迁移在第 6 个提交
// 单元（第 6 个模型）开始之前以注入的错误结束。
//
// PostgreSQL 系与 MySQL、达梦上，基线行与版本 1 的行已经提交，前 5 个模型各自提交：tokens 上删掉的索引已经
// 建回来、列的类型已经改回，而排在后面的 audit_logs 上的索引还没有。SQLite 上整个迁移是一个写事务，失败之后
// 全部回滚，库与夹具相同，没有版本表。
//
// 再次执行之后结构与规范结构一致、版本行正确；前 5 个模型已经提交，再次执行时不再为 tokens 重建索引。
func TestLiveReconcileResumesAfterFailure(t *testing.T) {
	canonical := canonicalMainStructure(t)
	handle, kind := openReconcileHandle(t)
	buildLegacyFixture(t, handle.DB, kind, legacyFixtureOptions{})
	fixture := readInitStructure(t, handle.DB, kind)

	const failAt = 6
	injected := errors.New("注入的失败：对账迁移的第 6 个提交单元")
	var failed reconcileObserver
	failed.failAt, failed.failWith = failAt, injected
	versions := slices.Clone(reconcileVersions())
	for i := range versions {
		if versions[i].Track == dbschema.TrackMain {
			versions[i].Run = func(ctx dbschema.Context) error { return reconcileLegacyMain(failed.wrap(ctx)) }
		}
	}
	opts := reconcileOptions(nopReconcileLog, dbschema.TrackMain, dbschema.TrackLog)
	opts.MainDB = handle
	err := runReconcile(t, reconcilePlan(t, versions), handle, opts)
	if err == nil || !errors.Is(err, injected) {
		t.Fatalf("注入失败之后执行器应当返回带注入错误的错误，实际是: %v", err)
	}
	if failed.calls != failAt {
		t.Fatalf("失败之前进入 Batch %d 次，期望 %d 次", failed.calls, failAt)
	}

	tokens := initLinesOfTable(canonical, "tokens")
	after := readInitStructure(t, handle.DB, kind)
	if kind == dialect.SQLite {
		assertNoVersionTable(t, handle, dbschema.TrackMain)
		assertSameStructure(t, "对账迁移失败之后 SQLite 库的结构与夹具的结构", fixture, after)
	} else {
		assertVersionRows(t, handle, dbschema.TrackMain, kind, []wantApplied{baselineVersionRow, initVersionRow})
		assertVersionRows(t, handle, dbschema.TrackLog, kind, nil)
		assertSameStructure(t, "失败之前已经提交的 tokens 表的结构与规范结构里 tokens 的结构", tokens, initLinesOfTable(after, "tokens"))
		if fixtureHasLine(after, fixtureIndexPrefix("audit_logs", "idx_audit_ip")) {
			t.Errorf("audit_logs 排在失败的提交单元之后，夹具里删掉的索引 idx_audit_ip 不该已经建回来")
		}
	}

	var retried reconcileObserver
	plan := reconcilePlan(t, observedReconcileVersions(&retried, map[dbschema.Track]int{}))
	if err := runReconcile(t, plan, handle, opts); err != nil {
		t.Fatalf("再次执行迁移失败: %v", err)
	}
	assertSameStructure(t, "再次执行之后存量库的结构与规范结构", canonical, readAppStructure(t, handle.DB, kind))
	assertVersionRows(t, handle, dbschema.TrackMain, kind, []wantApplied{baselineVersionRow, initVersionRow, reconcileRow})
	assertVersionRows(t, handle, dbschema.TrackLog, kind, []wantApplied{baselineVersionRow, initVersionRow, reconcileRow})
	models := frozenmodels.Main()
	tokenIndex := slices.IndexFunc(models, func(model any) bool {
		_, ok := model.(*frozenmodels.Token)
		return ok
	})
	if tokenIndex < 0 || tokenIndex >= len(retried.units) || retried.calls != len(models) {
		t.Fatalf("再次执行时进入 Batch %d 次（期望 %d 次），tokens 是第 %d 个模型", retried.calls, len(models), tokenIndex+1)
	}
	if kind != dialect.SQLite {
		// tokens 在失败之前已经提交：再次执行时不再为它重建夹具里删掉的索引。
		for _, statement := range retried.units[tokenIndex].statements {
			if fields := strings.Fields(statement); len(fields) > 0 && strings.EqualFold(fields[0], "CREATE") &&
				strings.Contains(strings.ToLower(bareIdentifier(statement)), "idxtokensuserid") {
				t.Errorf("再次执行时又为已经提交的 tokens 建立了索引：%s", statement)
			}
		}
	}
}

// bareIdentifier 去掉语句里引用标识符的符号，得到只由字符与空白组成的文本。
func bareIdentifier(statement string) string {
	return strings.NewReplacer("\"", "", "`", "", "[", "", "]", "").Replace(statement)
}

// TestLiveReconcileInterruptedFreshInstall 是全新安装执行版本 1 到一半之后重新启动。MySQL 与达梦上版本 1 的
// 语句逐条生效、版本行在全部语句执行完之后才写入，进程中途退出留下的是一个只有一部分应用表、没有版本行的库。
// 用例在全新安装得到的库上删掉版本表、只留前面几张应用表来构造它：再次执行之后库里留下基线行，由对账迁移
// 补齐其余的表，结构与全新安装相同。
func TestLiveReconcileInterruptedFreshInstall(t *testing.T) {
	canonical := canonicalMainStructure(t)
	handle, kind := openReconcileHandle(t)
	opts := reconcileOptions(nopReconcileLog, dbschema.TrackMain, dbschema.TrackLog)
	opts.MainDB = handle
	if err := runReconcile(t, reconcilePlan(t, GoVersions()), handle, opts); err != nil {
		t.Fatalf("全新安装失败: %v", err)
	}
	keep := []string{"channels", "tickets", "ticket_entries", "tokens", "users"}
	if err := handle.Exec("DROP TABLE ?", clause.Table{Name: dbschema.MigrationsTable}).Error; err != nil {
		t.Fatalf("删除版本表失败: %v", err)
	}
	tables, err := handle.DB.Migrator().GetTables()
	if err != nil {
		t.Fatalf("列出数据表失败: %v", err)
	}
	for _, table := range tables {
		// sqlite_sequence 等以 sqlite_ 开头的是 SQLite 自己的内部表，不属于应用表。
		if strings.HasPrefix(table, "sqlite_") || slices.Contains(keep, strings.ToLower(table)) {
			continue
		}
		if err := handle.DB.Migrator().DropTable(table); err != nil {
			t.Fatalf("删除表 %s 失败: %v", table, err)
		}
	}
	assertNoVersionTable(t, handle, dbschema.TrackMain)

	if err := runReconcile(t, reconcilePlan(t, GoVersions()), handle, opts); err != nil {
		t.Fatalf("重新执行迁移失败: %v", err)
	}
	assertSameStructure(t, "全新安装执行到一半之后重新执行的结构与全新安装的结构", canonical, readAppStructure(t, handle.DB, kind))
	assertVersionRows(t, handle, dbschema.TrackMain, kind, legacyRows(dbschema.TrackMain))
	assertVersionRows(t, handle, dbschema.TrackLog, kind, legacyRows(dbschema.TrackLog))
}
