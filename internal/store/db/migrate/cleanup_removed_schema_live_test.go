package dbmigrate

import (
	"testing"

	dbstore "github.com/NookMux/NookMux/internal/store/db"
	"github.com/NookMux/NookMux/internal/store/option"
	"github.com/NookMux/NookMux/internal/store/storetest"
	"github.com/NookMux/NookMux/internal/store/user"
	"gorm.io/gorm"
)

// TestLiveBootCleansRemovedLegacySchema 旧版本的库留着已下线功能的结构时，主节点走一遍
// 生产启动路径（InitDB）后全部清掉，users 与 quota_data 那一行的其余列原样保留，再次
// InitDB 不报错：
//   - users 表的 discord_id、telegram_id 列，两列各带一个索引；
//   - custom_oauth_providers、user_oauth_bindings 两张表；
//   - quota_data 表的 input_tokens、cache_hit_tokens、cache_creation_tokens 三列；
//   - options 表里 Telegram 登录、Discord OAuth 与 token_setting.max_user_tokens 的配置行。
func TestLiveBootCleansRemovedLegacySchema(t *testing.T) {
	storetest.Boot(t)
	storetest.RunAsMaster(t)
	seedRemovedLegacySchema(t)

	if err := InitDB(); err != nil {
		t.Fatalf("InitDB 失败: %v", err)
	}
	assertRemovedLegacySchemaCleaned(t)

	if err := InitDB(); err != nil {
		t.Fatalf("再次 InitDB 失败: %v", err)
	}
	assertRemovedLegacySchemaCleaned(t)
}

// TestLivePremigrateTargetDropsRemovedQuotaDataColumns 数据库预迁移的目标库里 quota_data 带着
// 经典数据看板的三列时，建图步骤（autoMigrateTargetMainSchema）把这三列删除，那一行的
// 其余列原样保留。
func TestLivePremigrateTargetDropsRemovedQuotaDataColumns(t *testing.T) {
	storetest.Boot(t)
	target := openMainHandleForSeeding(t)
	handle := target.DB
	if err := handle.AutoMigrate(&legacyCacheStatsQuotaData{}); err != nil {
		t.Fatalf("建旧版本的 quota_data 表失败: %v", err)
	}
	insertLegacyQuotaDataRow(t, handle)

	if err := autoMigrateTargetMainSchema(target); err != nil {
		t.Fatalf("autoMigrateTargetMainSchema 失败: %v", err)
	}
	assertQuotaDataCacheColumnsDropped(t, handle)
}

// openMainHandleForSeeding 按生产方式打开主库，供测试在 InitDB 之前写入旧数据，或让主库充当迁移
// 目标库；测试结束时关闭。
func openMainHandleForSeeding(t *testing.T) *dbstore.Handle {
	t.Helper()

	handle, err := dbstore.ChooseDB("SQL_DSN", false)
	if err != nil {
		t.Fatalf("按生产方式打开主库失败: %v", err)
	}
	t.Cleanup(func() {
		sqlDB, err := handle.SQLDB()
		if err != nil {
			t.Errorf("取主库连接池失败: %v", err)
			return
		}
		if err := sqlDB.Close(); err != nil {
			t.Errorf("关闭主库连接失败: %v", err)
		}
	})
	return handle
}

// openMainDBForSeeding 给出 openMainHandleForSeeding 打开的主库句柄内嵌的 GORM 连接。
func openMainDBForSeeding(t *testing.T) *gorm.DB {
	t.Helper()

	return openMainHandleForSeeding(t).DB
}

// seedRemovedLegacySchema 按旧版本库的状态准备主库：users 表多 discord_id、telegram_id
// 两列，留着 custom_oauth_providers、user_oauth_bindings 两张表，quota_data 表多三列
// 缓存统计，options 表留着相关的配置行；每张表里有一行数据。
func seedRemovedLegacySchema(t *testing.T) {
	t.Helper()

	handle := openMainDBForSeeding(t)
	if err := handle.AutoMigrate(
		&legacyOAuthUser{}, &legacyCustomOAuthProvider{}, &legacyUserOAuthBinding{},
		&legacyCacheStatsQuotaData{}, &optionstore.Option{},
	); err != nil {
		t.Fatalf("建旧版本的结构失败: %v", err)
	}
	migrator := handle.Migrator()
	for _, column := range []string{"discord_id", "telegram_id"} {
		// 两列带着索引，是删列时的真实处境；索引没有建出来，后面的断言就没有覆盖到它。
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
	for _, key := range removedLegacyOptionKeys {
		createOptionRow(t, handle, key, "placeholder")
	}
}

// assertRemovedLegacySchemaCleaned 断言旧版本的列、表与配置行都已不在，users 与 quota_data
// 那一行的其余列原样保留。
func assertRemovedLegacySchemaCleaned(t *testing.T) {
	t.Helper()

	migrator := dbstore.DB.Migrator()
	for _, column := range []string{"discord_id", "telegram_id"} {
		if migrator.HasColumn(&userstore.User{}, column) {
			t.Errorf("InitDB 之后列 users.%s 仍在", column)
		}
		if migrator.HasIndex(&userstore.User{}, "idx_users_"+column) {
			t.Errorf("InitDB 之后索引 idx_users_%s 仍在", column)
		}
	}
	for _, table := range []string{"custom_oauth_providers", "user_oauth_bindings"} {
		if migrator.HasTable(table) {
			t.Errorf("InitDB 之后表 %s 仍在", table)
		}
	}
	assertQuotaDataCacheColumnsDropped(t, dbstore.DB.DB)

	var quotas []int
	if err := dbstore.DB.Table("users").Where("username = ?", legacyUsername).Pluck("quota", &quotas).Error; err != nil {
		t.Fatalf("读回 users 失败: %v", err)
	}
	if len(quotas) != 1 || quotas[0] != 7 {
		t.Errorf("InitDB 之后 users 的 quota = %v, want [7]", quotas)
	}

	got := loadOptionValues(t)
	for _, key := range removedLegacyOptionKeys {
		if _, ok := got[key]; ok {
			t.Errorf("InitDB 之后废弃键 %s 仍在 options 表里", key)
		}
	}
}
