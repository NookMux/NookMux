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
	"github.com/NookMux/NookMux/internal/store/log"
	passkeystore "github.com/NookMux/NookMux/internal/store/passkey"
	"github.com/NookMux/NookMux/internal/store/user"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"
)

// 本文件在内存 SQLite 上固定迁移目标库的检查顺序。目标库先通过检查、之后才建图：
//   - 空库检查在建图之前执行，目标库尚未建出的表不算有数据（TestEnsureTargetEmptyCheckRunsBeforeSchemaBuilt）；
//   - 目标库不是空库而又未带 Force 时，同类型迁移与数据库预迁移共用的就绪步骤在建图之前拒绝，
//     目标库的结构与数据不变；带 Force 时不检查空库，直接建图（TestReadyTarget*RejectsNonEmptyTargetBeforeDDL、
//     TestSameTypeTargetRejectsNonEmptyTargetBeforeDDL）；
//   - 同库判定对 SQLite 源库不做比较，其余源库取不到连接标识时拒绝继续（TestCheckNotSameDB*）。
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

// armIndexTrigger 删除 handle 上 model 声明的普通索引 name，并确认它已不在。建图会把它建回来：
// 检查之后它仍然不在，就说明目标库上没有执行建图。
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

// requireSameDBError 断言 err 是 same_db 错误，指出的是 labelKey 对应的那一个库，错误里带着源库
// 与目标库的连接标识。
func requireSameDBError(t *testing.T, err error, labelKey string) {
	t.Helper()

	var sameDB *i18n.Error
	if !errors.As(err, &sameDB) || sameDB.Key != i18n.MsgDBMigrateSameDB {
		t.Fatalf("目标库与源库是同一个库，应报 %s，得到 %v", i18n.MsgDBMigrateSameDB, err)
	}
	if err := i18n.Init(); err != nil {
		t.Fatalf("i18n.Init 失败: %v", err)
	}
	want := i18n.Translate(i18n.DefaultLang, labelKey, nil)
	if got := sameDB.Params["Label"]; got != want {
		t.Errorf("错误指出的是 %v，want %v", got, want)
	}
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

// TestEnsureTargetEmptyCheckRunsBeforeSchemaBuilt 空库检查在目标库建图之前执行：目标库里还没有任何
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
// 目标主库里有数据而未带 Force 时返回目标主库非空的错误，目标库的结构与数据不变；带 Force 时不检查
// 空库，建图补齐全部的表与索引，原有数据保留。
func TestReadyTargetMainDBRejectsNonEmptyTargetBeforeDDL(t *testing.T) {
	ctx := context.Background()
	target := openTargetEmptyTestDB(t, "main", func(db *dbstore.Handle) error {
		return db.AutoMigrate(&userstore.User{}, &logstore.Log{})
	})
	seedGuardRows(t, target, &userstore.User{}, 3)
	armIndexTrigger(t, target, &userstore.User{}, "idx_users_created_at")
	before := snapshotTarget(t, target, mainDBModels())

	err := readyTargetMainDB(ctx, copyTestHandle(target), false)

	requireNotEmptyError(t, err, i18n.MsgDBMigrateTargetMainNotEmpty, "users")
	requireSameSnapshot(t, "目标主库", before, snapshotTarget(t, target, mainDBModels()))

	if err := readyTargetMainDB(ctx, copyTestHandle(target), true); err != nil {
		t.Fatalf("带 Force 时目标主库就绪失败: %v", err)
	}
	for _, model := range mainDBModels() {
		if !target.Migrator().HasTable(model) {
			t.Errorf("带 Force 时建图应建出表 %T", model)
		}
		assertIndexesComplete(t, target, model)
	}
	if rows := targetRows(t, target, &userstore.User{}); rows != 3 {
		t.Errorf("建图之后 users 的行数 = %d，want 3", rows)
	}
}

// TestReadyTargetLogDBRejectsNonEmptyTargetBeforeDDL 独立的日志目标库的规则同目标主库。
func TestReadyTargetLogDBRejectsNonEmptyTargetBeforeDDL(t *testing.T) {
	ctx := context.Background()
	target := openTargetEmptyTestDB(t, "log", autoMigrateTargetLogSchema)
	seedGuardRows(t, target, &logstore.Log{}, 3)
	armIndexTrigger(t, target, &logstore.Log{}, "idx_created_at_type")
	models := []any{&logstore.Log{}}
	before := snapshotTarget(t, target, models)

	err := readyTargetLogDB(ctx, copyTestHandle(target), false)

	requireNotEmptyError(t, err, i18n.MsgDBMigrateTargetLogNotEmpty, "logs")
	requireSameSnapshot(t, "目标日志库", before, snapshotTarget(t, target, models))

	if err := readyTargetLogDB(ctx, copyTestHandle(target), true); err != nil {
		t.Fatalf("带 Force 时目标日志库就绪失败: %v", err)
	}
	assertIndexesComplete(t, target, &logstore.Log{})
	if rows := targetRows(t, target, &logstore.Log{}); rows != 3 {
		t.Errorf("建图之后 logs 的行数 = %d，want 3", rows)
	}
}

// TestSameTypeTargetRejectsNonEmptyTargetBeforeDDL 同类型迁移的目标主库在通过同库校验之后，先做空库
// 检查、后建图：未带 Force 时非空的目标主库被拒绝，结构与数据不变。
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
			t.Errorf("带 Force 时建图应建出表 %T", model)
		}
	}
}

// TestCheckNotSameDBSkipsSQLiteSource 源库为 SQLite 时不比较连接标识：两个连接都是 nil 也照常通过。
func TestCheckNotSameDBSkipsSQLiteSource(t *testing.T) {
	job := newDBPreMigrateJob("", infradb.DatabaseTypeSQLite, infradb.DatabaseTypeMySQL, DBPreMigrateStartParams{})
	if err := checkNotSameDB(job, nil, infradb.DatabaseTypeSQLite, nil, infradb.DatabaseTypeMySQL, i18n.MsgDBMigrateMainLabel); err != nil {
		t.Errorf("SQLite 源库不做同库比较，得到 %v", err)
	}
	if got := job.snapshot().Logs; len(got) != 0 {
		t.Errorf("不做比较时不记同库校验的日志，得到 %v", got)
	}
}

// TestCheckNotSameDBFailsWhenIdentityUnavailable 源库或目标库的连接标识取不到时拒绝继续，返回列出
// 两侧原因的校验失败错误。这里让一个 SQLite 连接冒充 MySQL 连接，它的连接标识查询必然出错。
func TestCheckNotSameDBFailsWhenIdentityUnavailable(t *testing.T) {
	handle := openTargetEmptyTestDB(t, "identity", func(*dbstore.Handle) error { return nil })
	job := newDBPreMigrateJob("", infradb.DatabaseTypeMySQL, infradb.DatabaseTypeMySQL, DBPreMigrateStartParams{})

	err := checkNotSameDB(job, handle, infradb.DatabaseTypeMySQL, handle, infradb.DatabaseTypeMySQL, i18n.MsgDBMigrateMainLabel)

	var failure *i18n.Error
	if !errors.As(err, &failure) || failure.Key != i18n.MsgDBMigrateVerifySameDBFail {
		t.Fatalf("连接标识取不到时应报 %s，得到 %v", i18n.MsgDBMigrateVerifySameDBFail, err)
	}
	if failure.Params["SourceErr"] == nil || failure.Params["TargetErr"] == nil {
		t.Errorf("校验失败错误应列出两侧的原因：%v", failure.Params)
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
