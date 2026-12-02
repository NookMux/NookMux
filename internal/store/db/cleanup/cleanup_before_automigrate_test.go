package dbcleanup

import (
	"testing"

	"github.com/NookMux/NookMux/internal/store/option"
	"github.com/NookMux/NookMux/internal/store/user"
	"gorm.io/gorm"
)

// openLegacyOAuthSchemaWithoutOptions 打开一个内存 SQLite 库，只有旧版本 users 表的两列与
// 自定义 OAuth 提供商的两张表，没有 options 表。
func openLegacyOAuthSchemaWithoutOptions(t *testing.T) *gorm.DB {
	t.Helper()

	handle := openOptionsTestDB(t, false)
	if err := handle.AutoMigrate(&legacyOAuthUser{}, &legacyCustomOAuthProvider{}, &legacyUserOAuthBinding{}); err != nil {
		t.Fatalf("建旧版本的结构失败: %v", err)
	}
	return handle
}

// TestCleanupRemovedOAuthWithoutOptionsTable 清理排在 AutoMigrate 之前，空库上 options 表
// 还没有建出：库里没有可清理的对象时不报错、不发出任何写语句、不输出 SysError。
func TestCleanupRemovedOAuthWithoutOptionsTable(t *testing.T) {
	handle := openOptionsTestDB(t, false)
	logs := captureSysError(t)
	writes := countWrites(t, handle)

	if err := CleanupRemovedOAuth(); err != nil {
		t.Fatalf("CleanupRemovedOAuth 失败: %v", err)
	}
	if got := writes(); got != 0 {
		t.Errorf("空库上清理发出了 %d 条写语句, want 0", got)
	}
	assertNoSysError(t, logs)
}

// TestCleanupRemovedOAuthDropsLegacySchemaWithoutOptionsTable options 表还没有建出的库里留着
// 旧版本的列与表时，清理把它们删除并且不报错：旧列、旧表的清理不依赖 AutoMigrate。
func TestCleanupRemovedOAuthDropsLegacySchemaWithoutOptionsTable(t *testing.T) {
	handle := openLegacyOAuthSchemaWithoutOptions(t)
	logs := captureSysError(t)

	if err := CleanupRemovedOAuth(); err != nil {
		t.Fatalf("CleanupRemovedOAuth 失败: %v", err)
	}

	assertColumns(t, handle, &userstore.User{}, []string{"discord_id", "telegram_id"}, []string{"id", "username"})
	for _, table := range []string{"custom_oauth_providers", "user_oauth_bindings"} {
		if handle.Migrator().HasTable(table) {
			t.Errorf("表 %s 仍在", table)
		}
	}
	if handle.Migrator().HasTable(&optionstore.Option{}) {
		t.Error("清理不应建出 options 表")
	}
	assertNoSysError(t, logs)
}
