package dbcleanup

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"testing"

	_ "github.com/NookMux/NookMux/internal/config/console"
	_ "github.com/NookMux/NookMux/internal/config/dashboard"
	"github.com/NookMux/NookMux/internal/config/manager"
	"github.com/NookMux/NookMux/internal/store/db"
	"github.com/NookMux/NookMux/internal/store/dialect"
	"github.com/NookMux/NookMux/internal/store/option"
	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
)

// openOptionsTestDB 建一个内存 SQLite 库并让 dbstore.DB 指向它，测试结束后关闭并复原。
// migrateOptions 为真时建好 options 表。
func openOptionsTestDB(t *testing.T, migrateOptions bool) *gorm.DB {
	t.Helper()
	handle, err := gorm.Open(sqlite.Open(fmt.Sprintf("file:%s?mode=memory&cache=shared", t.Name())), &gorm.Config{})
	if err != nil {
		t.Fatalf("打开内存 SQLite 库失败: %v", err)
	}
	if migrateOptions {
		migrateOptionsTable(t, handle)
	}
	previousDB := dbstore.DB
	dbstore.DB = dbstore.NewHandle(handle, dialect.SQLite)
	t.Cleanup(func() {
		if sqlDB, err := handle.DB(); err == nil {
			_ = sqlDB.Close()
		}
		dbstore.DB = previousDB
	})
	return handle
}

func migrateOptionsTable(t *testing.T, handle *gorm.DB) {
	t.Helper()
	if err := handle.AutoMigrate(&optionstore.Option{}); err != nil {
		t.Fatalf("建 options 表失败: %v", err)
	}
}

// createOptionRow 以 map 行写入一行配置，取值写成 value:<键>。
func createOptionRow(t *testing.T, handle *gorm.DB, key string) {
	t.Helper()
	row := map[string]any{"key": key, "value": "value:" + key}
	if err := handle.Model(&optionstore.Option{}).Create(row).Error; err != nil {
		t.Fatalf("写入配置行 %s 失败: %v", key, err)
	}
}

// loadOptionRows 读回 options 表的全部行。
func loadOptionRows(t *testing.T) map[string]string {
	t.Helper()
	rows, err := optionstore.AllOption()
	if err != nil {
		t.Fatalf("读回 options 表失败: %v", err)
	}
	got := make(map[string]string, len(rows))
	for _, row := range rows {
		got[row.Key] = row.Value
	}
	return got
}

// liveOptionKeys 给出仍在使用的配置键：全部已注册的配置模块键，加上一批不经配置模块
// 注册的键与手动迁移接口仍要读取的旧控制台键。console 与 dashboard 两个包只为注册而
// 导入，先确认它们在测试进程里注册上了。
func liveOptionKeys(t *testing.T) []string {
	t.Helper()
	registered := manager.GlobalConfig.ExportAllConfigs()
	for _, key := range []string{"console_setting.api_info", "dashboard_config.quota_data_enabled"} {
		if _, ok := registered[key]; !ok {
			t.Fatalf("已注册的配置键里缺少 %s", key)
		}
	}
	return append(slices.Sorted(maps.Keys(registered)),
		"ModelPrice", "ModelRatio", "PreConsumedQuota", "Notice", "ServerAddress", "SensitiveWords",
		"SidebarModulesAdmin", "HeaderNavModules",
		"ApiInfo", "Announcements", "FAQ", "UptimeKumaUrl", "UptimeKumaSlug",
	)
}

// removedOptionKeysForTest 给出测试用的废弃键：先点名必须列入清单的几个键（不取自清单
// 本身，清单漏掉它们时测试才会失败），再是清单里精确匹配的全部键与整体下线的前缀下的
// 几个键（含清单之外的键名，前缀下的任何键都要删）。同一个键只出现一次。
func removedOptionKeysForTest() []string {
	keys := []string{
		"fetch_setting.whitelist_domains", "fetch_setting.whitelist_ips",
		"TelegramOAuthEnabled", "TelegramBotToken", "discord.client_id", "discord.client_secret",
		"oidc.client_secret", "oidc.scopes",
		"qwen.model_ratio", "qwen.sync_image_models",
		"subscription_setting.payment_mode",
		"theme.frontend", "theme.backend",
	}
	for _, key := range removedOptionKeys {
		if !slices.Contains(keys, key) {
			keys = append(keys, key)
		}
	}
	return keys
}

// TestIsRemovedOptionKey 清单里的键与前缀下的键命中；与它们形态相近的在用键不命中。
func TestIsRemovedOptionKey(t *testing.T) {
	for _, key := range removedOptionKeysForTest() {
		if !isRemovedOptionKey(key) {
			t.Errorf("isRemovedOptionKey(%q) = false, want true", key)
		}
	}
	for _, key := range []string{
		// 在用键，以及它们的小写旧键名：在不区分大小写的库上两者是同一行
		"ModelPrice", "ModelRatio", "modelPrice", "modelRatio",
		// 以废弃键为前缀、或是废弃键更名后的后继键
		"minimax.voice_whitelist_enabled", "claude.model_headers_settings",
		"fetch_setting.domain_list", "fetch_setting.ip_list",
		"gemini.safety_settings", "gemini.version_settings", "PreConsumedQuota",
		"general_setting.docs_link", "console_setting.uptime_kuma_groups",
		// 以废弃键或前缀的字符串开头，但本身不是它们
		"qwen", "qwenx.model_ratio", "oidcs.enabled", "global.thinking_model_blacklistx",
		// 含有前缀的字符串，但不以它开头
		"xqwen.model_ratio", "general_setting.theme.frontend",
		// 其它在用键
		"Notice", "ApiInfo", "Announcements", "FAQ", "UptimeKumaUrl", "UptimeKumaSlug", "",
	} {
		if isRemovedOptionKey(key) {
			t.Errorf("isRemovedOptionKey(%q) = true, want false", key)
		}
	}
}

// TestCleanupRemovedOptionsRemovesOnlyRemovedKeys 写入废弃键、在用键与在用键的小写旧键名
// 各一批，执行清理：废弃键全部删除，在用键连同取值原样保留，小写的 modelPrice、
// modelRatio 原样保留，表里不留下任何别的行。清理每次启动都执行：两次执行之间重新
// 写入的废弃键在第二次执行时同样被清掉。
func TestCleanupRemovedOptionsRemovesOnlyRemovedKeys(t *testing.T) {
	handle := openOptionsTestDB(t, true)
	live := append(liveOptionKeys(t), lowercaseRatioOptionKeys...)
	removed := removedOptionKeysForTest()
	for _, key := range live {
		createOptionRow(t, handle, key)
	}
	for _, key := range removed {
		createOptionRow(t, handle, key)
	}

	if err := CleanupRemovedOptions(); err != nil {
		t.Fatalf("CleanupRemovedOptions 失败: %v", err)
	}
	assertOptionRows(t, live)

	// 升级之后又导入的旧配置行：下一次启动照常清理。
	for _, key := range removed {
		createOptionRow(t, handle, key)
	}
	if err := CleanupRemovedOptions(); err != nil {
		t.Fatalf("第二次 CleanupRemovedOptions 失败: %v", err)
	}
	assertOptionRows(t, live)
}

// assertOptionRows 断言 options 表里恰好是 wantKept 的全部行，取值为写入时的
// value:<键>，废弃键一行不剩，也没有别的行。
func assertOptionRows(t *testing.T, wantKept []string) {
	t.Helper()
	got := loadOptionRows(t)
	for _, key := range removedOptionKeysForTest() {
		if _, ok := got[key]; ok {
			t.Errorf("废弃键 %s 仍在 options 表里", key)
		}
	}
	for _, key := range wantKept {
		if value := got[key]; value != "value:"+key {
			t.Errorf("键 %s = %q, want %q", key, value, "value:"+key)
		}
	}
	if len(got) != len(wantKept) {
		t.Errorf("options 表共 %d 行, want %d 行", len(got), len(wantKept))
	}
}

// TestCleanupRemovedOptionsReturnsErrors 读键或删除失败时清理返回错误并带着数据库错误
// 本身，已写入的行原样不动；故障解除之后再执行即可完成清理。
func TestCleanupRemovedOptionsReturnsErrors(t *testing.T) {
	const obsoleteKey = "WeChatServerToken"
	var stopDeletes func()
	tests := []struct {
		name string
		// arrange 让库处于清理会失败的状态，为 nil 时库保持刚打开的空库。
		arrange func(t *testing.T, handle *gorm.DB)
		// injected 报告故障来自注入：此时返回的错误应带着注入的数据库错误。
		// rowLeft 报告清理失败之后库里应留着 arrange 写入的那个废弃键。
		injected bool
		rowLeft  bool
		// repair 解除故障，并保证库里有待清理的废弃键。
		repair func(t *testing.T, handle *gorm.DB)
	}{
		{
			name:    "读键失败",
			arrange: nil, // 库里没有 options 表
			repair: func(t *testing.T, handle *gorm.DB) {
				t.Helper()
				migrateOptionsTable(t, handle)
				createOptionRow(t, handle, obsoleteKey)
			},
		},
		{
			name: "删除失败",
			arrange: func(t *testing.T, handle *gorm.DB) {
				t.Helper()
				migrateOptionsTable(t, handle)
				createOptionRow(t, handle, obsoleteKey)
				stopDeletes = failDeletes(t, handle, deleteFromOptions)
			},
			injected: true,
			rowLeft:  true,
			repair: func(t *testing.T, handle *gorm.DB) {
				t.Helper()
				stopDeletes()
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			handle := openOptionsTestDB(t, false)
			if tt.arrange != nil {
				tt.arrange(t, handle)
			}

			err := CleanupRemovedOptions()
			if tt.injected && !errors.Is(err, errFaultInjected) {
				t.Fatalf("%s：清理失败时应返回带注入错误的错误，得到 %v", tt.name, err)
			}
			if !tt.injected && err == nil {
				t.Fatalf("%s：清理失败时应返回错误", tt.name)
			}
			if tt.rowLeft {
				if value := loadOptionRows(t)[obsoleteKey]; value != "value:"+obsoleteKey {
					t.Errorf("%s：删除失败的废弃键 %s = %q, want 原样保留为 %q", tt.name, obsoleteKey, value, "value:"+obsoleteKey)
				}
			}

			tt.repair(t, handle)
			if err := CleanupRemovedOptions(); err != nil {
				t.Fatalf("%s：故障解除后 CleanupRemovedOptions 失败: %v", tt.name, err)
			}
			assertOptionRows(t, nil)
		})
	}
}
