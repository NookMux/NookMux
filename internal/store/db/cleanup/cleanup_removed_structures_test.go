package dbcleanup

import (
	"bytes"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/NookMux/NookMux/internal/store/usedata"
	"github.com/NookMux/NookMux/internal/store/user"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

// 本文件验证按结构做清理的三个函数（Telegram / Discord / 自定义 OAuth、token_setting、
// quota_data 的缓存统计列）：旧结构删干净、其余数据原样保留、重复执行不报错、成功路径
// 不输出 SysError；删列、删表、删配置行失败时返回错误，错误里带着出错的列、表或
// 配置键，出错之后的步骤不再执行。

// errFaultInjected 是故障注入让语句失败时返回的错误。
var errFaultInjected = errors.New("注入的数据库错误")

var faultSequence atomic.Int64

// callbackSlot 是某一类语句的回调挂载点。
type callbackSlot struct {
	add    func(name string, fn func(*gorm.DB)) error
	remove func(name string) error
}

// injectFault 让 match 命中的语句在执行前即以 errFaultInjected 失败，返回的函数撤销注入，
// 测试结束时也会撤销。
func injectFault(t *testing.T, slot callbackSlot, match func(*gorm.DB) bool) (stop func()) {
	t.Helper()

	name := fmt.Sprintf("test:fault_%d", faultSequence.Add(1))
	if err := slot.add(name, func(tx *gorm.DB) {
		if match(tx) {
			_ = tx.AddError(errFaultInjected)
		}
	}); err != nil {
		t.Fatalf("注册故障注入回调失败: %v", err)
	}
	var once sync.Once
	stop = func() {
		once.Do(func() {
			if err := slot.remove(name); err != nil {
				t.Errorf("移除故障注入回调失败: %v", err)
			}
		})
	}
	t.Cleanup(stop)
	return stop
}

// failDeletes 让 match 命中的删除语句在执行前失败，其余语句不受影响。
func failDeletes(t *testing.T, handle *gorm.DB, match func(*gorm.DB) bool) (stop func()) {
	t.Helper()

	deletes := handle.Callback().Delete()
	return injectFault(t, callbackSlot{add: deletes.Before("gorm:delete").Register, remove: deletes.Remove}, match)
}

// deleteOfOptionRow 判定一条删除语句删的是配置键 key 所在的行（按键逐行删除的写法）。
func deleteOfOptionRow(key string) func(*gorm.DB) bool {
	return func(tx *gorm.DB) bool {
		return tx.Statement.Table == "options" && whereEqualsOptionKey(tx, key)
	}
}

// deleteFromOptions 判定一条删除语句删的是 options 表。
func deleteFromOptions(tx *gorm.DB) bool {
	return tx.Statement.Table == "options"
}

// failNthRawStatement 让 SQL 含有 fragment 的第 nth 条（从 1 计）原生语句失败，其余语句
// 不受影响。Migrator 的 DDL 都以原生语句执行。
func failNthRawStatement(t *testing.T, handle *gorm.DB, fragment string, nth int64) (stop func()) {
	t.Helper()

	var seen atomic.Int64
	raw := handle.Callback().Raw()
	return injectFault(t, callbackSlot{add: raw.Before("gorm:raw").Register, remove: raw.Remove},
		func(tx *gorm.DB) bool {
			if !strings.Contains(tx.Statement.SQL.String(), fragment) {
				return false
			}
			return seen.Add(1) == nth
		})
}

// countWrites 统计 handle 上发出的写语句：create、update、delete 三类回调与原生 Exec。
// 返回的函数给出到目前为止的计数。
func countWrites(t *testing.T, handle *gorm.DB) func() int64 {
	t.Helper()

	var count atomic.Int64
	callbacks := handle.Callback()
	slots := []callbackSlot{
		{add: callbacks.Raw().Before("gorm:raw").Register, remove: callbacks.Raw().Remove},
		{add: callbacks.Create().Before("gorm:create").Register, remove: callbacks.Create().Remove},
		{add: callbacks.Update().Before("gorm:update").Register, remove: callbacks.Update().Remove},
		{add: callbacks.Delete().Before("gorm:delete").Register, remove: callbacks.Delete().Remove},
	}
	for i, slot := range slots {
		name := fmt.Sprintf("test:count_%d_%d", faultSequence.Add(1), i)
		if err := slot.add(name, func(*gorm.DB) { count.Add(1) }); err != nil {
			t.Fatalf("注册语句计数回调失败: %v", err)
		}
		t.Cleanup(func() {
			if err := slot.remove(name); err != nil {
				t.Errorf("移除语句计数回调失败: %v", err)
			}
		})
	}
	return count.Load
}

// captureSysError 把 common.SysError 的输出接到返回的缓冲区，测试结束后复原。
func captureSysError(t *testing.T) *bytes.Buffer {
	t.Helper()

	var buffer bytes.Buffer
	previous := gin.DefaultErrorWriter
	gin.DefaultErrorWriter = &buffer
	t.Cleanup(func() { gin.DefaultErrorWriter = previous })
	return &buffer
}

// assertNoSysError 断言被测的清理没有输出 SysError。
func assertNoSysError(t *testing.T, logs *bytes.Buffer) {
	t.Helper()

	if logs.Len() > 0 {
		t.Errorf("不应输出 SysError，得到: %s", logs.String())
	}
}

// requireFaultError 断言 err 带着注入的数据库错误，并且提到了 mention 指出的列、表或
// 配置键。
func requireFaultError(t *testing.T, err error, mention string) {
	t.Helper()

	if !errors.Is(err, errFaultInjected) {
		t.Fatalf("应返回带注入错误的错误，得到 %v", err)
	}
	if !strings.Contains(err.Error(), mention) {
		t.Errorf("错误 %q 应提到 %s", err.Error(), mention)
	}
}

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

// legacyQuotaData 是经典数据看板下线之前的 quota_data 表（daea77c5e）：比现在多三列
// 缓存统计。
type legacyQuotaData struct {
	usedatastore.QuotaData
	InputTokens         int `gorm:"column:input_tokens;default:0"`
	CacheHitTokens      int `gorm:"column:cache_hit_tokens;default:0"`
	CacheCreationTokens int `gorm:"column:cache_creation_tokens;default:0"`
}

func (legacyQuotaData) TableName() string { return "quota_data" }

// removedQuotaDataCacheColumns 是经典数据看板留在 quota_data 表里的三列。
var removedQuotaDataCacheColumns = []string{"input_tokens", "cache_hit_tokens", "cache_creation_tokens"}

// insertRow 以 map 行给表写入一行。
func insertRow(t *testing.T, handle *gorm.DB, table string, row map[string]any) {
	t.Helper()

	if err := handle.Table(table).Create(&row).Error; err != nil {
		t.Fatalf("写入表 %s 失败: %v", table, err)
	}
}

// loadValue 读回 table 里 whereColumn 等于 matched 的那一行的 column 列。
func loadValue(t *testing.T, handle *gorm.DB, table, column, whereColumn string, matched any) any {
	t.Helper()

	var values []any
	if err := handle.Table(table).Where(whereColumn+" = ?", matched).Pluck(column, &values).Error; err != nil {
		t.Fatalf("读回表 %s 的 %s 失败: %v", table, column, err)
	}
	if len(values) != 1 {
		t.Fatalf("表 %s 里 %s = %v 的行数 = %d, want 1", table, whereColumn, matched, len(values))
	}
	return values[0]
}

// assertColumns 断言 model 对应的表里，removed 的列都不在，kept 的列都在。
func assertColumns(t *testing.T, handle *gorm.DB, model any, removed, kept []string) {
	t.Helper()

	migrator := handle.Migrator()
	for _, column := range removed {
		if migrator.HasColumn(model, column) {
			t.Errorf("列 %s 仍在", column)
		}
	}
	for _, column := range kept {
		if !migrator.HasColumn(model, column) {
			t.Errorf("列 %s 不在了", column)
		}
	}
}

// openLegacyOAuthDB 建一个内存 SQLite 库，按旧版本的结构建出 users、
// custom_oauth_providers、user_oauth_bindings 与 options 表，各写入旧数据。
func openLegacyOAuthDB(t *testing.T) *gorm.DB {
	t.Helper()

	handle := openOptionsTestDB(t, true)
	if err := handle.AutoMigrate(&legacyOAuthUser{}, &legacyCustomOAuthProvider{}, &legacyUserOAuthBinding{}); err != nil {
		t.Fatalf("建旧版本的结构失败: %v", err)
	}
	insertRow(t, handle, "users", map[string]any{
		"username": "legacy-user", "password": "placeholder", "display_name": "旧用户",
		"quota": 7, "discord_id": "discord-legacy", "telegram_id": "telegram-legacy",
	})
	insertRow(t, handle, "custom_oauth_providers", map[string]any{"slug": "legacy-provider", "client_id": "client-legacy"})
	insertRow(t, handle, "user_oauth_bindings", map[string]any{"user_id": 1, "provider_id": 1, "provider_user_id": "provider-user-legacy"})
	for _, key := range removedOAuthOptionKeys {
		createOptionRow(t, handle, key)
	}
	return handle
}

// assertOAuthLegacyGone 断言 Telegram 登录、Discord OAuth 与自定义 OAuth 提供商的列与表
// 都已不在，users 表里那一行的其余列原样保留。
func assertOAuthLegacyGone(t *testing.T, handle *gorm.DB) {
	t.Helper()

	assertColumns(t, handle, &userstore.User{}, []string{"discord_id", "telegram_id"}, []string{"id", "username", "quota"})
	for _, table := range []string{"custom_oauth_providers", "user_oauth_bindings"} {
		if handle.Migrator().HasTable(table) {
			t.Errorf("表 %s 仍在", table)
		}
	}
	if got := loadValue(t, handle, "users", "quota", "username", "legacy-user"); got != int64(7) {
		t.Errorf("清理之后用户的 quota = %v (%T), want 7", got, got)
	}
}

// openLegacyQuotaDataDB 建一个内存 SQLite 库，按旧版本的结构建出 quota_data 表并写入一行。
func openLegacyQuotaDataDB(t *testing.T) *gorm.DB {
	t.Helper()

	handle := openOptionsTestDB(t, false)
	if err := handle.AutoMigrate(&legacyQuotaData{}); err != nil {
		t.Fatalf("建旧版本的 quota_data 表失败: %v", err)
	}
	insertRow(t, handle, "quota_data", map[string]any{
		"user_id": 1, "username": "legacy-user", "model_name": "gpt-legacy", "created_at": 1,
		"token_used": 42, "count": 3, "quota": 99,
		"input_tokens": 11, "cache_hit_tokens": 7, "cache_creation_tokens": 5,
	})
	return handle
}

// assertQuotaDataCacheColumnsGone 断言三列缓存统计都不在，quota_data 那一行的其余列原样
// 保留。
func assertQuotaDataCacheColumnsGone(t *testing.T, handle *gorm.DB) {
	t.Helper()

	assertColumns(t, handle, &usedatastore.QuotaData{}, removedQuotaDataCacheColumns, []string{"id", "model_name", "token_used"})
	if got := loadValue(t, handle, "quota_data", "token_used", "model_name", "gpt-legacy"); got != int64(42) {
		t.Errorf("清理之后 quota_data 的 token_used = %v (%T), want 42", got, got)
	}
}

// TestCleanupRemovedOAuthRemovesLegacySchema 库里留着 Telegram 登录、Discord OAuth 与
// 自定义 OAuth 提供商的列、表与配置行时，清理把它们全部删除，users 表那一行的其余列
// 原样保留；再次执行不报错。成功路径不输出 SysError。
func TestCleanupRemovedOAuthRemovesLegacySchema(t *testing.T) {
	handle := openLegacyOAuthDB(t)
	logs := captureSysError(t)

	if err := CleanupRemovedOAuth(); err != nil {
		t.Fatalf("CleanupRemovedOAuth 失败: %v", err)
	}
	assertOAuthLegacyGone(t, handle)
	assertOptionRows(t, nil)

	if err := CleanupRemovedOAuth(); err != nil {
		t.Fatalf("再次 CleanupRemovedOAuth 失败: %v", err)
	}
	assertOAuthLegacyGone(t, handle)
	assertOptionRows(t, nil)
	assertNoSysError(t, logs)
}

// TestCleanupRemovedOAuthReturnsErrors 删列、删表、删配置行失败时清理返回错误，错误里
// 带着出错的列、表或配置键，出错之后的步骤不再执行。
func TestCleanupRemovedOAuthReturnsErrors(t *testing.T) {
	t.Run("删列失败", func(t *testing.T) {
		handle := openLegacyOAuthDB(t)
		logs := captureSysError(t)
		// SQLite 删列时先把表重建为 users__temp，让重建的第一条语句失败。
		failNthRawStatement(t, handle, "`users__temp`", 1)

		requireFaultError(t, CleanupRemovedOAuth(), "users.discord_id")
		// 出错即停：两列、两张表与配置行都没有动。
		assertColumns(t, handle, &userstore.User{}, nil, []string{"discord_id", "telegram_id"})
		for _, table := range []string{"custom_oauth_providers", "user_oauth_bindings"} {
			if !handle.Migrator().HasTable(table) {
				t.Errorf("表 %s 不应被删除", table)
			}
		}
		assertOptionRows(t, removedOAuthOptionKeys)
		assertNoSysError(t, logs)
	})

	t.Run("删表失败", func(t *testing.T) {
		handle := openLegacyOAuthDB(t)
		logs := captureSysError(t)
		failNthRawStatement(t, handle, "DROP TABLE IF EXISTS `custom_oauth_providers`", 1)

		requireFaultError(t, CleanupRemovedOAuth(), "custom_oauth_providers")
		// 列在表之前删，已经删掉；出错之后的第二张表与配置行都没有动。
		assertColumns(t, handle, &userstore.User{}, []string{"discord_id", "telegram_id"}, nil)
		for _, table := range []string{"custom_oauth_providers", "user_oauth_bindings"} {
			if !handle.Migrator().HasTable(table) {
				t.Errorf("表 %s 不应被删除", table)
			}
		}
		assertOptionRows(t, removedOAuthOptionKeys)
		assertNoSysError(t, logs)
	})

	for i, key := range removedOAuthOptionKeys {
		t.Run("删配置行失败 "+key, func(t *testing.T) {
			handle := openLegacyOAuthDB(t)
			logs := captureSysError(t)
			failDeletes(t, handle, deleteOfOptionRow(key))

			requireFaultError(t, CleanupRemovedOAuth(), key)
			// 列与表在配置行之前删，已经删掉；出错之前的配置键已删，它自己与之后的没动。
			assertOAuthLegacyGone(t, handle)
			assertOptionRows(t, removedOAuthOptionKeys[i:])
			assertNoSysError(t, logs)
		})
	}
}

// TestCleanupRemovedTokenSettingRemovesRow token_setting.max_user_tokens 那一行被删除，在用
// 的配置行不动；键已经不在时再执行不报错。成功路径不输出 SysError。
func TestCleanupRemovedTokenSettingRemovesRow(t *testing.T) {
	handle := openOptionsTestDB(t, true)
	createOptionRow(t, handle, "token_setting.max_user_tokens")
	createOptionRow(t, handle, "Notice")
	logs := captureSysError(t)

	if err := CleanupRemovedTokenSetting(); err != nil {
		t.Fatalf("CleanupRemovedTokenSetting 失败: %v", err)
	}
	assertOptionRows(t, []string{"Notice"})

	if err := CleanupRemovedTokenSetting(); err != nil {
		t.Fatalf("键已经不在时 CleanupRemovedTokenSetting 失败: %v", err)
	}
	assertOptionRows(t, []string{"Notice"})
	assertNoSysError(t, logs)
}

// TestCleanupRemovedTokenSettingReturnsError 删除失败、options 表不存在时都返回错误：调用
// 点在 AutoMigrate 之后，这两种情况都不是可以容忍的。
func TestCleanupRemovedTokenSettingReturnsError(t *testing.T) {
	const key = "token_setting.max_user_tokens"

	t.Run("删除失败", func(t *testing.T) {
		handle := openOptionsTestDB(t, true)
		createOptionRow(t, handle, key)
		logs := captureSysError(t)
		failDeletes(t, handle, deleteOfOptionRow(key))

		requireFaultError(t, CleanupRemovedTokenSetting(), key)
		assertOptionRows(t, []string{key})
		assertNoSysError(t, logs)
	})

	t.Run("表不存在", func(t *testing.T) {
		openOptionsTestDB(t, false)
		logs := captureSysError(t)

		if err := CleanupRemovedTokenSetting(); err == nil {
			t.Fatal("options 表不存在时应返回错误")
		}
		assertNoSysError(t, logs)
	})
}

// TestCleanupRemovedQuotaDataCacheStatsDropsLegacyColumns quota_data 带着经典数据看板的三列
// 时，清理把三列删除，那一行的其余列原样保留；再次执行不报错。成功路径不输出 SysError。
func TestCleanupRemovedQuotaDataCacheStatsDropsLegacyColumns(t *testing.T) {
	handle := openLegacyQuotaDataDB(t)
	logs := captureSysError(t)

	if err := CleanupRemovedQuotaDataCacheStats(handle); err != nil {
		t.Fatalf("CleanupRemovedQuotaDataCacheStats 失败: %v", err)
	}
	assertQuotaDataCacheColumnsGone(t, handle)

	if err := CleanupRemovedQuotaDataCacheStats(handle); err != nil {
		t.Fatalf("再次 CleanupRemovedQuotaDataCacheStats 失败: %v", err)
	}
	assertQuotaDataCacheColumnsGone(t, handle)
	assertNoSysError(t, logs)
}

// TestCleanupRemovedQuotaDataCacheStatsReturnsError 三列里任何一列删除失败时清理返回错误
// 并带着列名，它之后的列不再处理。
func TestCleanupRemovedQuotaDataCacheStatsReturnsError(t *testing.T) {
	// SQLite 每删一列重建一次表，重建时有三条语句带 quota_data__temp（建临时表、搬数据、
	// 改名），第 nth 列的重建从第 3(n-1)+1 条这样的语句开始。
	const rebuildFragment = "`quota_data__temp`"
	for i, column := range removedQuotaDataCacheColumns {
		t.Run("删列失败 "+column, func(t *testing.T) {
			handle := openLegacyQuotaDataDB(t)
			logs := captureSysError(t)
			failNthRawStatement(t, handle, rebuildFragment, int64(3*i+1))

			requireFaultError(t, CleanupRemovedQuotaDataCacheStats(handle), "quota_data."+column)
			assertColumns(t, handle, &usedatastore.QuotaData{}, removedQuotaDataCacheColumns[:i], removedQuotaDataCacheColumns[i:])
			if got := loadValue(t, handle, "quota_data", "token_used", "model_name", "gpt-legacy"); got != int64(42) {
				t.Errorf("删除失败之后 quota_data 的 token_used = %v (%T), want 42", got, got)
			}
			assertNoSysError(t, logs)
		})
	}
}

// TestCleanupRemovedStructuresAreNoOpOnCleanDatabase 库里没有任何旧结构时三个清理都不
// 报错、不写任何行、不输出 SysError，重复执行结果相同。
func TestCleanupRemovedStructuresAreNoOpOnCleanDatabase(t *testing.T) {
	handle := openOptionsTestDB(t, true)
	createOptionRow(t, handle, "Notice")
	logs := captureSysError(t)

	for range 2 {
		if err := CleanupRemovedOAuth(); err != nil {
			t.Fatalf("CleanupRemovedOAuth 失败: %v", err)
		}
		if err := CleanupRemovedTokenSetting(); err != nil {
			t.Fatalf("CleanupRemovedTokenSetting 失败: %v", err)
		}
		if err := CleanupRemovedQuotaDataCacheStats(handle); err != nil {
			t.Fatalf("CleanupRemovedQuotaDataCacheStats 失败: %v", err)
		}
		assertOptionRows(t, []string{"Notice"})
	}
	assertNoSysError(t, logs)
}
