package dbmigrate

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/NookMux/NookMux/internal/common"
	"github.com/NookMux/NookMux/internal/i18n"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	dbschema "github.com/NookMux/NookMux/internal/store/db/schema"
	"github.com/NookMux/NookMux/internal/store/dialect"
	"github.com/NookMux/NookMux/internal/store/usedata"
	"github.com/NookMux/NookMux/internal/store/user"
	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	gormlogger "gorm.io/gorm/logger"
)

// 本文件在 SQLite 上验证已下线功能的旧列在 AutoMigrate 之前删除：旧版本的库走一遍主节点的启动之后，users 与
// quota_data 的旧列已删除、索引与模型声明的一致，users 的唯一约束生效，版本行是存量库升级之后的版本行。删列
// 属于对账迁移，排在它的 AutoMigrate 之前；SQLite 上删列会重建表，表上的索引随旧表一起消失，由 AutoMigrate
// 建齐。cleanup_before_automigrate_live_test.go 在六个数据库上验证同一条启动路径，并共用这里的准备与断言。

// modelIndexNames 给出 model 在 handle 上以 index、uniqueIndex 标签声明的索引名，按名字升序。
func modelIndexNames(t *testing.T, handle *gorm.DB, model any) []string {
	t.Helper()

	stmt := &gorm.Statement{DB: handle}
	if err := stmt.Parse(model); err != nil {
		t.Fatalf("解析模型 %T 失败: %v", model, err)
	}
	declared := stmt.Schema.ParseIndexes()
	names := make([]string, 0, len(declared))
	for _, index := range declared {
		names = append(names, index.Name)
	}
	slices.Sort(names)
	return slices.Compact(names)
}

// assertIndexesComplete 断言 handle 上 model 声明的索引全部存在。
func assertIndexesComplete(t *testing.T, handle *gorm.DB, model any) {
	t.Helper()

	for _, name := range modelIndexNames(t, handle, model) {
		if !handle.Migrator().HasIndex(model, name) {
			t.Errorf("%T 的索引 %s 不存在", model, name)
		}
	}
}

// assertUserUniqueColumnsEnforced 依次让 username、access_token、aff_code 各出现两行取值相同的
// 用户，第二行必须被拒绝。
func assertUserUniqueColumnsEnforced(t *testing.T, handle *gorm.DB) {
	t.Helper()

	for _, column := range []string{"username", "access_token", "aff_code"} {
		row := func(order string) map[string]any {
			return map[string]any{
				"username": "unique-" + column + "-" + order, "password": "placeholder",
				"access_token": "token-" + column + "-" + order, "aff_code": "aff-" + column + "-" + order,
			}
		}
		first, second := row("first"), row("second")
		first[column], second[column] = "same-"+column, "same-"+column
		// 被拒绝的那一行是预期内的失败，不进错误日志。
		quiet := handle.Session(&gorm.Session{Logger: gormlogger.Discard})
		if err := quiet.Table("users").Create(&first).Error; err != nil {
			t.Fatalf("写入第一个 %s 取值相同的用户失败: %v", column, err)
		}
		err := quiet.Table("users").Create(&second).Error
		switch {
		case err == nil:
			t.Errorf("users.%s 的唯一约束没有生效：取值相同的第二个用户写入成功", column)
		case !dbstore.IsUniqueViolation(err):
			t.Errorf("users.%s 的第二个用户以唯一约束之外的错误被拒绝: %v", column, err)
		}
	}
}

// assertRemovedColumnsDroppedBeforeIndexes 断言旧列已经删除，users 与 quota_data 的索引与
// 模型声明的一致。
func assertRemovedColumnsDroppedBeforeIndexes(t *testing.T, handle *gorm.DB) {
	t.Helper()

	migrator := handle.Migrator()
	for _, column := range []string{"discord_id", "telegram_id"} {
		if migrator.HasColumn(&userstore.User{}, column) {
			t.Errorf("列 users.%s 仍在", column)
		}
	}
	for _, column := range removedQuotaDataCacheColumns {
		if migrator.HasColumn(&usedatastore.QuotaData{}, column) {
			t.Errorf("列 quota_data.%s 仍在", column)
		}
	}
	assertIndexesComplete(t, handle, &userstore.User{})
	assertIndexesComplete(t, handle, &usedatastore.QuotaData{})
}

// seedLegacyRemovedSchemaOn 按旧版本库的状态准备主库 handle：users 表多 discord_id、
// telegram_id 两列（各带一个索引），quota_data 表多三列缓存统计，两张表各有一行数据；
// 自定义 OAuth 提供商的两张旧表连同其中一行也在。
func seedLegacyRemovedSchemaOn(t *testing.T, handle *gorm.DB) {
	t.Helper()

	if err := handle.AutoMigrate(
		&legacyOAuthUser{}, &legacyCustomOAuthProvider{}, &legacyUserOAuthBinding{}, &legacyCacheStatsQuotaData{},
	); err != nil {
		t.Fatalf("建旧版本的结构失败: %v", err)
	}
	migrator := handle.Migrator()
	for _, column := range []string{"discord_id", "telegram_id"} {
		// 旧列带着索引，是删列时的真实处境；索引没有建出来，后面的断言就没有覆盖到它。
		if !migrator.HasIndex(&userstore.User{}, "idx_users_"+column) {
			t.Fatalf("旧版本 users.%s 上的索引 idx_users_%s 没有建出来", column, column)
		}
	}
	insertLegacyRow(t, handle, "users", map[string]any{
		"username": legacyUsername, "password": "placeholder", "display_name": "旧用户",
		"role": 1, "status": 1, "quota": 7, "discord_id": "discord-legacy", "telegram_id": "telegram-legacy",
	})
	insertLegacyRow(t, handle, "custom_oauth_providers", map[string]any{"slug": "legacy-provider", "client_id": "client-legacy"})
	insertLegacyRow(t, handle, "user_oauth_bindings", map[string]any{"user_id": 1, "provider_id": 1, "provider_user_id": "provider-user-legacy"})
	insertLegacyQuotaDataRow(t, handle)
}

// assertLegacyUserKept 断言旧版本的那一行用户还在，旧列以外的数据原样保留。
func assertLegacyUserKept(t *testing.T, handle *gorm.DB) {
	t.Helper()

	var quotas []int
	if err := handle.Table("users").Where(clause.Eq{Column: clause.Column{Name: "username"}, Value: legacyUsername}).Pluck("quota", &quotas).Error; err != nil {
		t.Fatalf("读回 users 失败: %v", err)
	}
	if len(quotas) != 1 || quotas[0] != 7 {
		t.Errorf("users 的 quota = %v, want [7]", quotas)
	}
}

// assertLegacyQuotaDataRowKept 断言旧版本的那一行 quota_data 还在，旧列以外的数据原样保留。
func assertLegacyQuotaDataRowKept(t *testing.T, handle *gorm.DB) {
	t.Helper()

	var tokenUsed []int
	if err := handle.Table("quota_data").Where(clause.Eq{Column: clause.Column{Name: "model_name"}, Value: legacyModelName}).Pluck("token_used", &tokenUsed).Error; err != nil {
		t.Fatalf("读回 quota_data 失败: %v", err)
	}
	if len(tokenUsed) != 1 || tokenUsed[0] != 42 {
		t.Errorf("quota_data 的 token_used = %v, want [42]", tokenUsed)
	}
}

// openLegacyStartupTestDB 打开一个内存 SQLite 库当作待升级的主库，按旧版本的结构准备好（库里没有版本表），
// 并把句柄交给 dbstore.DB、让进程以主节点身份启动；连接池只有一个连接，内存库只存在于这个连接上。
// 测试结束后关闭并复原。
func openLegacyStartupTestDB(t *testing.T) *gorm.DB {
	t.Helper()

	handle, err := gorm.Open(sqlite.Open(fmt.Sprintf("file:%s?mode=memory&cache=shared", t.Name())), &gorm.Config{
		Logger: gormlogger.Discard,
	})
	if err != nil {
		t.Fatalf("打开 SQLite 主库失败: %v", err)
	}
	sqlDB, err := handle.DB()
	if err != nil {
		t.Fatalf("取内存库连接池失败: %v", err)
	}
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() {
		if err := sqlDB.Close(); err != nil {
			t.Errorf("关闭内存库连接池失败: %v", err)
		}
	})
	seedLegacyRemovedSchemaOn(t, handle)

	previousDB, previousLogDB, isMaster := dbstore.DB, dbstore.LOG_DB, common.IsMasterNode
	mainHandle := copyTestHandle(handle)
	dbstore.DB, dbstore.LOG_DB, common.IsMasterNode = mainHandle, mainHandle, true
	t.Cleanup(func() {
		dbstore.DB, dbstore.LOG_DB, common.IsMasterNode = previousDB, previousLogDB, isMaster
	})
	return handle
}

// TestStartupDropsRemovedColumnsBeforeAutoMigrate 旧版本的主库走一遍主节点的启动之后，users 与 quota_data
// 的旧列已删除、索引与模型声明的一致，users 的 username、access_token、aff_code 唯一约束生效，两张表里
// 那一行的其余数据原样保留，两条轨道的版本行是存量库升级之后的版本行。
func TestStartupDropsRemovedColumnsBeforeAutoMigrate(t *testing.T) {
	handle := openLegacyStartupTestDB(t)

	if err := runStartupMigration(); err != nil {
		t.Fatalf("启动失败: %v", err)
	}

	assertRemovedColumnsDroppedBeforeIndexes(t, handle)
	assertUserUniqueColumnsEnforced(t, handle)
	assertLegacyUserKept(t, handle)
	assertLegacyQuotaDataRowKept(t, handle)
	assertVersionRows(t, copyTestHandle(handle), dbschema.TrackMain, dialect.SQLite, legacyRows(dbschema.TrackMain))
	assertVersionRows(t, copyTestHandle(handle), dbschema.TrackLog, dialect.SQLite, legacyRows(dbschema.TrackLog))
}

// TestReadyTargetMainDBRebuildsLegacyTarget 迁移的目标主库里留着旧版本的结构与数据时，目标主库就绪步骤
// （readyTargetMainDB）按下面的规则处理：
//   - 未带 Force：目标库里有数据（错误里列出 users、quota_data 与已下线 OAuth 的两张旧表），空库检查拒绝，旧列、旧表与
//     数据原样未动，库里没有版本表；
//   - 带 Force：目标库里属于本应用的表删除后做全新安装，users 与 quota_data 没有旧列，索引与模型声明的一致，
//     users 的唯一约束生效，旧数据不在，版本表记录的是全新库；已下线功能留下的两张旧表不属于本应用的表，
//     连同其中的数据保持不动。
func TestReadyTargetMainDBRebuildsLegacyTarget(t *testing.T) {
	ctx := context.Background()
	handle := openLegacyStructureTargetTestDB(t)
	armIndexTrigger(t, handle, &userstore.User{}, "idx_users_created_at")
	before := snapshotTarget(t, handle, mainDBModels())

	err := readyTargetMainDB(ctx, copyTestHandle(handle), false, targetMainTracks)

	requireNotEmptyError(t, err, i18n.MsgDBMigrateTargetMainNotEmpty, "users", "quota_data", "custom_oauth_providers", "user_oauth_bindings")
	requireSameSnapshot(t, "目标主库", before, snapshotTarget(t, handle, mainDBModels()))
	for _, column := range []string{"discord_id", "telegram_id"} {
		if !handle.Migrator().HasColumn(&userstore.User{}, column) {
			t.Errorf("未带 Force 时列 users.%s 不应被改动", column)
		}
	}
	for _, table := range []string{"custom_oauth_providers", "user_oauth_bindings"} {
		if !handle.Migrator().HasTable(table) {
			t.Errorf("未带 Force 时表 %s 不应被改动", table)
		}
	}
	assertNoVersionTable(t, copyTestHandle(handle), dbschema.TrackMain)

	if err := readyTargetMainDB(ctx, copyTestHandle(handle), true, targetMainTracks); err != nil {
		t.Fatalf("带 Force 时目标主库就绪失败: %v", err)
	}

	assertRemovedColumnsDroppedBeforeIndexes(t, handle)
	for _, table := range []string{"custom_oauth_providers", "user_oauth_bindings"} {
		if !handle.Migrator().HasTable(table) {
			t.Errorf("带 Force 时已下线功能的旧表应保持不动，表 %s 已不在", table)
		}
	}
	if rows := targetRows(t, handle, &userstore.User{}); rows != 0 {
		t.Errorf("带 Force 时就绪之后 users 的行数 = %d，want 0", rows)
	}
	if rows := targetRows(t, handle, &usedatastore.QuotaData{}); rows != 0 {
		t.Errorf("带 Force 时就绪之后 quota_data 的行数 = %d，want 0", rows)
	}
	requireFreshTargetMain(t, copyTestHandle(handle), dialect.SQLite)
	assertUserUniqueColumnsEnforced(t, handle)
}
