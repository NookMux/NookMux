package dbmigrate

import (
	"fmt"
	"slices"
	"testing"

	"github.com/NookMux/NookMux/internal/common"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	"github.com/NookMux/NookMux/internal/store/usedata"
	"github.com/NookMux/NookMux/internal/store/user"
	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"
)

// 本文件在 SQLite 上验证已下线功能的旧列在 AutoMigrate 之前删除：启动迁移（migrateDB）与
// 数据库预迁移的目标库建图（autoMigrateTargetMainSchema）走完之后，users 与 quota_data 的
// 索引与模型声明的一致，users 的唯一约束生效。SQLite 上删列会重建表，表上的索引随旧表
// 一起消失，要由排在删列之后的 AutoMigrate 建齐。cleanup_before_automigrate_live_test.go
// 在六库上验证同一条生产启动路径，并共用这里的准备与断言。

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
	if err := handle.Table("users").Where("username = ?", legacyUsername).Pluck("quota", &quotas).Error; err != nil {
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
	if err := handle.Table("quota_data").Where("model_name = ?", legacyModelName).Pluck("token_used", &tokenUsed).Error; err != nil {
		t.Fatalf("读回 quota_data 失败: %v", err)
	}
	if len(tokenUsed) != 1 || tokenUsed[0] != 42 {
		t.Errorf("quota_data 的 token_used = %v, want [42]", tokenUsed)
	}
}

// openLegacyStartupTestDB 打开一个内存 SQLite 库当作待升级的主库，按旧版本的结构准备好，
// 并把句柄交给 dbstore.DB、让进程以主节点身份迁移；连接池只有一个连接，内存库只存在于
// 这个连接上。测试结束后关闭并复原。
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

// TestMigrateDBDropsRemovedColumnsBeforeAutoMigrate 旧版本的主库走一遍启动迁移（migrateDB）
// 之后，users 与 quota_data 的旧列已删除、索引与模型声明的一致，users 的 username、
// access_token、aff_code 唯一约束生效，两张表里那一行的其余数据原样保留。
func TestMigrateDBDropsRemovedColumnsBeforeAutoMigrate(t *testing.T) {
	handle := openLegacyStartupTestDB(t)

	if err := migrateDB(); err != nil {
		t.Fatalf("migrateDB 失败: %v", err)
	}

	assertRemovedColumnsDroppedBeforeIndexes(t, handle)
	assertUserUniqueColumnsEnforced(t, handle)
	assertLegacyUserKept(t, handle)
	assertLegacyQuotaDataRowKept(t, handle)
}

// TestAutoMigrateTargetMainSchemaDropsRemovedColumnsBeforeAutoMigrate 数据库预迁移的目标库里
// quota_data 带着经典数据看板的三列时，建图步骤（autoMigrateTargetMainSchema）走完之后
// 三列已删除，quota_data 与新建出的 users 的索引都与模型声明的一致。
func TestAutoMigrateTargetMainSchemaDropsRemovedColumnsBeforeAutoMigrate(t *testing.T) {
	handle := openLegacyTargetTestDB(t)

	if err := autoMigrateTargetMainSchema(copyTestHandle(handle)); err != nil {
		t.Fatalf("autoMigrateTargetMainSchema 失败: %v", err)
	}

	assertRemovedColumnsDroppedBeforeIndexes(t, handle)
	assertLegacyQuotaDataRowKept(t, handle)
}
