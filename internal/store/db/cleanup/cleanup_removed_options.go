package dbcleanup

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/NookMux/NookMux/internal/common"
	"github.com/NookMux/NookMux/internal/store/db"
	"github.com/NookMux/NookMux/internal/store/option"
)

// removedOptionKeys 是已下线功能的配置键，按键精确匹配。读写这些键的代码随功能一起
// 删除后，用户库里的行留了下来；其中 WeChatServerToken、OIDCClientSecret、CreemApiKey、
// CreemWebhookSecret、Telegram 登录的 TelegramBotToken、Discord OAuth 的 discord.client_secret 以及
// oidc. 前缀下的 oidc.client_secret 存的是管理员当年写入的明文密钥。一组对应一个功能，组前注释写明读写
// 代码的删除提交。
//
// 在用键 ModelPrice、ModelRatio 的小写旧写法 modelPrice、modelRatio 不是废弃键：它们是
// 2024-03-23（379dbc5da）之前建库的实例上在用倍率与价格配置的那一行，由
// NormalizeLegacyOptionKeys 在本清理之前归到规范键。
var removedOptionKeys = []string{
	// 微信登录（321ebb38d）
	"WeChatAuthEnabled", "WeChatServerAddress", "WeChatServerToken", "WeChatAccountQRCodeImageURL",

	// Telegram 登录、Discord OAuth 与自定义 OAuth 提供商（540d24d5c）
	"TelegramOAuthEnabled", "TelegramBotToken", "TelegramBotName",
	"discord.enabled", "discord.client_id", "discord.client_secret",

	// OIDC 登录第一代的键：4b0f19069 把配置键改为 oidc.* 之后不再有读写
	"OIDCEnabled", "OIDCClientId", "OIDCClientSecret", "OIDCWellKnown",
	"OIDCAuthorizationEndpoint", "OIDCTokenEndpoint", "OIDCUserInfoEndpoint",

	// Creem 支付（0dce90324）
	"CreemApiKey", "CreemProducts", "CreemTestMode", "CreemWebhookSecret",

	// 上游倍率同步（5969ccffe）与图片输入倍率（c68e05c54）
	"ExposeRatioEnabled", "ImageRatio",

	// MiniMax 音色白名单与重定向，数据迁入 voices 表（289ed5637）
	"minimax.voice_whitelist", "minimax.voice_redirect",

	// 绘图代理与绘图、任务日志（2dd401066）
	"Midjourney", "DrawingEnabled", "TaskEnabled",
	"MjNotifyEnabled", "MjForwardUrlEnabled", "MjModeClearEnabled",
	"MjAccountFilterEnabled", "MjActionCheckSuccessEnabled",

	// 自用模式与演示站点模式（da0ba9635）
	"SelfUseModeEnabled", "DemoSiteEnabled",

	// 近似 token 估算（b1d827754）
	"ApproximateTokenEnabled",

	// 补全内容的敏感词检查与 Gemini 设置的 PascalCase 旧键（bbab98052）
	"CheckSensitiveOnCompletionEnabled", "GeminiSafetySettings", "GeminiVersionSettings",

	// 按模型写死的倍率（e5e2ebd1f）
	"RatioGPT3dot5", "RatioGPT4", "RatioGPT4_32k",

	// 阶梯价格（b1640d9b9）与按字节折算额度（3ca1fc957）
	"BasePrice", "NormalPrice", "StablePrice", "BytesNumber2Quota",

	// 货币显示与汇率、额度的展示形式与自定义货币（7c5049dcc）
	"DisplayInCurrencyEnabled", "USDExchangeRate",
	"general_setting.quota_display_type", "general_setting.custom_currency_exchange_rate",
	"general_setting.custom_currency_symbol",

	// 令牌额度展示开关（c24234e44）
	"DisplayTokenStatEnabled",

	// 预扣额度的旧键名（892e18528 更正为 PreConsumedQuota）
	"ShouldPreConsumedQuota",

	// 抓取设置的域名与 IP 名单（50fd0f85e 更名为 domain_list、ip_list）
	"fetch_setting.whitelist_domains", "fetch_setting.whitelist_ips",

	// 全局请求透传（68bbd86f7）、按模型后缀识别思考模式（8a98280c3）、
	// ChatCompletions→Responses 兼容（f67366f06）
	"global.pass_through_request_enabled", "global.thinking_model_blacklist",
	"global.chat_completions_to_responses_policy",

	// 思考适配器（835ed7870、8a98280c3）
	"claude.thinking_adapter_enabled", "claude.thinking_adapter_budget_tokens_percentage",
	"claude.thinking_adapter_max_tokens",
	"gemini.thinking_adapter_enabled", "gemini.thinking_adapter_budget_tokens_percentage",

	// claude.headers_settings 更名为 model_headers_settings 之前的键（992113e65）
	"claude.headers_settings",

	// Gemini 的两个无消费者开关（29282e817）
	"gemini.function_call_thought_signature_enabled", "gemini.remove_function_response_id_enabled",

	// 监控面板的服务地址与页面路径（c4ac55a67 起改用 uptime_kuma_groups）
	"console_setting.uptime_kuma_url", "console_setting.uptime_kuma_slug",
}

// removedOptionPrefixes 是整体下线的配置模块前缀，前缀下的全部键随模块一起失去读写。
var removedOptionPrefixes = []string{
	"oidc.",                 // OIDC 登录（321ebb38d）
	"qwen.",                 // Qwen 模型配置（fa6fae610）
	"subscription_setting.", // 订阅计费（d60bf9267）
	"theme.",                // 主题切换（99919ef76）
}

// CleanupRemovedOptions 删除已下线功能遗留在 options 表里的配置行，并记下删除的行。
// 由主节点在每次启动的处理里调用，每次启动都执行：只读一遍键名、至多执行一次删除，廉价且
// 幂等，升级之后重新导入的旧配置行同样会在下一次启动时清掉，不设一次性迁移标记。
//
// 哪些行该删在 Go 侧按键比对，不交给 SQL 的等值或 LIKE：MySQL 的默认排序规则与达梦
// （CASE_SENSITIVE=N）比较字符串不区分大小写，SQLite、MySQL 与达梦的 LIKE 也不区分
// 大小写，交给 SQL 会连带选中只差大小写的键。
//
// 主库连接尚未建立时不执行清理，返回错误。
func CleanupRemovedOptions() error {
	if dbstore.DB == nil {
		return mainDatabaseNotConnected("obsolete options cleanup")
	}

	start := time.Now()

	// 只取键不取值，避免把模型倍率这类大 JSON 配置整表读进内存。
	var storedKeys []string
	if err := dbstore.DB.Model(&optionstore.Option{}).Pluck("key", &storedKeys).Error; err != nil {
		return fmt.Errorf("list option keys failed: %w", err)
	}

	var removedKeys []string
	for _, key := range storedKeys {
		if isRemovedOptionKey(key) {
			removedKeys = append(removedKeys, key)
		}
	}
	if len(removedKeys) == 0 {
		return nil
	}
	slices.Sort(removedKeys)

	// 删除语句按 key 等值匹配。在不区分大小写的库上它至多命中上面选出的那一行：
	// 这样的库里两个键本来就是同一个主键值。
	removed, err := optionstore.DeleteOptions(removedKeys)
	if err != nil {
		return fmt.Errorf("remove obsolete options failed: %w", err)
	}
	for _, key := range removedKeys {
		common.SysLog("removed obsolete option: " + key)
	}
	common.SysLog(fmt.Sprintf("obsolete options cleanup: removed %d rows in %s", removed, time.Since(start).Round(time.Millisecond)))
	return nil
}

// isRemovedOptionKey 报告 key 是否属于已下线功能的配置键。
func isRemovedOptionKey(key string) bool {
	if slices.Contains(removedOptionKeys, key) {
		return true
	}
	for _, prefix := range removedOptionPrefixes {
		if strings.HasPrefix(key, prefix) {
			return true
		}
	}
	return false
}

// removeOptionRow 按键删除一个配置行：包里按键删除配置行的位置统一走 optionstore.DeleteOptions。
// 键已经不在时什么都不做；删除了才记日志。
func removeOptionRow(key string) error {
	removed, err := optionstore.DeleteOptions([]string{key})
	if err != nil {
		return fmt.Errorf("remove obsolete option %s failed: %w", key, err)
	}
	if removed > 0 {
		common.SysLog("removed obsolete option: " + key)
	}
	return nil
}
