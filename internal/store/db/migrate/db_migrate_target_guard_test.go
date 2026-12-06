package dbmigrate

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/NookMux/NookMux/internal/i18n"
	infradb "github.com/NookMux/NookMux/internal/infra/db"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	"github.com/NookMux/NookMux/internal/store/db/cleanup"
	dbschema "github.com/NookMux/NookMux/internal/store/db/schema"
	"github.com/NookMux/NookMux/internal/store/dialect"
	"github.com/NookMux/NookMux/internal/store/log"
	passkeystore "github.com/NookMux/NookMux/internal/store/passkey"
	"github.com/NookMux/NookMux/internal/store/user"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	gormlogger "gorm.io/gorm/logger"
)

// 本文件在内存 SQLite 上固定迁移目标库的检查顺序与就绪之后的状态。目标库先通过检查、之后才改动它：
//   - 空库检查在改动之前执行，目标库尚未建出的表不算有数据（TestEnsureTargetEmptyCheckRunsBeforeSchemaBuilt）；
//   - 目标库不是空库而又未带 Force 时，同类型迁移与数据库预迁移共用的就绪步骤在改动之前拒绝，目标库的结构与
//     数据不变；带 Force 时不检查空库（TestReadyTarget*RejectsNonEmptyTargetBeforeDDL、
//     TestSameTypeTargetRejectsNonEmptyTargetBeforeDDL）；
//   - 带 Force 时目标库里属于本应用的表（应用表与版本表）删除，再做全新安装：全部的表与索引齐全，原有数据
//     不在，版本表记录的是全新库；不属于本应用的表连同它的数据保持不动
//     （TestReadyTargetMainDBRejectsNonEmptyTargetBeforeDDL、TestReadyTargetLogDBRejectsNonEmptyTargetBeforeDDL、
//     TestReadyTargetMainDBForceDropsVersionTable）；清空出错时返回带着表名的错误，全新安装不执行
//     （TestReadyTargetMainDBReturnsDropTableError）；
//   - 同库判定对 SQLite 源库不做比较，其余源库取不到连接标识时拒绝继续（TestCheckNotSameDB*）；
//   - 目标库的同库校验覆盖两个源库：目标主库、独立的目标日志库各与源主库和源日志库比较，错误指出的是
//     实际比较的那两个库（TestTargetChecksCompareBothSources）；
//   - 不带 Force 的空库检查覆盖对账迁移会删除或改名的旧表：旧表里有数据时在改动之前拒绝，带 Force 时旧表保持不动
//     （TestReadyTargetMainDBRejectsDataInLegacyTables、TestEnsureTargetMainDBEmptyCountsLegacyTables）；
//   - 日志数据写入目标主库所在的库时，目标主库全新安装执行主库轨道与日志库轨道；迁移日志而日志目标库的连接串
//     无法识别或类型与目标主库不同时返回错误（TestTargetMainInstallTracksWithoutSeparateLogTarget）。日志目标库是
//     另一个库的情形要连接日志目标库判断，由真实库用例 TestLiveSameTypeLogTargetInSeparateSchema 覆盖。
//
// db_migrate_target_guard_live_test.go 在真实数据库上验证同一条路径，并共用这里的数据准备与断言。

// targetSnapshot 是一个库按给定模型整理出的结构与数据快照：每张表在不在、每一列、每个索引与
// 行数（软删行也算）各记一条，按字典序排序，用来比较前后是否一致。
type targetSnapshot []string

// snapshotTarget 给出 handle 上 models 对应各表的结构与数据快照。
func snapshotTarget(t *testing.T, handle *gorm.DB, models []any) targetSnapshot {
	t.Helper()

	// SQLite 驱动列出索引时强制输出调试日志，这一步换成不输出日志的连接。
	indexMigrator := handle.Session(&gorm.Session{Logger: gormlogger.Discard}).Migrator()
	migrator := handle.Migrator()
	var entries targetSnapshot
	for _, model := range models {
		table := parseCopySchema(t, handle, model).Table
		if !migrator.HasTable(model) {
			entries = append(entries, "表 "+table+" 不存在")
			continue
		}
		entries = append(entries, "表 "+table)
		columns, err := migrator.ColumnTypes(model)
		if err != nil {
			t.Fatalf("读取表 %s 的列失败: %v", table, err)
		}
		for _, column := range columns {
			nullable, _ := column.Nullable()
			entries = append(entries, fmt.Sprintf("列 %s.%s %s 可空=%t", table, column.Name(), column.DatabaseTypeName(), nullable))
		}
		indexes, err := indexMigrator.GetIndexes(model)
		if err != nil {
			t.Fatalf("列出表 %s 的索引失败: %v", table, err)
		}
		for _, index := range indexes {
			unique, _ := index.Unique()
			entries = append(entries, fmt.Sprintf("索引 %s.%s 唯一=%t", table, index.Name(), unique))
		}
		var rows int64
		if err := handle.Unscoped().Model(model).Count(&rows).Error; err != nil {
			t.Fatalf("统计表 %s 的行数失败: %v", table, err)
		}
		entries = append(entries, fmt.Sprintf("行数 %s=%d", table, rows))
	}
	slices.Sort(entries)
	return entries
}

// requireSameSnapshot 断言 label 前后的快照一致，不一致时列出有出入的条目。
func requireSameSnapshot(t *testing.T, label string, before, after targetSnapshot) {
	t.Helper()

	if slices.Equal(before, after) {
		return
	}
	for _, entry := range before {
		if !slices.Contains(after, entry) {
			t.Errorf("%s检查之后少了条目：%s", label, entry)
		}
	}
	for _, entry := range after {
		if !slices.Contains(before, entry) {
			t.Errorf("%s检查之后多了条目：%s", label, entry)
		}
	}
}

// requireFreshTargetMain 断言 handle 上的目标主库是全新安装出的库：主库轨道与日志库轨道的版本行都是版本 1 的 init
// 与版本 2 的 reconcile_legacy，没有基线行。
func requireFreshTargetMain(t *testing.T, handle *dbstore.Handle, kind dialect.Kind) {
	t.Helper()

	for _, track := range []dbschema.Track{dbschema.TrackMain, dbschema.TrackLog} {
		assertVersionRows(t, handle, track, kind, freshRows(track))
	}
}

// requireFreshTargetLog 断言 handle 上的独立日志目标库是全新安装出的库：日志库轨道的版本行是版本 1 的 init 与
// 版本 2 的 reconcile_legacy，没有基线行；主库轨道没有版本行。
func requireFreshTargetLog(t *testing.T, handle *dbstore.Handle, kind dialect.Kind) {
	t.Helper()

	assertVersionRows(t, handle, dbschema.TrackLog, kind, freshRows(dbschema.TrackLog))
	assertVersionRows(t, handle, dbschema.TrackMain, kind, nil)
}

// seedGuardRows 给 handle 上 model 对应的表写入 count 行完整数据。
func seedGuardRows(t *testing.T, handle *gorm.DB, model any, count int) {
	t.Helper()

	sch := parseCopySchema(t, handle, model)
	rows := make([]map[string]any, 0, count)
	for n := 1; n <= count; n++ {
		rows = append(rows, copyLiveSeedRow(t, sch.Table, sch, n, copyLiveRowValues))
	}
	if err := copyLiveInsertSeed(handle, model, sch, &rows); err != nil {
		t.Fatalf("表 %s 写入 %d 行失败: %v", sch.Table, count, err)
	}
}

// armIndexTrigger 删除 handle 上 model 声明的普通索引 name，并确认它已不在。就绪步骤一旦改动目标库就会把它
// 建回来：检查之后它仍然不在，就说明目标库上没有执行全新安装。
func armIndexTrigger(t *testing.T, handle *gorm.DB, model any, name string) {
	t.Helper()

	sch := parseCopySchema(t, handle, model)
	if !slices.Contains(modelIndexNames(t, handle, model), name) {
		t.Fatalf("%s 声明的索引里没有 %s", sch.Table, name)
	}
	dropIndexForTest(t, handle, sch.Table, name)
	if handle.Migrator().HasIndex(model, name) {
		t.Fatalf("索引 %s.%s 删除后仍在", sch.Table, name)
	}
}

// targetRows 返回 handle 上 model 对应的表的行数，软删行也算。
func targetRows(t *testing.T, handle *gorm.DB, model any) int64 {
	t.Helper()

	var rows int64
	if err := handle.Unscoped().Model(model).Count(&rows).Error; err != nil {
		t.Fatalf("统计 %T 的行数失败: %v", model, err)
	}
	return rows
}

// initGuardI18n 装载翻译。同库错误里的库名称在报错时就按语言翻译好写进错误，调用生产代码之前
// 要先装载翻译。
func initGuardI18n(t *testing.T) {
	t.Helper()

	if err := i18n.Init(); err != nil {
		t.Fatalf("i18n.Init 失败: %v", err)
	}
}

// requireI18nError 断言 err 是 key 所指的本地化错误，返回它。
func requireI18nError(t *testing.T, err error, key string) *i18n.Error {
	t.Helper()

	var failure *i18n.Error
	if !errors.As(err, &failure) || failure.Key != key {
		t.Fatalf("应报 %s，得到 %v", key, err)
	}
	if err := i18n.Init(); err != nil {
		t.Fatalf("i18n.Init 失败: %v", err)
	}
	return failure
}

// requireSameDBLabels 断言同库校验错误 failure 的信息里，目标库与源库的名称分别是 targetLabelKey 与
// sourceLabelKey 对应的名称。
func requireSameDBLabels(t *testing.T, failure *i18n.Error, targetLabelKey, sourceLabelKey string) {
	t.Helper()

	for param, labelKey := range map[string]string{"TargetLabel": targetLabelKey, "SourceLabel": sourceLabelKey} {
		if want := i18n.Translate(i18n.DefaultLang, labelKey, nil); failure.Params[param] != want {
			t.Errorf("错误里的 %s = %v，want %v", param, failure.Params[param], want)
		}
	}
}

// requireSameDBError 断言 err 是 same_db 错误：它指出 targetLabelKey 与 sourceLabelKey 对应的两个库是同一个
// 库，错误里带着源库与目标库的连接标识。
func requireSameDBError(t *testing.T, err error, targetLabelKey, sourceLabelKey string) {
	t.Helper()

	sameDB := requireI18nError(t, err, i18n.MsgDBMigrateSameDB)
	requireSameDBLabels(t, sameDB, targetLabelKey, sourceLabelKey)
	sourceID, _ := sameDB.Params["SourceID"].(string)
	targetID, _ := sameDB.Params["TargetID"].(string)
	if sourceID == "" || sourceID != targetID {
		t.Errorf("错误里的连接标识：源=%q，目标=%q，want 两个相同的非空标识", sourceID, targetID)
	}
	for lang, want := range map[string]string{i18n.LangZh: "同一个数据库", i18n.LangEn: "same database"} {
		if message := sameDB.TranslateLocalized(lang); !strings.Contains(message, want) {
			t.Errorf("%s 的同库错误信息 = %q，其中没有 %q", lang, message, want)
		}
	}
}

// TestEnsureTargetEmptyCheckRunsBeforeSchemaBuilt 空库检查在目标库被改动之前执行：目标库里还没有任何
// 表时判为空库；只建了一部分表时，尚未建出的表不算有数据，有数据的表才让检查不通过。
func TestEnsureTargetEmptyCheckRunsBeforeSchemaBuilt(t *testing.T) {
	ctx := context.Background()
	fresh := openTargetEmptyTestDB(t, "fresh", func(*dbstore.Handle) error { return nil })
	if err := ensureTargetMainDBEmptyOrForce(ctx, fresh, false); err != nil {
		t.Errorf("尚未建表的目标主库应判为空库，得到 %v", err)
	}
	if err := ensureTargetLogDBEmptyOrForce(ctx, fresh, false); err != nil {
		t.Errorf("尚未建表的目标日志库应判为空库，得到 %v", err)
	}

	partial := openTargetEmptyTestDB(t, "partial", func(db *dbstore.Handle) error {
		return db.AutoMigrate(&logstore.Log{}, &passkeystore.PasskeyCredential{})
	})
	if err := ensureTargetLogDBEmptyOrForce(ctx, partial, false); err != nil {
		t.Errorf("目标库里的日志表没有数据，应判为空库，得到 %v", err)
	}
	seedGuardRows(t, partial, &passkeystore.PasskeyCredential{}, 2)
	if err := ensureTargetLogDBEmptyOrForce(ctx, partial, false); err != nil {
		t.Errorf("目标库里的日志表没有数据，应判为空库，得到 %v", err)
	}
	err := ensureTargetMainDBEmptyOrForce(ctx, partial, false)
	requireNotEmptyError(t, err, i18n.MsgDBMigrateTargetMainNotEmpty, "passkey_credentials")
}

// TestReadyTargetMainDBRejectsNonEmptyTargetBeforeDDL 数据库预迁移与同类型迁移共用的目标主库就绪步骤：
// 目标主库里有数据而未带 Force 时返回目标主库非空的错误，目标库的结构与数据不变，也没有版本表；带 Force 时
// 不检查空库，目标库里属于本应用的表（应用表与版本表）删除后做全新安装：全部的表与索引齐全，原有数据不在，
// 版本表记录的是全新库。不属于本应用的表不在清空之列，它的结构与数据保持不变。
func TestReadyTargetMainDBRejectsNonEmptyTargetBeforeDDL(t *testing.T) {
	ctx := context.Background()
	target := openTargetEmptyTestDB(t, "main", func(db *dbstore.Handle) error {
		return db.AutoMigrate(&userstore.User{}, &logstore.Log{})
	})
	if err := target.Exec("CREATE TABLE ? (? integer primary key, ? text)", clause.Table{Name: "unrelated_table"}, clause.Column{Name: "id"}, clause.Column{Name: "note"}).Error; err != nil {
		t.Fatalf("建不属于本应用的表失败: %v", err)
	}
	if err := target.Exec("INSERT INTO ? (?, ?) VALUES (1, 'keep')", clause.Table{Name: "unrelated_table"}, clause.Column{Name: "id"}, clause.Column{Name: "note"}).Error; err != nil {
		t.Fatalf("写入不属于本应用的表失败: %v", err)
	}
	seedGuardRows(t, target, &userstore.User{}, 3)
	armIndexTrigger(t, target, &userstore.User{}, "idx_users_created_at")
	before := snapshotTarget(t, target, mainDBModels())

	err := readyTargetMainDB(ctx, copyTestHandle(target), false, targetMainTracks)

	requireNotEmptyError(t, err, i18n.MsgDBMigrateTargetMainNotEmpty, "users")
	requireSameSnapshot(t, "目标主库", before, snapshotTarget(t, target, mainDBModels()))
	assertNoVersionTable(t, copyTestHandle(target), dbschema.TrackMain)

	if err := readyTargetMainDB(ctx, copyTestHandle(target), true, targetMainTracks); err != nil {
		t.Fatalf("带 Force 时目标主库就绪失败: %v", err)
	}
	for _, model := range mainDBModels() {
		if !target.Migrator().HasTable(model) {
			t.Errorf("带 Force 时全新安装应建出表 %T", model)
		}
		assertIndexesComplete(t, target, model)
	}
	if rows := targetRows(t, target, &userstore.User{}); rows != 0 {
		t.Errorf("带 Force 时就绪之后 users 的行数 = %d，want 0", rows)
	}
	if !target.Migrator().HasTable("unrelated_table") {
		t.Fatal("带 Force 时不属于本应用的表应保持不动，unrelated_table 已不在")
	}
	var note string
	if err := target.Raw("SELECT ? FROM ? WHERE ? = 1", clause.Column{Name: "note"}, clause.Table{Name: "unrelated_table"}, clause.Column{Name: "id"}).Scan(&note).Error; err != nil {
		t.Fatalf("读取不属于本应用的表失败: %v", err)
	}
	if note != "keep" {
		t.Errorf("带 Force 时 unrelated_table 里原有的数据 = %q，want keep", note)
	}
	requireFreshTargetMain(t, copyTestHandle(target), dialect.SQLite)
}

// TestReadyTargetMainDBForceDropsVersionTable 带 Force 的目标主库里原有的版本表一并删除、由全新安装重新建出：
// 未带 Force 时按存量库准备的目标主库（版本表里有基线行）带 Force 再准备一次之后，两条轨道的版本行都是全新库
// 的那几行，没有基线行，原有数据不在。
func TestReadyTargetMainDBForceDropsVersionTable(t *testing.T) {
	ctx := context.Background()
	target := openTargetEmptyTestDB(t, "main", func(db *dbstore.Handle) error {
		return db.AutoMigrate(&userstore.User{})
	})
	if err := readyTargetMainDB(ctx, copyTestHandle(target), false, targetMainTracks); err != nil {
		t.Fatalf("未带 Force 时目标主库就绪失败: %v", err)
	}
	for _, track := range []dbschema.Track{dbschema.TrackMain, dbschema.TrackLog} {
		assertVersionRows(t, copyTestHandle(target), track, dialect.SQLite, legacyRows(track))
	}
	seedGuardRows(t, target, &userstore.User{}, 3)

	if err := readyTargetMainDB(ctx, copyTestHandle(target), true, targetMainTracks); err != nil {
		t.Fatalf("带 Force 时目标主库就绪失败: %v", err)
	}

	if rows := targetRows(t, target, &userstore.User{}); rows != 0 {
		t.Errorf("带 Force 时就绪之后 users 的行数 = %d，want 0", rows)
	}
	requireFreshTargetMain(t, copyTestHandle(target), dialect.SQLite)
}

// TestReadyTargetMainDBReturnsDropTableError 带 Force 时清空目标主库出错：返回「目标主库建表/迁移失败」错误，
// 本地化之后的信息里带着出错的表名与原因，原因也保持在错误链里；全新安装没有执行，删除失败的表连同它的数据
// 留在库里，库里没有版本表。
func TestReadyTargetMainDBReturnsDropTableError(t *testing.T) {
	ctx := context.Background()
	initGuardI18n(t)
	target := openTargetEmptyTestDB(t, "main", func(db *dbstore.Handle) error {
		return db.AutoMigrate(&userstore.User{})
	})
	seedGuardRows(t, target, &userstore.User{}, 3)
	failFirstStatementContaining(t, target, "DROP TABLE IF EXISTS `users`")

	err := readyTargetMainDB(ctx, copyTestHandle(target), true, targetMainTracks)

	if !errors.Is(err, errTargetFault) {
		t.Fatalf("清空目标库出错时应返回带注入错误的错误，得到 %v", err)
	}
	var failure *i18n.Error
	if !errors.As(err, &failure) || failure.Key != i18n.MsgDBMigrateSchemaTargetMainFail {
		t.Fatalf("清空目标库出错时应报 %s，得到 %v", i18n.MsgDBMigrateSchemaTargetMainFail, err)
	}
	if message := failure.TranslateLocalized(i18n.DefaultLang); !strings.Contains(message, "users") {
		t.Errorf("错误信息 %q 里没有出错的表名 users", message)
	}
	if !target.Migrator().HasTable(&userstore.User{}) {
		t.Error("删除失败的表 users 不应消失")
	}
	if rows := targetRows(t, target, &userstore.User{}); rows != 3 {
		t.Errorf("清空出错之后 users 的行数 = %d，want 3", rows)
	}
	assertNoVersionTable(t, copyTestHandle(target), dbschema.TrackMain)
}

// TestReadyTargetMainDBRejectsDataInLegacyTables 目标主库的应用表都是空的、对账迁移会删除或改名的旧表里有数据时，目标
// 主库就绪步骤（readyTargetMainDB）按下面的规则处理：
//   - 未带 Force、旧表里有数据：空库检查拒绝，错误是「目标主库不是空库」，信息里写明是哪几张旧表里有数据、可以开启
//     强制覆盖；应用表的结构、旧表与数据原样未动，库里没有版本表；
//   - 未带 Force、旧表里没有数据：空库检查通过。库里有应用表，全新安装按存量库执行，留下基线行；对账迁移把旧表
//     minimax_voices 改名为 voices、删除已下线 OAuth 的两张表；
//   - 带 Force：不检查旧表，应用表删除后全新安装，旧表连同其中的数据保持不动，版本表记录的是全新库。
func TestReadyTargetMainDBRejectsDataInLegacyTables(t *testing.T) {
	ctx := context.Background()
	legacyTables := []string{"custom_oauth_providers", "minimax_voices", "user_oauth_bindings"}

	t.Run("未带 Force、旧表里有数据", func(t *testing.T) {
		target := openLegacyInstanceTargetTestDB(t, "legacy-tables-with-rows", true)
		armIndexTrigger(t, target, &userstore.User{}, "idx_users_created_at")
		before := snapshotTarget(t, target, mainDBModels())

		err := readyTargetMainDB(ctx, copyTestHandle(target), false, targetMainTracks)

		requireNotEmptyError(t, err, i18n.MsgDBMigrateTargetMainNotEmpty, legacyTables...)
		requireSameSnapshot(t, "未带 Force 的目标主库", before, snapshotTarget(t, target, mainDBModels()))
		assertLegacyTableRowsKept(t, target)
		assertNoVersionTable(t, copyTestHandle(target), dbschema.TrackMain)
	})

	t.Run("未带 Force、旧表里没有数据", func(t *testing.T) {
		target := openLegacyInstanceTargetTestDB(t, "legacy-tables-without-rows", false)

		if err := readyTargetMainDB(ctx, copyTestHandle(target), false, targetMainTracks); err != nil {
			t.Fatalf("旧表里没有数据的目标主库应通过空库检查并完成就绪，得到 %v", err)
		}

		assertVersionRows(t, copyTestHandle(target), dbschema.TrackMain, dialect.SQLite, legacyRows(dbschema.TrackMain))
		if target.Migrator().HasTable(legacyMinimaxVoicesTable) || !target.Migrator().HasTable(voicesTable) {
			t.Errorf("对账迁移应把旧表 %s 改名为 %s", legacyMinimaxVoicesTable, voicesTable)
		}
		for _, table := range dbcleanup.RemovedOAuthTables {
			if target.Migrator().HasTable(table) {
				t.Errorf("对账迁移应删除已下线 OAuth 的表 %s", table)
			}
		}
	})

	t.Run("带 Force", func(t *testing.T) {
		target := openLegacyInstanceTargetTestDB(t, "legacy-tables-force", true)

		if err := readyTargetMainDB(ctx, copyTestHandle(target), true, targetMainTracks); err != nil {
			t.Fatalf("带 Force 时目标主库就绪失败: %v", err)
		}

		assertLegacyTableRowsKept(t, target)
		requireFreshTargetMain(t, copyTestHandle(target), dialect.SQLite)
	})
}

// TestReadyTargetLogDBRejectsNonEmptyTargetBeforeDDL 独立的日志目标库的规则同目标主库，全新安装执行的是
// 日志库轨道；带 Force 时库里的应用表与版本表删除，不属于本应用的表连同它的数据保持不动。
func TestReadyTargetLogDBRejectsNonEmptyTargetBeforeDDL(t *testing.T) {
	ctx := context.Background()
	mainDB := openFreshTargetMain(t, "main-of-log")
	target := openTargetEmptyTestDB(t, "log", freshTargetLog(mainDB))
	if err := target.Exec("CREATE TABLE ? (? integer primary key, ? text)", clause.Table{Name: "unrelated_table"}, clause.Column{Name: "id"}, clause.Column{Name: "note"}).Error; err != nil {
		t.Fatalf("建不属于本应用的表失败: %v", err)
	}
	if err := target.Exec("INSERT INTO ? (?, ?) VALUES (1, 'keep')", clause.Table{Name: "unrelated_table"}, clause.Column{Name: "id"}, clause.Column{Name: "note"}).Error; err != nil {
		t.Fatalf("写入不属于本应用的表失败: %v", err)
	}
	seedGuardRows(t, target, &logstore.Log{}, 3)
	armIndexTrigger(t, target, &logstore.Log{}, "idx_created_at_type")
	models := []any{&logstore.Log{}}
	before := snapshotTarget(t, target, models)

	err := readyTargetLogDB(ctx, copyTestHandle(target), mainDB, false)

	requireNotEmptyError(t, err, i18n.MsgDBMigrateTargetLogNotEmpty, "logs")
	requireSameSnapshot(t, "目标日志库", before, snapshotTarget(t, target, models))
	assertVersionRows(t, copyTestHandle(target), dbschema.TrackLog, dialect.SQLite, freshRows(dbschema.TrackLog))

	if err := readyTargetLogDB(ctx, copyTestHandle(target), mainDB, true); err != nil {
		t.Fatalf("带 Force 时目标日志库就绪失败: %v", err)
	}
	assertIndexesComplete(t, target, &logstore.Log{})
	if rows := targetRows(t, target, &logstore.Log{}); rows != 0 {
		t.Errorf("带 Force 时就绪之后 logs 的行数 = %d，want 0", rows)
	}
	var note string
	if err := target.Raw("SELECT ? FROM ? WHERE ? = 1", clause.Column{Name: "note"}, clause.Table{Name: "unrelated_table"}, clause.Column{Name: "id"}).Scan(&note).Error; err != nil {
		t.Fatalf("读取不属于本应用的表失败: %v", err)
	}
	if note != "keep" {
		t.Errorf("带 Force 时 unrelated_table 里的数据 = %q，want keep", note)
	}
	requireFreshTargetLog(t, copyTestHandle(target), dialect.SQLite)
}

// TestSameTypeTargetRejectsNonEmptyTargetBeforeDDL 同类型迁移的目标主库在通过同库校验之后，先做空库
// 检查、后就绪：未带 Force 时非空的目标主库被拒绝，结构与数据不变；带 Force 时目标库清空后全新安装。
func TestSameTypeTargetRejectsNonEmptyTargetBeforeDDL(t *testing.T) {
	ctx := context.Background()
	target := openTargetEmptyTestDB(t, "same-type-main", func(db *dbstore.Handle) error {
		return db.AutoMigrate(&userstore.User{}, &logstore.Log{})
	})
	seedGuardRows(t, target, &userstore.User{}, 3)
	armIndexTrigger(t, target, &userstore.User{}, "idx_users_created_at")
	before := snapshotTarget(t, target, mainDBModels())

	params := DBSameTypeMigrateStartParams{}
	job := newDBSameTypeMigrateJob("", infradb.DatabaseTypeMySQL, params)
	err := prepareSameTypeTargetMainDBAfterCheck(ctx, job, copyTestHandle(target), params)

	requireNotEmptyError(t, err, i18n.MsgDBMigrateTargetMainNotEmpty, "users")
	requireSameSnapshot(t, "目标主库", before, snapshotTarget(t, target, mainDBModels()))

	forceParams := DBSameTypeMigrateStartParams{Force: true}
	forceJob := newDBSameTypeMigrateJob("", infradb.DatabaseTypeMySQL, forceParams)
	if err := prepareSameTypeTargetMainDBAfterCheck(ctx, forceJob, copyTestHandle(target), forceParams); err != nil {
		t.Fatalf("带 Force 时目标主库就绪失败: %v", err)
	}
	for _, model := range mainDBModels() {
		if !target.Migrator().HasTable(model) {
			t.Errorf("带 Force 时全新安装应建出表 %T", model)
		}
	}
	if rows := targetRows(t, target, &userstore.User{}); rows != 0 {
		t.Errorf("带 Force 时就绪之后 users 的行数 = %d，want 0", rows)
	}
	requireFreshTargetMain(t, copyTestHandle(target), dialect.SQLite)
}

// TestTargetMainInstallTracksWithoutSeparateLogTarget 日志数据写入目标主库所在的库时，目标主库全新安装执行主库轨道与
// 日志库轨道（targetMainTracks）：不迁移日志（这时不看日志目标库的连接串）、没有单独给出日志目标库、日志目标库的
// 连接串与目标主库相同。迁移日志而日志目标库的连接串无法识别时返回错误，类型与目标主库不同时返回「目标日志库类型
// 必须与目标主库一致」的错误。这些情形都不连接日志目标库；目标主库的句柄在这里是一个 SQLite 连接。
func TestTargetMainInstallTracksWithoutSeparateLogTarget(t *testing.T) {
	initGuardI18n(t)
	targetMain := copyTestHandle(openTargetEmptyTestDB(t, "tracks", func(*dbstore.Handle) error { return nil }))
	const (
		targetType = infradb.DatabaseTypePostgreSQL
		mainDSN    = "postgres://user@host:5432/target"
	)
	for _, c := range []struct {
		name         string
		targetLogDSN string
		includeLogs  bool
	}{
		{name: "不迁移日志", targetLogDSN: "无法识别的连接串", includeLogs: false},
		{name: "没有单独给出日志目标库", targetLogDSN: "", includeLogs: true},
		{name: "日志目标库的连接串与目标主库相同", targetLogDSN: " " + mainDSN + " ", includeLogs: true},
	} {
		tracks, err := targetMainInstallTracks(targetMain, targetType, " "+mainDSN+" ", c.targetLogDSN, c.includeLogs)
		if err != nil {
			t.Errorf("%s：应得到两条轨道，得到错误 %v", c.name, err)
			continue
		}
		if !slices.Equal(tracks, targetMainTracks) {
			t.Errorf("%s：目标主库全新安装执行的轨道 = %v，want %v", c.name, tracks, targetMainTracks)
		}
	}

	if _, err := targetMainInstallTracks(targetMain, targetType, mainDSN, "无法识别的连接串", true); err == nil {
		t.Error("迁移日志而日志目标库的连接串无法识别时应返回错误")
	}
	_, err := targetMainInstallTracks(targetMain, targetType, mainDSN, "mysql://user@host/logs", true)
	_ = requireI18nError(t, err, i18n.MsgDBMigrateTargetLogTypeMismatch)
}

// TestCheckNotSameDBSkipsSQLiteSource 源库为 SQLite 时不比较连接标识：两个连接都是 nil 也照常通过。
func TestCheckNotSameDBSkipsSQLiteSource(t *testing.T) {
	job := newDBPreMigrateJob("", infradb.DatabaseTypeSQLite, infradb.DatabaseTypeMySQL, DBPreMigrateStartParams{})
	if err := checkNotSameDB(job, nil, infradb.DatabaseTypeSQLite, nil, infradb.DatabaseTypeMySQL,
		i18n.MsgDBMigrateMainLabel, i18n.MsgDBMigrateMainLabel); err != nil {
		t.Errorf("SQLite 源库不做同库比较，得到 %v", err)
	}
	if got := job.snapshot().Logs; len(got) != 0 {
		t.Errorf("不做比较时不记同库校验的日志，得到 %v", got)
	}
}

// TestCheckNotSameDBFailsWhenIdentityUnavailable 源库或目标库的连接标识取不到时拒绝继续，返回列出
// 两侧原因的校验失败错误。这里让一个 SQLite 连接冒充 MySQL 连接，它的连接标识查询必然出错。
func TestCheckNotSameDBFailsWhenIdentityUnavailable(t *testing.T) {
	initGuardI18n(t)
	handle := openTargetEmptyTestDB(t, "identity", func(*dbstore.Handle) error { return nil })
	job := newDBPreMigrateJob("", infradb.DatabaseTypeMySQL, infradb.DatabaseTypeMySQL, DBPreMigrateStartParams{})

	err := checkNotSameDB(job, handle, infradb.DatabaseTypeMySQL, handle, infradb.DatabaseTypeMySQL,
		i18n.MsgDBMigrateMainLabel, i18n.MsgDBMigrateMainLabel)

	failure := requireI18nError(t, err, i18n.MsgDBMigrateVerifySameDBFail)
	requireSameDBLabels(t, failure, i18n.MsgDBMigrateMainLabel, i18n.MsgDBMigrateMainLabel)
	if failure.Params["SourceErr"] == nil || failure.Params["TargetErr"] == nil {
		t.Errorf("校验失败错误应列出两侧的原因：%v", failure.Params)
	}
}

// TestTargetChecksCompareBothSources 目标库的同库校验覆盖两个源库：目标主库依次与源主库、源日志库比较，独立的
// 目标日志库依次与源日志库、源主库比较，错误信息指出的是实际比较的那两个库。这里让一个 SQLite 连接冒充
// MySQL 连接：它的连接标识取不到，与它比较时就报出校验失败；另一个源库按 SQLite 给出，不做比较。
func TestTargetChecksCompareBothSources(t *testing.T) {
	initGuardI18n(t)
	handle := openTargetEmptyTestDB(t, "identity", func(*dbstore.Handle) error { return nil })
	job := newDBPreMigrateJob("", infradb.DatabaseTypeSQLite, infradb.DatabaseTypeMySQL, DBPreMigrateStartParams{})
	const mysql, sqlite = infradb.DatabaseTypeMySQL, infradb.DatabaseTypeSQLite

	sources := migrateSources{main: handle, mainType: sqlite, log: handle, logType: mysql}
	err := checkTargetMainDBNotSource(job, sources, handle, mysql)
	requireSameDBLabels(t, requireI18nError(t, err, i18n.MsgDBMigrateVerifySameDBFail),
		i18n.MsgDBMigrateMainLabel, i18n.MsgDBMigrateLogLabel)

	sources = migrateSources{main: handle, mainType: mysql, log: handle, logType: sqlite}
	err = checkTargetLogDBNotSource(job, sources, handle, mysql)
	requireSameDBLabels(t, requireI18nError(t, err, i18n.MsgDBMigrateVerifySameDBFail),
		i18n.MsgDBMigrateLogLabel, i18n.MsgDBMigrateMainLabel)

	// 两个源库都是 SQLite 时两次比较都不做，校验通过，也不记同库校验的日志。
	sources = migrateSources{main: handle, mainType: sqlite, log: handle, logType: sqlite}
	if err := checkTargetMainDBNotSource(job, sources, handle, mysql); err != nil {
		t.Errorf("源库都是 SQLite 时不做同库比较，目标主库的校验得到 %v", err)
	}
	if err := checkTargetLogDBNotSource(job, sources, handle, mysql); err != nil {
		t.Errorf("源库都是 SQLite 时不做同库比较，目标日志库的校验得到 %v", err)
	}
	if got := job.snapshot().Logs; len(got) != 0 {
		t.Errorf("不做比较时不记同库校验的日志，得到 %v", got)
	}
}

// TestSameDBIdentityTypes 同库判定时两侧连接标识的取法：类型相同时各按这种类型取；两侧同属
// PostgreSQL 系而只有一侧是 openGauss 时都按 openGauss 取；其余组合各按自己的类型取。
func TestSameDBIdentityTypes(t *testing.T) {
	type pair struct{ source, target string }
	for _, c := range []struct {
		pair
		want pair
	}{
		{pair: pair{infradb.DatabaseTypeMySQL, infradb.DatabaseTypeMySQL}, want: pair{infradb.DatabaseTypeMySQL, infradb.DatabaseTypeMySQL}},
		{pair: pair{infradb.DatabaseTypePostgreSQL, infradb.DatabaseTypePostgreSQL}, want: pair{infradb.DatabaseTypePostgreSQL, infradb.DatabaseTypePostgreSQL}},
		{pair: pair{infradb.DatabaseTypePostgreSQL, infradb.DatabaseTypeKingbase}, want: pair{infradb.DatabaseTypePostgreSQL, infradb.DatabaseTypeKingbase}},
		{pair: pair{infradb.DatabaseTypeKingbase, infradb.DatabaseTypePostgreSQL}, want: pair{infradb.DatabaseTypeKingbase, infradb.DatabaseTypePostgreSQL}},
		{pair: pair{infradb.DatabaseTypePostgreSQL, infradb.DatabaseTypeOpenGauss}, want: pair{infradb.DatabaseTypeOpenGauss, infradb.DatabaseTypeOpenGauss}},
		{pair: pair{infradb.DatabaseTypeOpenGauss, infradb.DatabaseTypePostgreSQL}, want: pair{infradb.DatabaseTypeOpenGauss, infradb.DatabaseTypeOpenGauss}},
		{pair: pair{infradb.DatabaseTypeKingbase, infradb.DatabaseTypeOpenGauss}, want: pair{infradb.DatabaseTypeOpenGauss, infradb.DatabaseTypeOpenGauss}},
		{pair: pair{infradb.DatabaseTypeOpenGauss, infradb.DatabaseTypeKingbase}, want: pair{infradb.DatabaseTypeOpenGauss, infradb.DatabaseTypeOpenGauss}},
		{pair: pair{infradb.DatabaseTypeOpenGauss, infradb.DatabaseTypeOpenGauss}, want: pair{infradb.DatabaseTypeOpenGauss, infradb.DatabaseTypeOpenGauss}},
		{pair: pair{infradb.DatabaseTypeMySQL, infradb.DatabaseTypeOpenGauss}, want: pair{infradb.DatabaseTypeMySQL, infradb.DatabaseTypeOpenGauss}},
		{pair: pair{infradb.DatabaseTypeOpenGauss, infradb.DatabaseTypeDM}, want: pair{infradb.DatabaseTypeOpenGauss, infradb.DatabaseTypeDM}},
	} {
		source, target := sameDBIdentityTypes(c.source, c.target)
		if source != c.want.source || target != c.want.target {
			t.Errorf("sameDBIdentityTypes(%s, %s) = (%s, %s)，want (%s, %s)", c.source, c.target, source, target, c.want.source, c.want.target)
		}
	}
}
