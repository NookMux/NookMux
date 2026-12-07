package dbmigrate

import (
	"context"
	"testing"

	"github.com/NookMux/NookMux/internal/i18n"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	"github.com/NookMux/NookMux/internal/store/db/cleanup"
	dbschema "github.com/NookMux/NookMux/internal/store/db/schema"
	"github.com/NookMux/NookMux/internal/store/option"
	"github.com/NookMux/NookMux/internal/store/storetest"
	"github.com/NookMux/NookMux/internal/store/usedata"
	"github.com/NookMux/NookMux/internal/store/user"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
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

// openLegacyQuotaDataTarget 打开当前库充当迁移的目标库，库里只有一张旧结构的 quota_data 表（带着经典数据看板的
// 三列）；withRow 为 true 时表里有一行数据。
func openLegacyQuotaDataTarget(t *testing.T, withRow bool) *dbstore.Handle {
	t.Helper()

	target := openMainHandleForSeeding(t)
	storetest.DropAllTables(t, target.DB)
	if err := target.AutoMigrate(&legacyCacheStatsQuotaData{}); err != nil {
		t.Fatalf("建旧版本的 quota_data 表失败: %v", err)
	}
	if withRow {
		insertLegacyQuotaDataRow(t, target.DB)
	}
	return target
}

// TestLivePremigrateTargetOnLegacyQuotaData 迁移的目标库里只有一张旧结构的 quota_data 表时，目标主库就绪步骤
// （readyTargetMainDB）按下面的规则处理：
//   - 未带 Force、表里有数据：空库检查拒绝，表的结构与数据不变，库里没有版本表；
//   - 未带 Force、表里没有数据：空库检查通过。库里有应用表，全新安装按存量库执行：留下基线行，三列缓存统计由
//     只对存量库执行的对账迁移删除；
//   - 带 Force：表删除后全新安装，quota_data 是全新安装出的结构，没有三列缓存统计，表里没有数据，版本表记录的
//     是全新库。
func TestLivePremigrateTargetOnLegacyQuotaData(t *testing.T) {
	storetest.Boot(t)
	ctx := context.Background()

	t.Run("未带 Force、表里有数据", func(t *testing.T) {
		target := openLegacyQuotaDataTarget(t, true)

		err := readyTargetMainDB(ctx, target, false, targetMainTracks)

		requireNotEmptyError(t, err, i18n.MsgDBMigrateTargetMainNotEmpty, "quota_data")
		assertLegacyQuotaDataColumns(t, target.DB, true)
		assertLegacyQuotaDataRowKept(t, target.DB)
		assertNoVersionTable(t, target, dbschema.TrackMain)
	})

	t.Run("未带 Force、表里没有数据", func(t *testing.T) {
		target := openLegacyQuotaDataTarget(t, false)

		if err := readyTargetMainDB(ctx, target, false, targetMainTracks); err != nil {
			t.Fatalf("表里没有数据的目标库应通过空库检查，得到 %v", err)
		}

		assertVersionRows(t, target, dbschema.TrackMain, target.Kind(),
			legacyRows(dbschema.TrackMain))
		assertLegacyQuotaDataColumns(t, target.DB, false)
		assertIndexesComplete(t, target.DB, &usedatastore.QuotaData{})
	})

	t.Run("带 Force", func(t *testing.T) {
		target := openLegacyQuotaDataTarget(t, true)

		if err := readyTargetMainDB(ctx, target, true, targetMainTracks); err != nil {
			t.Fatalf("带 Force 时目标主库就绪失败: %v", err)
		}

		assertLegacyQuotaDataColumns(t, target.DB, false)
		assertIndexesComplete(t, target.DB, &usedatastore.QuotaData{})
		if rows := targetRows(t, target.DB, &usedatastore.QuotaData{}); rows != 0 {
			t.Errorf("带 Force 时就绪之后 quota_data 的行数 = %d，want 0", rows)
		}
		requireFreshTargetMain(t, target, target.Kind())
	})
}

// openLegacyInstanceTarget 打开当前库充当迁移的目标库，按旧版本实例的样子准备：主库的应用表都在，只有音色表还是旧表
// minimax_voices，另有已下线 OAuth 的两张表。应用表里没有数据；withRows 为 true 时三张旧表里各有一行数据。
func openLegacyInstanceTarget(t *testing.T, withRows bool) *dbstore.Handle {
	t.Helper()

	target := openMainHandleForSeeding(t)
	storetest.DropAllTables(t, target.DB)
	if err := target.AutoMigrate(mainModelsBeforeVoiceRename()...); err != nil {
		t.Fatalf("建旧版本实例的应用表失败: %v", err)
	}
	createLegacyTablesDroppedOrRenamed(t, target)
	if withRows {
		insertLegacyTableRows(t, target.DB)
	}
	return target
}

// TestLivePremigrateTargetOnLegacyTables 迁移的目标主库是旧版本实例的样子：应用表里没有数据，对账迁移会删除或改名的旧表
// （旧表 minimax_voices 与已下线 OAuth 的两张表）也在库里。目标主库就绪步骤（readyTargetMainDB）按下面的规则处理：
//   - 未带 Force、旧表里有数据：空库检查拒绝，错误里写明是这三张旧表里有数据、可以开启强制覆盖；应用表的结构、旧表与
//     数据原样未动，库里没有版本表；
//   - 未带 Force、旧表里没有数据：空库检查通过。库里有应用表，全新安装按存量库执行，留下基线行；对账迁移把旧表
//     minimax_voices 改名为 voices、删除已下线 OAuth 的两张表；
//   - 带 Force：不检查旧表，应用表删除后全新安装，旧表连同其中的数据保持不动，版本表记录的是全新库。
func TestLivePremigrateTargetOnLegacyTables(t *testing.T) {
	storetest.Boot(t)
	ctx := context.Background()

	t.Run("未带 Force、旧表里有数据", func(t *testing.T) {
		target := openLegacyInstanceTarget(t, true)
		armIndexTrigger(t, target.DB, &userstore.User{}, "idx_users_created_at")
		before := snapshotTarget(t, target.DB, mainDBModels())

		err := readyTargetMainDB(ctx, target, false, targetMainTracks)

		requireNotEmptyError(t, err, i18n.MsgDBMigrateTargetMainNotEmpty, "custom_oauth_providers", "minimax_voices", "user_oauth_bindings")
		requireSameSnapshot(t, "未带 Force 的目标主库", before, snapshotTarget(t, target.DB, mainDBModels()))
		assertLegacyTableRowsKept(t, target.DB)
		assertNoVersionTable(t, target, dbschema.TrackMain)
	})

	t.Run("未带 Force、旧表里没有数据", func(t *testing.T) {
		target := openLegacyInstanceTarget(t, false)

		if err := readyTargetMainDB(ctx, target, false, targetMainTracks); err != nil {
			t.Fatalf("旧表里没有数据的目标主库应通过空库检查并完成就绪，得到 %v", err)
		}

		assertVersionRows(t, target, dbschema.TrackMain, target.Kind(), legacyRows(dbschema.TrackMain))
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
		target := openLegacyInstanceTarget(t, true)

		if err := readyTargetMainDB(ctx, target, true, targetMainTracks); err != nil {
			t.Fatalf("带 Force 时目标主库就绪失败: %v", err)
		}

		assertLegacyTableRowsKept(t, target.DB)
		requireFreshTargetMain(t, target, target.Kind())
	})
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
	if err := dbstore.DB.Table("users").Where(clause.Eq{Column: clause.Column{Name: "username"}, Value: legacyUsername}).Pluck("quota", &quotas).Error; err != nil {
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
