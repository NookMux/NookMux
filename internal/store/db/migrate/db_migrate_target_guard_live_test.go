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
	dbschema "github.com/NookMux/NookMux/internal/store/db/schema"
	"github.com/NookMux/NookMux/internal/store/log"
	"github.com/NookMux/NookMux/internal/store/storetest"
	"github.com/NookMux/NookMux/internal/store/user"
	"gorm.io/gorm"
)

// 本文件在真实数据库上验证迁移目标库的检查，与 db_migrate_target_guard_test.go 共用数据准备与断言：
//   - TestLivePremigrateRejectsTargetSameAsSource：数据库预迁移的目标库填成源库本身时，不论是否带
//     Force 都报同库错误，源库的结构与数据不变。同一个库经两种类型标签连接（金仓实例同时接受
//     kingbase:// 与 postgres:// 连接）；
//   - TestLivePremigrateRejectsTargetSameAsOtherSource、TestLiveSameTypeRejectsTargetMainSameAsSourceLog、
//     TestLiveSameTypeRejectsTargetLogSameAsSourceMain：目标库填成另一个源库（目标主库是源日志库，或
//     目标日志库是源主库）时报同库错误，那个源库的结构与数据不变；
//   - TestLivePremigrateLogTargetSameAsMainTarget、TestLiveSameTypeLogTargetSameAsMainTarget：目标日志库的
//     连接串与目标主库写法不同、指向同一个库时按同一个库处理，带 Force 时目标主库的表与数据都还在；
//   - TestLivePremigrateRejectsNonEmptyTargetBeforeDDL：另一种数据库作目标库，空库通过检查后做全新安装；
//     有数据而未带 Force 时被拒绝，结构与数据不变；带 Force 时目标库清空后全新安装，原有数据不在；
//   - TestLiveSameDBCheckAcrossPGFamilyLabels：PostgreSQL 系各库之间两两判定为不同的库；
//   - TestLiveSameTypeTargetRejectsNonEmptyBeforeDDL：同类型迁移的目标主库先查空库、后就绪。
//
// 往当前库之外的数据库写入数据的用例由 NOOKMUX_TEST_CROSS_KINDS=1 打开。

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

// guardConnect 按迁移目标库的方式打开 target，只连接、不动库里的表，测试结束时关闭。库里的表由另一个
// 连接所在的用例负责清理。
func guardConnect(t *testing.T, target storetest.Target) *dbstore.Handle {
	t.Helper()

	handle, err := openDBByType(target.DSN, guardDBType(t, target))
	if err != nil {
		t.Fatalf("打开 %s 库失败: %v", target.Kind, err)
	}
	t.Cleanup(func() {
		if err := closeTarget(handle); err != nil {
			t.Errorf("关闭 %s 库失败: %v", target.Kind, err)
		}
	})
	return handle
}

// guardRespellDSN 给出与 target 的连接串写法不同、指向同一个库的连接串：把查询串原样再写一遍。
func guardRespellDSN(t *testing.T, target storetest.Target) string {
	t.Helper()

	i := strings.IndexByte(target.DSN, '?')
	if i < 0 {
		t.Skipf("%s 库的连接串没有查询串，构造不出写法不同的连接串", target.Kind)
	}
	return target.DSN + "&" + target.DSN[i+1:]
}

// guardSources 给出把同一个库同时当作源主库与源日志库时的源库，dbType 是这个库按 DSN 识别出的类型。
func guardSources(handle *gorm.DB, dbType string) migrateSources {
	return migrateSources{main: handle, mainType: dbType, log: handle, logType: dbType}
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
// 数据和检查之前一致。用例事先撤掉了一个模型声明的索引，目标库一旦被动过就会把它建回来。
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
		if err := source.AutoMigrate(&logstore.Log{}); err != nil {
			t.Fatalf("准备源日志库失败: %v", err)
		}
		seedGuardRows(t, source.DB, &logstore.Log{}, 3)
		armIndexTrigger(t, source.DB, &logstore.Log{}, "idx_created_at_type")
		models := []any{&logstore.Log{}}
		before := snapshotTarget(t, source.DB, models)

		for _, force := range []bool{false, true} {
			job := newDBPreMigrateJob("", sourceType, targetType, DBPreMigrateStartParams{IncludeLogs: true, Force: force})
			// 目标日志库就是源库所在的这个库，它的目标主库句柄也取自这个库；同库检查在用到它之前就拒绝。
			err := prepareOpenedTargetLogDB(context.Background(), job, guardSources(source.DB, sourceType), target, targetType, source, force)

			requireSameDBError(t, err, i18n.MsgDBMigrateLogLabel, i18n.MsgDBMigrateLogLabel)
			requireSameSnapshot(t, fmt.Sprintf("Force=%t 时被拒绝之后的源日志库", force), before, snapshotTarget(t, source.DB, models))
		}
	})

	t.Run("主库", func(t *testing.T) {
		if err := source.AutoMigrate(mainDBModels()...); err != nil {
			t.Fatalf("准备源主库失败: %v", err)
		}
		seedGuardRows(t, source.DB, &userstore.User{}, 3)
		armIndexTrigger(t, source.DB, &userstore.User{}, "idx_users_created_at")
		before := snapshotTarget(t, source.DB, mainDBModels())

		for _, force := range []bool{false, true} {
			job := newDBPreMigrateJob("", sourceType, targetType, DBPreMigrateStartParams{Force: force})
			err := prepareOpenedTargetMainDB(context.Background(), job, guardSources(source.DB, sourceType), target, targetType, force)

			requireSameDBError(t, err, i18n.MsgDBMigrateMainLabel, i18n.MsgDBMigrateMainLabel)
			requireSameSnapshot(t, fmt.Sprintf("Force=%t 时被拒绝之后的源主库", force), before, snapshotTarget(t, source.DB, mainDBModels()))
		}
	})
}

// TestLivePremigrateRejectsNonEmptyTargetBeforeDDL 数据库预迁移以另一种数据库为目标库。全新的空目标库
// 通过检查并做全新安装，版本表记录的是全新库；目标库里有数据而未带 Force 时，同库检查通过、空库检查拒绝，
// 目标库的结构与数据原样未动；带 Force 时不检查空库，目标库里属于本应用的表删除后全新安装，表与索引齐全，
// 原有数据不在。日志库那一段的目标主库与目标日志库是两个不同的库，与独立部署日志库时的迁移一致。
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
	sources := guardSources(source, sourceType)
	target := guardOpenTarget(t, peer)
	targetType := guardDBType(t, peer)
	t.Logf("源库 %s，目标库 %s", current.Kind, peer.Kind)

	t.Run("主库", func(t *testing.T) {
		job := newDBPreMigrateJob("", sourceType, targetType, DBPreMigrateStartParams{})
		storetest.DropAllTables(t, target.DB)
		if err := prepareOpenedTargetMainDB(context.Background(), job, sources, target, targetType, false); err != nil {
			t.Fatalf("空的目标主库应通过检查并完成全新安装，得到 %v", err)
		}
		for _, model := range mainDBModels() {
			if !target.Migrator().HasTable(model) {
				t.Errorf("空的目标主库全新安装之后缺少表 %T", model)
			}
		}
		requireFreshTargetMain(t, target, target.Kind())

		storetest.DropAllTables(t, target.DB)
		if err := target.AutoMigrate(&userstore.User{}, &logstore.Log{}); err != nil {
			t.Fatalf("准备非空的目标主库失败: %v", err)
		}
		seedGuardRows(t, target.DB, &userstore.User{}, 3)
		armIndexTrigger(t, target.DB, &userstore.User{}, "idx_users_created_at")
		before := snapshotTarget(t, target.DB, mainDBModels())

		err := prepareOpenedTargetMainDB(context.Background(), job, sources, target, targetType, false)

		requireNotEmptyError(t, err, i18n.MsgDBMigrateTargetMainNotEmpty, "users")
		requireSameSnapshot(t, "未带 Force 的目标主库", before, snapshotTarget(t, target.DB, mainDBModels()))
		assertNoVersionTable(t, target, dbschema.TrackMain)

		forceJob := newDBPreMigrateJob("", sourceType, targetType, DBPreMigrateStartParams{Force: true})
		if err := prepareOpenedTargetMainDB(context.Background(), forceJob, sources, target, targetType, true); err != nil {
			t.Fatalf("带 Force 时目标主库应通过检查并完成全新安装，得到 %v", err)
		}
		for _, model := range mainDBModels() {
			if !target.Migrator().HasTable(model) {
				t.Errorf("带 Force 时全新安装之后缺少表 %T", model)
			}
		}
		assertIndexesComplete(t, target.DB, &userstore.User{})
		if rows := targetRows(t, target.DB, &userstore.User{}); rows != 0 {
			t.Errorf("带 Force 时就绪之后 users 的行数 = %d，want 0", rows)
		}
		requireFreshTargetMain(t, target, target.Kind())
	})

	t.Run("日志库", func(t *testing.T) {
		logPeer := copyLiveNextPeer(peer.Kind, peers)
		if logPeer.Kind == peer.Kind {
			t.Skip("没有第三个数据库可以充当独立的目标日志库")
		}
		models := []any{&logstore.Log{}}
		storetest.DropAllTables(t, target.DB)
		mainJob := newDBPreMigrateJob("", sourceType, targetType, DBPreMigrateStartParams{IncludeLogs: true})
		if err := prepareOpenedTargetMainDB(context.Background(), mainJob, sources, target, targetType, false); err != nil {
			t.Fatalf("目标日志库所在实例的目标主库就绪失败: %v", err)
		}
		logTarget := guardOpenTarget(t, logPeer)
		logType := guardDBType(t, logPeer)
		job := newDBPreMigrateJob("", sourceType, logType, DBPreMigrateStartParams{IncludeLogs: true})
		if err := prepareOpenedTargetLogDB(context.Background(), job, sources, logTarget, logType, target, false); err != nil {
			t.Fatalf("空的目标日志库应通过检查并完成全新安装，得到 %v", err)
		}
		if !logTarget.Migrator().HasTable(&logstore.Log{}) {
			t.Errorf("空的目标日志库全新安装之后缺少 logs 表")
		}
		requireFreshTargetLog(t, logTarget, logTarget.Kind())

		seedGuardRows(t, logTarget.DB, &logstore.Log{}, 3)
		armIndexTrigger(t, logTarget.DB, &logstore.Log{}, "idx_created_at_type")
		before := snapshotTarget(t, logTarget.DB, models)

		err := prepareOpenedTargetLogDB(context.Background(), job, sources, logTarget, logType, target, false)

		requireNotEmptyError(t, err, i18n.MsgDBMigrateTargetLogNotEmpty, "logs")
		requireSameSnapshot(t, "未带 Force 的目标日志库", before, snapshotTarget(t, logTarget.DB, models))
		assertVersionRows(t, logTarget, dbschema.TrackLog, logTarget.Kind(), []wantApplied{initVersionRow, reconcileRow})

		forceJob := newDBPreMigrateJob("", sourceType, logType, DBPreMigrateStartParams{IncludeLogs: true, Force: true})
		if err := prepareOpenedTargetLogDB(context.Background(), forceJob, sources, logTarget, logType, target, true); err != nil {
			t.Fatalf("带 Force 时目标日志库应通过检查并完成全新安装，得到 %v", err)
		}
		assertIndexesComplete(t, logTarget.DB, &logstore.Log{})
		if rows := targetRows(t, logTarget.DB, &logstore.Log{}); rows != 0 {
			t.Errorf("带 Force 时就绪之后 logs 的行数 = %d，want 0", rows)
		}
		requireFreshTargetLog(t, logTarget, logTarget.Kind())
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
			if err := checkNotSameDB(job, source.handle, source.dbType, target.handle, target.dbType,
				i18n.MsgDBMigrateLogLabel, i18n.MsgDBMigrateLogLabel); err != nil {
				t.Errorf("源库 %s、目标库 %s 是两个不同的实例，同库判定应通过，得到 %v", source.kind, target.kind, err)
			}
		}
	}
}

// TestLiveSameTypeTargetRejectsNonEmptyBeforeDDL 同类型迁移的目标主库在同库校验通过之后，先查空库、
// 后就绪：目标库里有数据而未带 Force 时被拒绝，结构与数据不变；带 Force 时目标库清空后全新安装，原有数据
// 不在。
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
		t.Fatalf("带 Force 时目标主库应通过检查并完成全新安装，得到 %v", err)
	}
	for _, model := range mainDBModels() {
		if !target.Migrator().HasTable(model) {
			t.Errorf("带 Force 时全新安装之后缺少表 %T", model)
		}
	}
	assertIndexesComplete(t, target, &userstore.User{})
	if rows := targetRows(t, target, &userstore.User{}); rows != 0 {
		t.Errorf("带 Force 时就绪之后 users 的行数 = %d，want 0", rows)
	}
	requireFreshTargetMain(t, targetHandle, targetHandle.Kind())
}

// TestLivePremigrateRejectsTargetSameAsOtherSource 日志库独立部署时把目标库填成另一个源库：目标主库填成源日志库
// 所在的库，独立的目标日志库填成源主库所在的库。两个源库各与自己的目标库都是两个库，同类的同库校验通过；
// 目标库与另一个源库的比较不论是否带 Force 都报同库错误，错误指出的是这两个库，被填成的那个源库的结构与
// 数据和检查之前一致。源主库是 SQLite 时不按连接标识做同库比较，用例跳过。
func TestLivePremigrateRejectsTargetSameAsOtherSource(t *testing.T) {
	requireCrossKinds(t)
	initGuardI18n(t)
	current := storetest.Boot(t)
	if current.Kind == storetest.KindSQLite {
		t.Skip("源主库是 SQLite 时不按连接标识做同库比较")
	}
	peers := storetest.Peers(t)
	if len(peers) == 0 {
		t.Skip("没有其它种类的数据库可用")
	}
	currentType := guardDBType(t, current)
	peerType := guardDBType(t, peers[0])

	t.Run("目标主库是源日志库", func(t *testing.T) {
		sourceMain := openMainDBForSeeding(t)
		sourceLog := guardOpenTarget(t, peers[0])
		target := guardConnect(t, peers[0])
		if err := sourceLog.AutoMigrate(&logstore.Log{}); err != nil {
			t.Fatalf("准备源日志库失败: %v", err)
		}
		seedGuardRows(t, sourceLog.DB, &logstore.Log{}, 3)
		armIndexTrigger(t, sourceLog.DB, &logstore.Log{}, "idx_created_at_type")
		models := []any{&logstore.Log{}}
		before := snapshotTarget(t, sourceLog.DB, models)
		sources := migrateSources{main: sourceMain, mainType: currentType, log: sourceLog.DB, logType: peerType}

		for _, force := range []bool{false, true} {
			job := newDBPreMigrateJob("", currentType, peerType, DBPreMigrateStartParams{IncludeLogs: true, Force: force})
			err := prepareOpenedTargetMainDB(context.Background(), job, sources, target, peerType, force)

			requireSameDBError(t, err, i18n.MsgDBMigrateMainLabel, i18n.MsgDBMigrateLogLabel)
			requireSameSnapshot(t, fmt.Sprintf("Force=%t 时被拒绝之后的源日志库", force), before, snapshotTarget(t, sourceLog.DB, models))
		}
	})

	t.Run("目标日志库是源主库", func(t *testing.T) {
		sourceMain := openMainDBForSeeding(t)
		if err := sourceMain.AutoMigrate(&userstore.User{}, &logstore.Log{}); err != nil {
			t.Fatalf("准备源主库失败: %v", err)
		}
		seedGuardRows(t, sourceMain, &userstore.User{}, 3)
		armIndexTrigger(t, sourceMain, &userstore.User{}, "idx_users_created_at")
		before := snapshotTarget(t, sourceMain, mainDBModels())
		targetLog := guardConnect(t, current)
		targetMain := guardOpenTarget(t, peers[0])
		sourceLog := guardConnect(t, peers[0])
		sources := migrateSources{main: sourceMain, mainType: currentType, log: sourceLog.DB, logType: peerType}

		for _, force := range []bool{false, true} {
			job := newDBPreMigrateJob("", currentType, currentType, DBPreMigrateStartParams{IncludeLogs: true, Force: force})
			err := prepareOpenedTargetLogDB(context.Background(), job, sources, targetLog, currentType, targetMain, force)

			requireSameDBError(t, err, i18n.MsgDBMigrateLogLabel, i18n.MsgDBMigrateMainLabel)
			requireSameSnapshot(t, fmt.Sprintf("Force=%t 时被拒绝之后的源主库", force), before, snapshotTarget(t, sourceMain, mainDBModels()))
		}
	})
}

// TestLivePremigrateLogTargetSameAsMainTarget 数据库预迁移的目标日志库连接串与目标主库写法不同、指向同一个库：
// 日志随主库写入目标主库，这个库不作为独立的日志目标库再准备一次。未带 Force 与带 Force 各迁移一次，带 Force 的
// 一次面对的是上一次迁移留下数据的目标库；两次之后目标库里主库的表齐全，用户与日志的行数都与源库相同。
// 目标库取 MySQL 或 PostgreSQL 库（storetest.PickLogPeer）。
func TestLivePremigrateLogTargetSameAsMainTarget(t *testing.T) {
	current := storetest.Boot(t)
	storetest.RunAsMaster(t)
	if err := InitDB(); err != nil {
		t.Fatalf("InitDB 失败: %v", err)
	}
	if err := InitLogDB(); err != nil {
		t.Fatalf("InitLogDB 失败: %v", err)
	}
	seedGuardRows(t, dbstore.DB.DB, &userstore.User{}, 1)
	seedGuardRows(t, dbstore.LOG_DB.DB, &logstore.Log{}, 2)
	wantUsers := targetRows(t, dbstore.DB.DB, &userstore.User{})
	wantLogs := targetRows(t, dbstore.LOG_DB.DB, &logstore.Log{})
	target, ok := storetest.PickLogPeer(t)
	if !ok {
		t.Skip("没有 MySQL 或 PostgreSQL 库可以充当目标库")
	}
	targetType := guardDBType(t, target)
	targetHandle := guardOpenTarget(t, target)
	logDSN := guardRespellDSN(t, target)
	t.Logf("源库 %s，目标库 %s", current.Kind, target.Kind)

	for _, force := range []bool{false, true} {
		params := DBPreMigrateStartParams{TargetDSN: target.DSN, TargetLogDSN: logDSN, IncludeLogs: true, Force: force}
		job := newDBPreMigrateJob("", guardDBType(t, current), targetType, params)
		if err := runDBPreMigrateJobWithContext(context.Background(), job, params); err != nil {
			t.Fatalf("Force=%t 时迁移任务失败: %v", force, err)
		}

		for _, model := range mainDBModels() {
			if !targetHandle.Migrator().HasTable(model) {
				t.Errorf("Force=%t 时迁移结束后目标库缺少表 %T", force, model)
			}
		}
		if rows := targetRows(t, targetHandle.DB, &userstore.User{}); rows != wantUsers {
			t.Errorf("Force=%t 时迁移结束后目标库 users 的行数 = %d，want %d", force, rows, wantUsers)
		}
		if rows := targetRows(t, targetHandle.DB, &logstore.Log{}); rows != wantLogs {
			t.Errorf("Force=%t 时迁移结束后目标库 logs 的行数 = %d，want %d", force, rows, wantLogs)
		}
		requireFreshTargetMain(t, targetHandle, targetHandle.Kind())
	}
}

// TestLiveSameTypeRejectsTargetMainSameAsSourceLog 同类型迁移把目标主库填成源日志库所在的库（日志库独立部署，
// 与主库不是同一种数据库）：不论拷不拷贝日志，带 Force 的迁移任务都报同库错误，源日志库的结构和数据不变。
func TestLiveSameTypeRejectsTargetMainSameAsSourceLog(t *testing.T) {
	requireCrossKinds(t)
	initGuardI18n(t)
	current := storetest.Boot(t)
	storetest.RunAsMaster(t)
	if err := InitDB(); err != nil {
		t.Fatalf("InitDB 失败: %v", err)
	}
	logPeer, ok := storetest.PickLogPeer(t)
	if !ok {
		t.Skip("没有其它种类的数据库可以充当独立的日志库")
	}
	logPeer.Apply(t, "LOG_SQL_DSN")
	if err := InitLogDB(); err != nil {
		t.Fatalf("InitLogDB 失败: %v", err)
	}
	seedGuardRows(t, dbstore.LOG_DB.DB, &logstore.Log{}, 3)
	armIndexTrigger(t, dbstore.LOG_DB.DB, &logstore.Log{}, "idx_created_at_type")
	models := []any{&logstore.Log{}}
	before := snapshotTarget(t, dbstore.LOG_DB.DB, models)

	for _, includeLogs := range []bool{false, true} {
		params := DBSameTypeMigrateStartParams{TargetDSN: logPeer.DSN, IncludeLogs: includeLogs, Force: true}
		job := newDBSameTypeMigrateJob("", guardDBType(t, current), params)

		err := runDBSameTypeMigrateJobWithContext(context.Background(), job, params)

		requireSameDBError(t, err, i18n.MsgDBMigrateMainLabel, i18n.MsgDBMigrateLogLabel)
		requireSameSnapshot(t, fmt.Sprintf("IncludeLogs=%t 时被拒绝之后的源日志库", includeLogs), before, snapshotTarget(t, dbstore.LOG_DB.DB, models))
	}
}

// TestLiveSameTypeRejectsTargetLogSameAsSourceMain 同类型迁移把独立的日志目标库填成源主库所在的库：同类型迁移
// 打开独立的日志目标库之后对它做 checkTargetLogDBNotSource，它与源日志库是两个库、与源主库是同一个库，不论
// 是否带 Force 都报同库错误。源主库是 SQLite 时没有可以作为迁移目标的连接串，用例跳过。
func TestLiveSameTypeRejectsTargetLogSameAsSourceMain(t *testing.T) {
	requireCrossKinds(t)
	initGuardI18n(t)
	current := storetest.Boot(t)
	if current.Kind == storetest.KindSQLite {
		t.Skip("SQLite 库只能作为迁移的源，构造不出指向源主库的目标日志库")
	}
	peers := storetest.Peers(t)
	if len(peers) == 0 {
		t.Skip("没有其它种类的数据库可用")
	}
	currentType := guardDBType(t, current)
	sourceMain := openMainDBForSeeding(t)
	sourceLog := guardConnect(t, peers[0])
	targetLog := guardConnect(t, current)
	sources := migrateSources{main: sourceMain, mainType: currentType, log: sourceLog.DB, logType: guardDBType(t, peers[0])}

	for _, force := range []bool{false, true} {
		job := newDBSameTypeMigrateJob("", currentType, DBSameTypeMigrateStartParams{IncludeLogs: true, Force: force})
		err := checkTargetLogDBNotSource(job, sources, targetLog.DB, currentType)

		requireSameDBError(t, err, i18n.MsgDBMigrateLogLabel, i18n.MsgDBMigrateMainLabel)
	}
}

// TestLiveSameTypeLogTargetSameAsMainTarget 同类型迁移的目标日志库连接串与目标主库写法不同、指向同一个库：带
// Force 时日志目标库沿用目标主库的句柄，目标主库不作为独立的日志目标库再准备一次，它的表与数据都还在。
func TestLiveSameTypeLogTargetSameAsMainTarget(t *testing.T) {
	current := storetest.Boot(t)
	if current.Kind == storetest.KindSQLite {
		t.Skip("SQLite 库只能作为迁移的源，构造不出写法不同的目标主库连接串")
	}
	peers := storetest.Peers(t)
	if len(peers) == 0 {
		t.Skip("没有其它种类的数据库可用")
	}
	currentType := guardDBType(t, current)
	targetMain := openMainHandleForSeeding(t)
	if err := targetMain.AutoMigrate(&userstore.User{}, &logstore.Log{}); err != nil {
		t.Fatalf("准备目标主库失败: %v", err)
	}
	seedGuardRows(t, targetMain.DB, &userstore.User{}, 3)
	seedGuardRows(t, targetMain.DB, &logstore.Log{}, 2)
	armIndexTrigger(t, targetMain.DB, &userstore.User{}, "idx_users_created_at")
	before := snapshotTarget(t, targetMain.DB, mainDBModels())
	source := guardConnect(t, peers[0])
	sourceType := guardDBType(t, peers[0])
	sources := migrateSources{main: source.DB, mainType: sourceType, log: source.DB, logType: sourceType}
	params := DBSameTypeMigrateStartParams{
		TargetDSN: current.DSN, TargetLogDSN: guardRespellDSN(t, current), IncludeLogs: true, Force: true,
	}
	job := newDBSameTypeMigrateJob("", currentType, params)

	logTarget, needClose, err := openAndCheckTargetLogDB(context.Background(), job, sources, params, targetMain, currentType)

	if err != nil {
		t.Fatalf("带 Force 时准备指向目标主库的日志目标库失败: %v", err)
	}
	if logTarget != targetMain || needClose {
		t.Fatalf("日志目标库与目标主库是同一个库，应沿用目标主库的句柄且不予关闭，得到的是另一个句柄=%t、needClose=%t", logTarget != targetMain, needClose)
	}
	requireSameSnapshot(t, "日志目标库指向目标主库时的目标主库", before, snapshotTarget(t, targetMain.DB, mainDBModels()))
}
