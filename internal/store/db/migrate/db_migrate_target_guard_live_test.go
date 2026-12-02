package dbmigrate

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/NookMux/NookMux/internal/i18n"
	infradb "github.com/NookMux/NookMux/internal/infra/db"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	"github.com/NookMux/NookMux/internal/store/log"
	"github.com/NookMux/NookMux/internal/store/storetest"
	"github.com/NookMux/NookMux/internal/store/user"
	"gorm.io/gorm"
)

// 本文件在真实数据库上验证迁移目标库的检查，与 db_migrate_target_guard_test.go 共用数据准备与断言：
//   - TestLivePremigrateRejectsTargetSameAsSource：数据库预迁移的目标库填成源库本身时，不论是否带
//     Force 都报同库错误，源库的结构与数据不变。同一个库经两种类型标签连接（金仓实例同时接受
//     kingbase:// 与 postgres:// 连接）；
//   - TestLivePremigrateRejectsNonEmptyTargetBeforeDDL：另一种数据库作目标库，空库通过检查后建图；
//     有数据而未带 Force 时被拒绝，结构与数据不变；带 Force 时才建图；
//   - TestLiveSameDBCheckAcrossPGFamilyLabels：PostgreSQL 系各库之间两两判定为不同的库；
//   - TestLiveSameTypeTargetRejectsNonEmptyBeforeDDL：同类型迁移的目标主库先查空库、后建图。
//
// 前三个用例往当前库之外的数据库写入数据，由 NOOKMUX_TEST_CROSS_KINDS=1 打开。

// requireCrossKinds 要求设置 NOOKMUX_TEST_CROSS_KINDS=1：用例会往当前库之外的数据库写入数据。
func requireCrossKinds(t *testing.T) {
	t.Helper()

	if os.Getenv(copyLiveCrossKindsEnv) != "1" {
		t.Skipf("未设置 %s=1，跳过写入其它数据库的目标库检查测试", copyLiveCrossKindsEnv)
	}
}

// guardTarget 找出种类为 kind 的数据库：当前库，或进程内可用的其它数据库。
func guardTarget(t *testing.T, kind storetest.Kind) (storetest.Target, bool) {
	t.Helper()

	if current := storetest.Current(t); current.Kind == kind {
		return current, true
	}
	for _, peer := range storetest.Peers(t) {
		if peer.Kind == kind {
			return peer, true
		}
	}
	return storetest.Target{}, false
}

// guardDBType 给出 target 按 DSN 识别出的类型；SQLite 不通过 DSN 表达，类型是 sqlite。
func guardDBType(t *testing.T, target storetest.Target) string {
	t.Helper()

	if target.Kind == storetest.KindSQLite {
		return infradb.DatabaseTypeSQLite
	}
	dbType, err := infradb.ParseDBTypeFromDSN(target.DSN)
	if err != nil {
		t.Fatalf("识别 %s 库的类型失败: %v", target.Kind, err)
	}
	return dbType
}

// guardOpenTarget 按迁移目标库的方式打开 target，并清空其中全部数据表；测试结束时再清空一次并关闭。
func guardOpenTarget(t *testing.T, target storetest.Target) *dbstore.Handle {
	t.Helper()

	handle, err := openDBByType(target.DSN, guardDBType(t, target))
	if err != nil {
		t.Fatalf("打开 %s 库失败: %v", target.Kind, err)
	}
	storetest.DropAllTables(t, handle.DB)
	t.Cleanup(func() {
		storetest.DropAllTables(t, handle.DB)
		if err := closeTarget(handle); err != nil {
			t.Errorf("关闭 %s 库失败: %v", target.Kind, err)
		}
	})
	return handle
}

// guardRelabel 把 DSN 的类型前缀换成 prefix，其余部分不变：同一个库经另一种类型标签连接时的 DSN。
func guardRelabel(dsn, prefix string) string {
	return prefix + dsn[strings.Index(dsn, "://")+3:]
}

// guardOpenRelabeled 打开 target 经 prefix 标签连接的同一个库，返回连接与这种标签的类型。测试结束时
// 只关闭连接：库里的表由打开 target 的用例负责清理。
func guardOpenRelabeled(t *testing.T, target storetest.Target, prefix string) (*dbstore.Handle, string) {
	t.Helper()

	dsn := guardRelabel(target.DSN, prefix)
	dbType, err := infradb.ParseDBTypeFromDSN(dsn)
	if err != nil {
		t.Fatalf("识别 %s 库经 %s 标签的类型失败: %v", target.Kind, prefix, err)
	}
	handle, err := openDBByType(dsn, dbType)
	if err != nil {
		t.Skipf("%s 库无法经 %s 标签连接，构造不出经两种类型标签访问的同一个库: %v", target.Kind, prefix, err)
	}
	t.Cleanup(func() {
		if err := closeTarget(handle); err != nil {
			t.Errorf("关闭 %s 库经 %s 标签的连接失败: %v", target.Kind, prefix, err)
		}
	})
	return handle, dbType
}

// requireSameDatabase 断言两个连接指向同一个库，是「目标库填成源库本身」这类用例的前提。
func requireSameDatabase(t *testing.T, source *gorm.DB, sourceType string, target *gorm.DB, targetType string) {
	t.Helper()

	sourceID, sourceErr := dbstore.GetDBIdentity(source, sourceType)
	targetID, targetErr := dbstore.GetDBIdentity(target, targetType)
	if sourceErr != nil || targetErr != nil {
		t.Fatalf("读取连接标识失败：源库 %v，目标库 %v", sourceErr, targetErr)
	}
	if sourceID != targetID {
		t.Fatalf("用例前提不成立：两个连接不是同一个库（源=%s，目标=%s）", sourceID, targetID)
	}
}

// TestLivePremigrateRejectsTargetSameAsSource 数据库预迁移的目标库填成源库本身：源库经 kingbase://
// 连接，目标库的 DSN 只是把它换成 postgres://，指向同一个金仓实例的同一个库。目标日志库与源日志库
// 相同、目标主库与源主库相同时，不论是否带 Force 都报同库错误；源库上没有执行任何 DDL，结构与
// 数据和检查之前一致。用例事先撤掉了一个模型声明的索引，建图一旦执行就会把它建回来。
func TestLivePremigrateRejectsTargetSameAsSource(t *testing.T) {
	requireCrossKinds(t)
	initGuardI18n(t)
	server, ok := guardTarget(t, storetest.KindKingbase)
	if !ok {
		t.Skip("没有金仓库可用，构造不出经两种类型标签访问的同一个库")
	}
	source := guardOpenTarget(t, server)
	sourceType := guardDBType(t, server)
	target, targetType := guardOpenRelabeled(t, server, "postgres://")
	requireSameDatabase(t, source.DB, sourceType, target.DB, targetType)

	t.Run("日志库", func(t *testing.T) {
		if err := autoMigrateTargetLogSchema(source); err != nil {
			t.Fatalf("源日志库建表失败: %v", err)
		}
		seedGuardRows(t, source.DB, &logstore.Log{}, 3)
		armIndexTrigger(t, source.DB, &logstore.Log{}, "idx_created_at_type")
		models := []any{&logstore.Log{}}
		before := snapshotTarget(t, source.DB, models)

		for _, force := range []bool{false, true} {
			job := newDBPreMigrateJob("", sourceType, targetType, DBPreMigrateStartParams{IncludeLogs: true, Force: force})
			err := prepareOpenedTargetLogDB(context.Background(), job, source.DB, sourceType, target, targetType, force)

			requireSameDBError(t, err, i18n.MsgDBMigrateLogLabel)
			requireSameSnapshot(t, fmt.Sprintf("Force=%t 时被拒绝之后的源日志库", force), before, snapshotTarget(t, source.DB, models))
		}
	})

	t.Run("主库", func(t *testing.T) {
		if err := autoMigrateTargetMainSchema(source); err != nil {
			t.Fatalf("源主库建表失败: %v", err)
		}
		seedGuardRows(t, source.DB, &userstore.User{}, 3)
		armIndexTrigger(t, source.DB, &userstore.User{}, "idx_users_created_at")
		before := snapshotTarget(t, source.DB, mainDBModels())

		for _, force := range []bool{false, true} {
			job := newDBPreMigrateJob("", sourceType, targetType, DBPreMigrateStartParams{Force: force})
			err := prepareOpenedTargetMainDB(context.Background(), job, source.DB, sourceType, target, targetType, force)

			requireSameDBError(t, err, i18n.MsgDBMigrateMainLabel)
			requireSameSnapshot(t, fmt.Sprintf("Force=%t 时被拒绝之后的源主库", force), before, snapshotTarget(t, source.DB, mainDBModels()))
		}
	})
}

// TestLivePremigrateRejectsNonEmptyTargetBeforeDDL 数据库预迁移以另一种数据库为目标库。全新的空目标库
// 通过检查并建图；目标库里有数据而未带 Force 时，同库检查通过、空库检查拒绝，目标库的结构与数据
// 原样未动；带 Force 时不检查空库，建图补齐表与索引，原有数据保留。
func TestLivePremigrateRejectsNonEmptyTargetBeforeDDL(t *testing.T) {
	requireCrossKinds(t)
	current := storetest.Boot(t)
	peers := storetest.Peers(t)
	if len(peers) == 0 {
		t.Skip("没有其它种类的数据库可用")
	}
	peer := copyLiveNextPeer(current.Kind, peers)
	source := openMainDBForSeeding(t)
	sourceType := guardDBType(t, current)
	target := guardOpenTarget(t, peer)
	targetType := guardDBType(t, peer)
	t.Logf("源库 %s，目标库 %s", current.Kind, peer.Kind)

	t.Run("主库", func(t *testing.T) {
		job := newDBPreMigrateJob("", sourceType, targetType, DBPreMigrateStartParams{})
		storetest.DropAllTables(t, target.DB)
		if err := prepareOpenedTargetMainDB(context.Background(), job, source, sourceType, target, targetType, false); err != nil {
			t.Fatalf("空的目标主库应通过检查并建图，得到 %v", err)
		}
		for _, model := range mainDBModels() {
			if !target.Migrator().HasTable(model) {
				t.Errorf("空的目标主库建图之后缺少表 %T", model)
			}
		}

		storetest.DropAllTables(t, target.DB)
		if err := target.AutoMigrate(&userstore.User{}, &logstore.Log{}); err != nil {
			t.Fatalf("准备非空的目标主库失败: %v", err)
		}
		seedGuardRows(t, target.DB, &userstore.User{}, 3)
		armIndexTrigger(t, target.DB, &userstore.User{}, "idx_users_created_at")
		before := snapshotTarget(t, target.DB, mainDBModels())

		err := prepareOpenedTargetMainDB(context.Background(), job, source, sourceType, target, targetType, false)

		requireNotEmptyError(t, err, i18n.MsgDBMigrateTargetMainNotEmpty, "users")
		requireSameSnapshot(t, "未带 Force 的目标主库", before, snapshotTarget(t, target.DB, mainDBModels()))

		forceJob := newDBPreMigrateJob("", sourceType, targetType, DBPreMigrateStartParams{Force: true})
		if err := prepareOpenedTargetMainDB(context.Background(), forceJob, source, sourceType, target, targetType, true); err != nil {
			t.Fatalf("带 Force 时目标主库应通过检查并建图，得到 %v", err)
		}
		for _, model := range mainDBModels() {
			if !target.Migrator().HasTable(model) {
				t.Errorf("带 Force 时建图之后缺少表 %T", model)
			}
		}
		assertIndexesComplete(t, target.DB, &userstore.User{})
		if rows := targetRows(t, target.DB, &userstore.User{}); rows != 3 {
			t.Errorf("带 Force 时建图之后 users 的行数 = %d，want 3", rows)
		}
	})

	t.Run("日志库", func(t *testing.T) {
		job := newDBPreMigrateJob("", sourceType, targetType, DBPreMigrateStartParams{IncludeLogs: true})
		models := []any{&logstore.Log{}}
		storetest.DropAllTables(t, target.DB)
		if err := prepareOpenedTargetLogDB(context.Background(), job, source, sourceType, target, targetType, false); err != nil {
			t.Fatalf("空的目标日志库应通过检查并建图，得到 %v", err)
		}
		if !target.Migrator().HasTable(&logstore.Log{}) {
			t.Errorf("空的目标日志库建图之后缺少 logs 表")
		}

		seedGuardRows(t, target.DB, &logstore.Log{}, 3)
		armIndexTrigger(t, target.DB, &logstore.Log{}, "idx_created_at_type")
		before := snapshotTarget(t, target.DB, models)

		err := prepareOpenedTargetLogDB(context.Background(), job, source, sourceType, target, targetType, false)

		requireNotEmptyError(t, err, i18n.MsgDBMigrateTargetLogNotEmpty, "logs")
		requireSameSnapshot(t, "未带 Force 的目标日志库", before, snapshotTarget(t, target.DB, models))

		forceJob := newDBPreMigrateJob("", sourceType, targetType, DBPreMigrateStartParams{IncludeLogs: true, Force: true})
		if err := prepareOpenedTargetLogDB(context.Background(), forceJob, source, sourceType, target, targetType, true); err != nil {
			t.Fatalf("带 Force 时目标日志库应通过检查并建图，得到 %v", err)
		}
		assertIndexesComplete(t, target.DB, &logstore.Log{})
		if rows := targetRows(t, target.DB, &logstore.Log{}); rows != 3 {
			t.Errorf("带 Force 时建图之后 logs 的行数 = %d，want 3", rows)
		}
	})
}

// TestLiveSameDBCheckAcrossPGFamilyLabels PostgreSQL 系的三种数据库两两做同库判定：源库与目标库的
// 类型标签不同、实例也不同，判定全部通过。其中与 openGauss 配对的组合，两侧按同一种查询取得实例
// 指纹。
func TestLiveSameDBCheckAcrossPGFamilyLabels(t *testing.T) {
	requireCrossKinds(t)

	type labeled struct {
		kind   storetest.Kind
		handle *gorm.DB
		dbType string
	}
	var family []labeled
	for _, kind := range []storetest.Kind{storetest.KindPostgres, storetest.KindOpenGauss, storetest.KindKingbase} {
		target, ok := guardTarget(t, kind)
		if !ok {
			continue
		}
		handle, err := openDBByType(target.DSN, guardDBType(t, target))
		if err != nil {
			t.Fatalf("打开 %s 库失败: %v", kind, err)
		}
		t.Cleanup(func() {
			if err := closeTarget(handle); err != nil {
				t.Errorf("关闭 %s 库失败: %v", kind, err)
			}
		})
		family = append(family, labeled{kind: kind, handle: handle.DB, dbType: guardDBType(t, target)})
	}
	if len(family) < 2 {
		t.Skip("PostgreSQL 系可用的数据库不足两种")
	}

	for _, source := range family {
		for _, target := range family {
			if source.kind == target.kind {
				continue
			}
			job := newDBPreMigrateJob("", source.dbType, target.dbType, DBPreMigrateStartParams{})
			if err := checkNotSameDB(job, source.handle, source.dbType, target.handle, target.dbType, i18n.MsgDBMigrateLogLabel); err != nil {
				t.Errorf("源库 %s、目标库 %s 是两个不同的实例，同库判定应通过，得到 %v", source.kind, target.kind, err)
			}
		}
	}
}

// TestLiveSameTypeTargetRejectsNonEmptyBeforeDDL 同类型迁移的目标主库在同库校验通过之后，先查空库、
// 后建图：目标库里有数据而未带 Force 时被拒绝，结构与数据不变；带 Force 时才建图，原有数据保留。
func TestLiveSameTypeTargetRejectsNonEmptyBeforeDDL(t *testing.T) {
	current := storetest.Boot(t)
	targetHandle := openMainHandleForSeeding(t)
	target := targetHandle.DB
	if err := target.AutoMigrate(&userstore.User{}, &logstore.Log{}); err != nil {
		t.Fatalf("准备非空的目标主库失败: %v", err)
	}
	seedGuardRows(t, target, &userstore.User{}, 3)
	armIndexTrigger(t, target, &userstore.User{}, "idx_users_created_at")
	before := snapshotTarget(t, target, mainDBModels())

	params := DBSameTypeMigrateStartParams{}
	job := newDBSameTypeMigrateJob("", guardDBType(t, current), params)
	err := prepareSameTypeTargetMainDBAfterCheck(context.Background(), job, targetHandle, params)

	requireNotEmptyError(t, err, i18n.MsgDBMigrateTargetMainNotEmpty, "users")
	requireSameSnapshot(t, "未带 Force 的目标主库", before, snapshotTarget(t, target, mainDBModels()))

	forceParams := DBSameTypeMigrateStartParams{Force: true}
	forceJob := newDBSameTypeMigrateJob("", guardDBType(t, current), forceParams)
	if err := prepareSameTypeTargetMainDBAfterCheck(context.Background(), forceJob, targetHandle, forceParams); err != nil {
		t.Fatalf("带 Force 时目标主库应通过检查并建图，得到 %v", err)
	}
	for _, model := range mainDBModels() {
		if !target.Migrator().HasTable(model) {
			t.Errorf("带 Force 时建图之后缺少表 %T", model)
		}
	}
	assertIndexesComplete(t, target, &userstore.User{})
	if rows := targetRows(t, target, &userstore.User{}); rows != 3 {
		t.Errorf("带 Force 时建图之后 users 的行数 = %d，want 3", rows)
	}
}
