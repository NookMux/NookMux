package dbmigrate

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/NookMux/NookMux/internal/i18n"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	dbschema "github.com/NookMux/NookMux/internal/store/db/schema"
	"github.com/NookMux/NookMux/internal/store/dialect"
	"github.com/NookMux/NookMux/internal/store/usedata"
	"github.com/NookMux/NookMux/internal/store/user"
	"github.com/NookMux/NookMux/internal/store/voice"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// 本文件与 cleanup_removed_schema_live_test.go 共用旧版本库的结构定义，并在 SQLite 上固定迁移的目标库里只有一张
// 旧结构的 quota_data 表时目标主库就绪步骤（readyTargetMainDB）的处理。

// legacyOAuthUser 是移除 Telegram 登录与 Discord OAuth 之前的 users 表（540d24d5c）：比
// 现在多 discord_id、telegram_id 两列，两列各带一个索引。
type legacyOAuthUser struct {
	userstore.User
	DiscordId  string `gorm:"column:discord_id;index"`
	TelegramId string `gorm:"column:telegram_id;index"`
}

func (legacyOAuthUser) TableName() string { return "users" }

// legacyCustomOAuthProvider、legacyUserOAuthBinding 是自定义 OAuth 提供商留下的两张表
// （540d24d5c）。
type legacyCustomOAuthProvider struct {
	Id       int    `gorm:"primaryKey"`
	Slug     string `gorm:"type:varchar(64);uniqueIndex;not null"`
	ClientId string `gorm:"type:varchar(256)"`
}

func (legacyCustomOAuthProvider) TableName() string { return "custom_oauth_providers" }

type legacyUserOAuthBinding struct {
	Id             int    `gorm:"primaryKey"`
	UserId         int    `gorm:"not null;uniqueIndex:ux_user_provider"`
	ProviderId     int    `gorm:"not null;uniqueIndex:ux_user_provider;uniqueIndex:ux_provider_userid"`
	ProviderUserId string `gorm:"type:varchar(256);not null;uniqueIndex:ux_provider_userid"`
}

func (legacyUserOAuthBinding) TableName() string { return "user_oauth_bindings" }

// legacyCacheStatsQuotaData 是经典数据看板下线之前的 quota_data 表（daea77c5e）：比现在
// 多三列缓存统计。
type legacyCacheStatsQuotaData struct {
	usedatastore.QuotaData
	InputTokens         int `gorm:"column:input_tokens;default:0"`
	CacheHitTokens      int `gorm:"column:cache_hit_tokens;default:0"`
	CacheCreationTokens int `gorm:"column:cache_creation_tokens;default:0"`
}

func (legacyCacheStatsQuotaData) TableName() string { return "quota_data" }

// removedQuotaDataCacheColumns 是经典数据看板留在 quota_data 表里的三列。
var removedQuotaDataCacheColumns = []string{"input_tokens", "cache_hit_tokens", "cache_creation_tokens"}

// removedLegacyOptionKeys 是 Telegram 登录、Discord OAuth 与 token_setting.max_user_tokens
// 留在 options 表里的配置键。
var removedLegacyOptionKeys = []string{
	"TelegramOAuthEnabled", "TelegramBotToken", "TelegramBotName",
	"discord.enabled", "discord.client_id", "discord.client_secret",
	"token_setting.max_user_tokens",
}

const (
	legacyUsername  = "legacy-user"
	legacyModelName = "gpt-legacy"
)

// insertLegacyRow 以 map 行给表写入一行，主键由库生成（达梦不允许给自增列赋值）。
func insertLegacyRow(t *testing.T, handle *gorm.DB, table string, row map[string]any) {
	t.Helper()

	if err := handle.Table(table).Create(&row).Error; err != nil {
		t.Fatalf("写入表 %s 失败: %v", table, err)
	}
}

// insertLegacyQuotaDataRow 写入一行带三列缓存统计的 quota_data。
func insertLegacyQuotaDataRow(t *testing.T, handle *gorm.DB) {
	t.Helper()

	insertLegacyRow(t, handle, "quota_data", map[string]any{
		"user_id": 1, "username": legacyUsername, "model_name": legacyModelName, "created_at": 1,
		"token_used": 42, "count": 3, "quota": 99,
		"input_tokens": 11, "cache_hit_tokens": 7, "cache_creation_tokens": 5,
	})
}

// errTargetFault 是故障注入让目标库上的语句失败时返回的错误。
var errTargetFault = errors.New("注入的数据库错误")

// failFirstStatementContaining 让 SQL 含有 fragment 的第一条原生语句以 errTargetFault
// 失败。Migrator 的 DDL 都以原生语句执行。
func failFirstStatementContaining(t *testing.T, handle *gorm.DB, fragment string) {
	t.Helper()

	var fired atomic.Bool
	const name = "test:fail_first_raw"
	err := handle.Callback().Raw().Before("gorm:raw").Register(name, func(tx *gorm.DB) {
		if !fired.Load() && strings.Contains(tx.Statement.SQL.String(), fragment) {
			fired.Store(true)
			_ = tx.AddError(errTargetFault)
		}
	})
	if err != nil {
		t.Fatalf("注册故障注入回调失败: %v", err)
	}
	t.Cleanup(func() {
		if err := handle.Callback().Raw().Remove(name); err != nil {
			t.Errorf("移除故障注入回调失败: %v", err)
		}
	})
}

// openLegacyStructureTargetTestDB 打开一个内存 SQLite 库当作迁移的目标库，按旧版本库的结构准备好：users 表多
// discord_id、telegram_id 两列，留着 custom_oauth_providers、user_oauth_bindings 两张旧表，quota_data 表多三列
// 缓存统计，每张表里有一行数据。
func openLegacyStructureTargetTestDB(t *testing.T) *gorm.DB {
	t.Helper()

	return openTargetEmptyTestDB(t, "legacy-structure", func(db *dbstore.Handle) error {
		seedLegacyRemovedSchemaOn(t, db.DB)
		return nil
	})
}

// openLegacyQuotaDataTargetTestDB 打开一个内存 SQLite 库当作迁移的目标库，库里只有一张旧结构的 quota_data 表
// （带着经典数据看板的三列）；withRow 为 true 时表里有一行数据。
func openLegacyQuotaDataTargetTestDB(t *testing.T, withRow bool) *gorm.DB {
	t.Helper()

	return openTargetEmptyTestDB(t, "legacy-quota-data", func(db *dbstore.Handle) error {
		if err := db.AutoMigrate(&legacyCacheStatsQuotaData{}); err != nil {
			return err
		}
		if withRow {
			insertLegacyQuotaDataRow(t, db.DB)
		}
		return nil
	})
}

// legacyVoiceId 是写进旧表 minimax_voices 的一行的音色标识。
const legacyVoiceId = "voice-legacy"

// createLegacyTablesDroppedOrRenamed 在 handle 所连的库里建出对账迁移会删除或改名的旧表（legacyTablesDroppedOrRenamed）：
// 旧表 minimax_voices 与已下线 OAuth 的两张表，表里没有数据。
func createLegacyTablesDroppedOrRenamed(t *testing.T, handle *dbstore.Handle) {
	t.Helper()

	models := []any{&legacyMinimaxVoice{}, &legacyCustomOAuthProvider{}, &legacyUserOAuthBinding{}}
	if err := normalizeDMBoolDefaults(handle, models); err != nil {
		t.Fatalf("归一旧表里布尔列的默认值失败: %v", err)
	}
	if err := handle.AutoMigrate(models...); err != nil {
		t.Fatalf("建旧版本留下的表失败: %v", err)
	}
}

// insertLegacyTableRows 给对账迁移会删除或改名的三张旧表各写入一行，行的先后与 legacyTablesDroppedOrRenamed 一致。
func insertLegacyTableRows(t *testing.T, handle *gorm.DB) {
	t.Helper()

	for i, row := range []map[string]any{
		{"voice_id": legacyVoiceId, "type": "created"},
		{"slug": "legacy-provider", "client_id": "client-legacy"},
		{"user_id": 1, "provider_id": 1, "provider_user_id": "provider-user-legacy"},
	} {
		insertLegacyRow(t, handle, legacyTablesDroppedOrRenamed[i], row)
	}
}

// mainModelsBeforeVoiceRename 给出旧版本实例建出的主库应用表的模型：主库模型里去掉 voices 表的模型，旧版本实例的音色
// 表还是旧表 minimax_voices。
func mainModelsBeforeVoiceRename() []any {
	models := make([]any, 0, len(mainDBModels()))
	for _, model := range mainDBModels() {
		if _, isVoice := model.(*voicestore.Voice); isVoice {
			continue
		}
		models = append(models, model)
	}
	return models
}

// openLegacyInstanceTargetTestDB 打开一个内存 SQLite 库当作迁移的目标库，按旧版本实例的样子准备：主库的应用表都在，
// 只有音色表还是旧表 minimax_voices，另有已下线 OAuth 的两张表。应用表里没有数据；withRows 为 true 时三张旧表里各有
// 一行数据。
func openLegacyInstanceTargetTestDB(t *testing.T, role string, withRows bool) *gorm.DB {
	t.Helper()

	return openTargetEmptyTestDB(t, role, func(db *dbstore.Handle) error {
		if err := db.AutoMigrate(mainModelsBeforeVoiceRename()...); err != nil {
			return err
		}
		createLegacyTablesDroppedOrRenamed(t, db)
		if withRows {
			insertLegacyTableRows(t, db.DB)
		}
		return nil
	})
}

// assertLegacyTableRowsKept 断言对账迁移会删除或改名的三张旧表都还在，各带着写入的一行。
func assertLegacyTableRowsKept(t *testing.T, handle *gorm.DB) {
	t.Helper()

	for _, table := range legacyTablesDroppedOrRenamed {
		var rows int64
		if err := handle.Table(table).Count(&rows).Error; err != nil {
			t.Fatalf("统计旧表 %s 的行数失败: %v", table, err)
		}
		if rows != 1 {
			t.Errorf("旧表 %s 的行数 = %d，want 1", table, rows)
		}
	}
}

// TestReadyTargetMainDBOnLegacyQuotaDataTarget 迁移的目标库里只有一张旧结构的 quota_data 表时，目标主库就绪步骤
// （readyTargetMainDB）按下面的规则处理：
//   - 未带 Force、表里有数据：空库检查拒绝，表的结构与数据不变，库里没有版本表；
//   - 未带 Force、表里没有数据：空库检查通过。库里有应用表，全新安装按存量库执行：留下基线行，三列缓存统计由
//     只对存量库执行的对账迁移删除；
//   - 带 Force：表删除后全新安装，quota_data 是全新安装出的结构，没有三列缓存统计，表里没有数据，版本表记录的
//     是全新库。
func TestReadyTargetMainDBOnLegacyQuotaDataTarget(t *testing.T) {
	ctx := context.Background()

	t.Run("未带 Force、表里有数据", func(t *testing.T) {
		handle := openLegacyQuotaDataTargetTestDB(t, true)

		err := readyTargetMainDB(ctx, copyTestHandle(handle), false, targetMainTracks)

		requireNotEmptyError(t, err, i18n.MsgDBMigrateTargetMainNotEmpty, "quota_data")
		assertLegacyQuotaDataColumns(t, handle, true)
		assertLegacyQuotaDataRowKept(t, handle)
		assertNoVersionTable(t, copyTestHandle(handle), dbschema.TrackMain)
	})

	t.Run("未带 Force、表里没有数据", func(t *testing.T) {
		handle := openLegacyQuotaDataTargetTestDB(t, false)

		if err := readyTargetMainDB(ctx, copyTestHandle(handle), false, targetMainTracks); err != nil {
			t.Fatalf("表里没有数据的目标库应通过空库检查，得到 %v", err)
		}

		assertVersionRows(t, copyTestHandle(handle), dbschema.TrackMain, dialect.SQLite,
			legacyRows(dbschema.TrackMain))
		assertLegacyQuotaDataColumns(t, handle, false)
		assertIndexesComplete(t, handle, &usedatastore.QuotaData{})
	})

	t.Run("带 Force", func(t *testing.T) {
		handle := openLegacyQuotaDataTargetTestDB(t, true)

		if err := readyTargetMainDB(ctx, copyTestHandle(handle), true, targetMainTracks); err != nil {
			t.Fatalf("带 Force 时目标主库就绪失败: %v", err)
		}

		assertLegacyQuotaDataColumns(t, handle, false)
		assertIndexesComplete(t, handle, &usedatastore.QuotaData{})
		if rows := targetRows(t, handle, &usedatastore.QuotaData{}); rows != 0 {
			t.Errorf("带 Force 时就绪之后 quota_data 的行数 = %d，want 0", rows)
		}
		requireFreshTargetMain(t, copyTestHandle(handle), dialect.SQLite)
	})
}

// assertLegacyQuotaDataColumns 断言 handle 上 quota_data 的三列缓存统计是否都在：present 为 true 时都在，
// 为 false 时都不在。
func assertLegacyQuotaDataColumns(t *testing.T, handle *gorm.DB, present bool) {
	t.Helper()

	for _, column := range removedQuotaDataCacheColumns {
		if got := handle.Migrator().HasColumn(&usedatastore.QuotaData{}, column); got != present {
			t.Errorf("列 quota_data.%s 存在 = %v，want %v", column, got, present)
		}
	}
}

// assertQuotaDataCacheColumnsDropped 断言 handle 上 quota_data 的三列缓存统计都不在，
// 那一行的其余列原样保留。
func assertQuotaDataCacheColumnsDropped(t *testing.T, handle *gorm.DB) {
	t.Helper()

	for _, column := range removedQuotaDataCacheColumns {
		if handle.Migrator().HasColumn(&usedatastore.QuotaData{}, column) {
			t.Errorf("列 quota_data.%s 仍在", column)
		}
	}
	var tokenUsed []int
	if err := handle.Table("quota_data").Where(clause.Eq{Column: clause.Column{Name: "model_name"}, Value: legacyModelName}).Pluck("token_used", &tokenUsed).Error; err != nil {
		t.Fatalf("读回 quota_data 失败: %v", err)
	}
	if len(tokenUsed) != 1 || tokenUsed[0] != 42 {
		t.Errorf("quota_data 的 token_used = %v, want [42]", tokenUsed)
	}
}
