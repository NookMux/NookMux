package dbmigrate

import (
	"testing"

	"github.com/NookMux/NookMux/internal/store/db"
	"github.com/NookMux/NookMux/internal/store/option"
	"github.com/NookMux/NookMux/internal/store/storetest"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// removedOptionRows 是旧版本留在 options 表里的废弃配置行：每个已下线的功能取一到两个
// 键，取值是占位内容。
var removedOptionRows = map[string]string{
	// 微信登录、OIDC 登录、Creem 支付
	"WeChatAuthEnabled": "true",
	"WeChatServerToken": "placeholder",
	"OIDCEnabled":       "true",
	"CreemApiKey":       "placeholder",
	// 图片输入倍率、MiniMax 音色白名单
	"ImageRatio":              "{}",
	"minimax.voice_whitelist": "[\"voice-a\"]",
	// 绘图代理与任务日志、演示站点模式
	"Midjourney":      "{}",
	"TaskEnabled":     "true",
	"DemoSiteEnabled": "true",
	// 早期版本遗留的键
	"BytesNumber2Quota":      "500000",
	"GeminiSafetySettings":   "{}",
	"ShouldPreConsumedQuota": "1000",
	// 抓取设置里更名之前的域名与 IP 名单
	"fetch_setting.whitelist_domains": "[\"legacy.example.test\"]",
	"fetch_setting.whitelist_ips":     "[\"10.0.0.0/8\"]",
	// 模型设置
	"global.thinking_model_blacklist":            "[]",
	"claude.headers_settings":                    "{}",
	"gemini.remove_function_response_id_enabled": "true",
	"general_setting.custom_currency_symbol":     "$",
	"console_setting.uptime_kuma_url":            "https://status.example.test",
	// 配置模块整体下线的前缀
	"oidc.client_secret":                "placeholder",
	"qwen.context_pricing":              "{}",
	"subscription_setting.payment_mode": "both",
	"theme.frontend":                    "default",
}

// keptOptionRows 是仍在使用的配置行。除普通键外，收了几行与废弃键形态相近的：
// 后继键、同一配置模块里的在用字段、以废弃键开头的在用键，以及手动迁移接口
// /api/option/migrate_console_setting 仍要读取的旧控制台键。
var keptOptionRows = map[string]string{
	"ModelPrice":                         "{\"placeholder-model\":30}",
	"ModelRatio":                         "{\"placeholder-model\":1}",
	"PreConsumedQuota":                   "1000",
	"Notice":                             "keep",
	"minimax.voice_whitelist_enabled":    "false",
	"claude.model_headers_settings":      "{}",
	"gemini.safety_settings":             "{}",
	"gemini.version_settings":            "{}",
	"general_setting.docs_link":          "https://docs.example.test",
	"console_setting.uptime_kuma_groups": "[]",
	// 抓取设置里更名之后的域名与 IP 名单
	"fetch_setting.domain_list": "[\"api.example.test\"]",
	"fetch_setting.ip_list":     "[\"192.0.2.0/24\"]",
	"ApiInfo":                   "[]",
	"Announcements":             "[]",
	"FAQ":                       "[]",
	"UptimeKumaUrl":             "https://status.example.test",
	"UptimeKumaSlug":            "placeholder",
}

// legacyLowercaseRatioKeys 是在用键 ModelPrice、ModelRatio 的小写旧键名（379dbc5da 之前的
// 写法）。
var legacyLowercaseRatioKeys = map[string]string{
	"ModelPrice": "modelPrice",
	"ModelRatio": "modelRatio",
}

// TestLiveBootCleansRemovedOptions 旧版本的库在 options 表里留着已下线功能的配置行时，
// 主节点走一遍生产启动路径（InitDB）后这些行被删除，在用的配置行连同取值原样保留。
// 清理每次启动都执行：启动之后又出现的废弃行在再次 InitDB 时同样被清掉。
//
// 在用键 ModelPrice、ModelRatio 以小写旧键名（379dbc5da 之前的写法）写入：InitDB 把它们
// 归到规范键，取值不变。SQLite 与 PG 系区分 key 的大小写，小写旧键名与在用键两行并存时
// 小写的那一行作为残留删除；MySQL 默认排序规则与达梦（CASE_SENSITIVE=N）不区分大小写，
// 小写旧键名就是在用的倍率配置那一行，直接改成规范键。
func TestLiveBootCleansRemovedOptions(t *testing.T) {
	target := storetest.Boot(t)
	storetest.RunAsMaster(t)
	seedRemovedOptionsLegacyRows(t, target.Kind)

	if err := InitDB(); err != nil {
		t.Fatalf("InitDB 失败: %v", err)
	}
	assertRemovedOptionsCleaned(t)

	// 启动之后又出现的废弃行（例如重新导入了旧版本的配置）：下一次启动照常清理。
	for key, value := range removedOptionRows {
		createOptionRow(t, dbstore.DB.DB, key, value)
	}
	if err := InitDB(); err != nil {
		t.Fatalf("再次 InitDB 失败: %v", err)
	}
	assertRemovedOptionsCleaned(t)
}

// seedRemovedOptionsLegacyRows 按旧版本库的状态准备主库：建好 options 表，写入废弃行与
// 在用行。在用行 ModelPrice、ModelRatio 以小写旧键名写入：不区分大小写的库上它就是在用
// 配置的那一行，只容得下这一行；区分大小写的库上再写入正常写法的在用行，与小写旧键并存。
func seedRemovedOptionsLegacyRows(t *testing.T, kind storetest.Kind) {
	t.Helper()

	handle := openMainDBForSeeding(t)
	if err := handle.AutoMigrate(&optionstore.Option{}); err != nil {
		t.Fatalf("建 options 表失败: %v", err)
	}
	for key, value := range removedOptionRows {
		createOptionRow(t, handle, key, value)
	}
	for key, value := range keptOptionRows {
		if lowercase, ok := legacyLowercaseRatioKeys[key]; ok {
			createOptionRow(t, handle, lowercase, value)
			continue
		}
		createOptionRow(t, handle, key, value)
	}

	// 库是否把仅大小写不同的两个键视作同一个键，由库自己对 key 列的等值比较给出。
	var aliased int64
	if err := handle.Model(&optionstore.Option{}).
		Where(clause.Eq{Column: clause.Column{Name: "key"}, Value: "MODELPRICE"}).Count(&aliased).Error; err != nil {
		t.Fatalf("统计 key = MODELPRICE 的行失败: %v", err)
	}
	if aliased == 1 {
		t.Logf("%s 库不区分 key 的大小写：modelPrice 与 ModelPrice 是同一行", kind)
		return
	}
	t.Logf("%s 库区分 key 的大小写：modelPrice 与 ModelPrice 两行并存", kind)
	for key, value := range keptOptionRows {
		if _, ok := legacyLowercaseRatioKeys[key]; ok {
			createOptionRow(t, handle, key, value)
		}
	}
}

// createOptionRow 以 map 行写入一行配置。
func createOptionRow(t *testing.T, handle *gorm.DB, key, value string) {
	t.Helper()

	if err := handle.Model(&optionstore.Option{}).Create(map[string]any{"key": key, "value": value}).Error; err != nil {
		t.Fatalf("写入配置行 %s 失败: %v", key, err)
	}
}

// loadOptionValues 读回 options 表的全部行，按键索引。
func loadOptionValues(t *testing.T) map[string]string {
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

// assertRemovedOptionsCleaned 读回 options 表的全部行：废弃键一个不剩，小写旧键名的行也
// 不剩，在用键以规范键存着、取值原样保留。
func assertRemovedOptionsCleaned(t *testing.T) {
	t.Helper()

	got := loadOptionValues(t)
	for key := range removedOptionRows {
		if _, ok := got[key]; ok {
			t.Errorf("InitDB 之后废弃键 %s 仍在 options 表里", key)
		}
	}
	for _, lowercase := range legacyLowercaseRatioKeys {
		if _, ok := got[lowercase]; ok {
			t.Errorf("InitDB 之后小写旧键名的配置行 %s 仍在 options 表里", lowercase)
		}
	}
	for key, want := range keptOptionRows {
		if value, ok := got[key]; !ok || value != want {
			t.Errorf("InitDB 之后在用键 %s = %q（存在 %t）, want %q", key, value, ok, want)
		}
	}
}
