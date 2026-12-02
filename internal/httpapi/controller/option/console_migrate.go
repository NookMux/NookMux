// 用于迁移检测的旧键，该文件下个版本会删除

package optioncontroller

import (
	"fmt"
	"net/http"

	"github.com/NookMux/NookMux/internal/common"
	"github.com/NookMux/NookMux/internal/domain/audit"
	uptimekumacontroller "github.com/NookMux/NookMux/internal/httpapi/controller/uptime_kuma"

	"github.com/NookMux/NookMux/internal/i18n"
	"github.com/NookMux/NookMux/internal/store/audit"
	"github.com/NookMux/NookMux/internal/store/option"
	"github.com/NookMux/NookMux/pkg/jsonx"
	"github.com/gin-gonic/gin"
)

// consoleLegacyKeys 是迁移完成后从 options 表删除的旧键。
var consoleLegacyKeys = []string{"ApiInfo", "Announcements", "FAQ", "UptimeKumaUrl", "UptimeKumaSlug"}

// 迁移写入的配置项，都是已注册配置模块 console_setting 的字段：控制台内容设置页读写
// 的是同一组键，保存与读取都经由配置管理器。
const (
	consoleSettingAPIInfoKey          = "console_setting.api_info"
	consoleSettingAnnouncementsKey    = "console_setting.announcements"
	consoleSettingFAQKey              = "console_setting.faq"
	consoleSettingUptimeKumaGroupsKey = "console_setting.uptime_kuma_groups"
)

// consoleMaxMigratedEntries 是接口地址列表与常见问题各自最多保留的条数。
const consoleMaxMigratedEntries = 50

// MigrateConsoleSetting 迁移旧的控制台相关配置到 console_setting.*
func MigrateConsoleSetting(c *gin.Context) {
	// 读取全部 option
	opts, err := optionstore.AllOption()
	if err != nil {
		common.SysError("failed to get all options: " + err.Error())
		c.JSON(http.StatusInternalServerError, gin.H{"success": false, "message": i18n.T(c, i18n.MsgConfigFetchFailed)})
		return
	}
	// 建立 map
	valMap := map[string]string{}
	for _, o := range opts {
		valMap[o.Key] = o.Value
	}

	// 旧值先全部换算成要写入的新值，这一步不触库。任何一项换算失败都在写入任何配置
	// 之前中止：旧键的行保持原样，也没有任何 console_setting.* 被写入。
	legacy, err := parseLegacyConsoleOptions(valMap)
	if err != nil {
		common.SysError("failed to parse legacy console options: " + err.Error())
		c.JSON(http.StatusInternalServerError, gin.H{"success": false, "message": i18n.T(c, i18n.MsgUpdateFailed)})
		return
	}

	// written 是这次迁移写入的 console_setting.* 配置项及其取值。
	written := map[string]string{}
	// 迁移任一步写入失败即中止并返回 500，避免出现"部分迁移"的中间状态
	//（旧键已清、新键未写等）导致后续重试无法恢复。
	migrateOption := func(key, value string) bool {
		if err := optionstore.UpdateOption(key, value); err != nil {
			common.SysError("failed to update option " + key + " during console migration: " + err.Error())
			c.JSON(http.StatusInternalServerError, gin.H{"success": false, "message": i18n.T(c, i18n.MsgUpdateFailed)})
			return false
		}
		return true
	}

	// 处理 APIInfo
	if legacy.apiInfo != "" {
		if !migrateOption(consoleSettingAPIInfoKey, legacy.apiInfo) {
			return
		}
		written[consoleSettingAPIInfoKey] = legacy.apiInfo
		if !migrateOption("ApiInfo", "") {
			return
		}
	}
	// Announcements 直接搬
	if legacy.announcements != "" {
		if !migrateOption(consoleSettingAnnouncementsKey, legacy.announcements) {
			return
		}
		written[consoleSettingAnnouncementsKey] = legacy.announcements
		if !migrateOption("Announcements", "") {
			return
		}
	}
	if legacy.faq != "" {
		if !migrateOption(consoleSettingFAQKey, legacy.faq) {
			return
		}
		written[consoleSettingFAQKey] = legacy.faq
		if !migrateOption("FAQ", "") {
			return
		}
	}
	// Uptime Kuma 已迁到新的 groups 结构（console_setting.uptime_kuma_groups），旧键只清空。
	if legacy.uptimeKumaGroups != "" {
		if !migrateOption(consoleSettingUptimeKumaGroupsKey, legacy.uptimeKumaGroups) {
			return
		}
		written[consoleSettingUptimeKumaGroupsKey] = legacy.uptimeKumaGroups
	}
	// 清空旧键内容
	if legacy.uptimeKumaURL != "" {
		if !migrateOption("UptimeKumaUrl", "") {
			return
		}
	}
	if legacy.uptimeKumaSlug != "" {
		if !migrateOption("UptimeKumaSlug", "") {
			return
		}
	}

	// 删除旧键记录
	if _, err := optionstore.DeleteOptions(consoleLegacyKeys); err != nil {
		common.SysError("failed to delete legacy console options during console migration: " + err.Error())
		c.JSON(http.StatusInternalServerError, gin.H{"success": false, "message": i18n.T(c, i18n.MsgUpdateFailed)})
		return
	}

	// 重新加载 OptionMap
	if err := optionstore.InitOptionMap(); err != nil {
		common.SysError("failed to reload options after console migration: " + err.Error())
		c.JSON(http.StatusInternalServerError, gin.H{"success": false, "message": i18n.T(c, i18n.MsgUpdateFailed)})
		return
	}
	common.SysLog("console setting migrated")
	// 监控分组变更后立即失效运行状态快照，TTL 等待会延迟新配置生效。
	if _, ok := written[consoleSettingUptimeKumaGroupsKey]; ok {
		uptimekumacontroller.ClearUptimeKumaCache()
	}
	// 迁移前存在旧键才有配置被改动，留下审计记录：before 是迁移前的取值，after 是这次
	// 迁移写入的 console_setting.* 配置项。
	if before := consoleOptionsBeforeMigration(valMap, written); len(before) > 0 {
		audit.RecordAudit(c, auditstore.AuditModuleOption, auditstore.AuditActionUpdate, "迁移旧控制台配置", before, written)
	}
	c.JSON(http.StatusOK, gin.H{"success": true, "message": i18n.T(c, i18n.MsgMiscMigrated)})
}

// consoleOptionsBeforeMigration 给出审计用的迁移前取值：options 表里存在的旧键，以及这次
// 迁移写入的 console_setting.* 配置项在迁移前已有的取值。
func consoleOptionsBeforeMigration(valMap map[string]string, written map[string]string) map[string]string {
	before := make(map[string]string, len(consoleLegacyKeys)+len(written))
	for _, key := range consoleLegacyKeys {
		if value, ok := valMap[key]; ok {
			before[key] = value
		}
	}
	for key := range written {
		if value, ok := valMap[key]; ok {
			before[key] = value
		}
	}
	return before
}

// legacyConsoleOptions 是旧控制台配置换算后的迁移内容，每个字段对应要写入的一个
// 配置项。取值为空串表示旧键不存在或旧值为空，没有要迁移的内容。
type legacyConsoleOptions struct {
	// apiInfo 与 faq 是截断到 consoleMaxMigratedEntries 条之后序列化好的 JSON 文本。
	apiInfo string
	// announcements 是公告列表的 JSON 文本，原样搬到新键。
	announcements string
	faq           string
	// uptimeKumaGroups 由 UptimeKumaUrl 与 UptimeKumaSlug 生成，两者同时存在才有内容。
	uptimeKumaGroups string
	uptimeKumaURL    string
	uptimeKumaSlug   string
}

// parseLegacyConsoleOptions 把 valMap 里的旧控制台配置换算成迁移内容，不触库。
// 旧值不是要求的 JSON 形态、或换算结果无法序列化时返回错误，错误里带旧键名。
func parseLegacyConsoleOptions(valMap map[string]string) (legacyConsoleOptions, error) {
	var legacy legacyConsoleOptions

	// ApiInfo 是接口地址列表，超过上限的条目丢弃。
	if value := valMap["ApiInfo"]; value != "" {
		var entries []map[string]interface{}
		if err := jsonx.Unmarshal([]byte(value), &entries); err != nil {
			return legacyConsoleOptions{}, fmt.Errorf("旧配置 ApiInfo 不是接口地址列表: %w", err)
		}
		apiInfo, err := marshalConsoleLegacyValue("ApiInfo", truncateConsoleLegacyEntries(entries))
		if err != nil {
			return legacyConsoleOptions{}, err
		}
		legacy.apiInfo = apiInfo
	}

	// Announcements 是公告列表的 JSON 文本，格式与新键相同，原样搬到新键。
	if value := valMap["Announcements"]; value != "" {
		var entries []map[string]interface{}
		if err := jsonx.Unmarshal([]byte(value), &entries); err != nil {
			return legacyConsoleOptions{}, fmt.Errorf("旧配置 Announcements 不是公告列表: %w", err)
		}
		legacy.announcements = value
	}

	// FAQ 的条目统一成 question / answer：title / content 是旧字段名，问题或答案缺失的
	// 条目丢弃，超过上限的条目丢弃。
	if value := valMap["FAQ"]; value != "" {
		var entries []map[string]interface{}
		if err := jsonx.Unmarshal([]byte(value), &entries); err != nil {
			return legacyConsoleOptions{}, fmt.Errorf("旧配置 FAQ 不是常见问题列表: %w", err)
		}
		questions := make([]map[string]interface{}, 0, len(entries))
		for _, item := range entries {
			question, _ := item["question"].(string)
			if question == "" {
				question, _ = item["title"].(string)
			}
			answer, _ := item["answer"].(string)
			if answer == "" {
				answer, _ = item["content"].(string)
			}
			if question != "" && answer != "" {
				questions = append(questions, map[string]interface{}{"question": question, "answer": answer})
			}
		}
		faq, err := marshalConsoleLegacyValue("FAQ", truncateConsoleLegacyEntries(questions))
		if err != nil {
			return legacyConsoleOptions{}, err
		}
		legacy.faq = faq
	}

	// Uptime Kuma 迁到新的 groups 结构：URL 与 Slug 同时存在时生成一个监控分组。
	legacy.uptimeKumaURL, legacy.uptimeKumaSlug = valMap["UptimeKumaUrl"], valMap["UptimeKumaSlug"]
	if legacy.uptimeKumaURL != "" && legacy.uptimeKumaSlug != "" {
		groups := []map[string]interface{}{
			{
				"id":           1,
				"categoryName": "old",
				"url":          legacy.uptimeKumaURL,
				"slug":         legacy.uptimeKumaSlug,
				"description":  "",
			},
		}
		groupsJSON, err := marshalConsoleLegacyValue("UptimeKumaUrl", groups)
		if err != nil {
			return legacyConsoleOptions{}, err
		}
		legacy.uptimeKumaGroups = groupsJSON
	}
	return legacy, nil
}

// truncateConsoleLegacyEntries 把条目截到 consoleMaxMigratedEntries 条以内。
func truncateConsoleLegacyEntries(entries []map[string]interface{}) []map[string]interface{} {
	if len(entries) > consoleMaxMigratedEntries {
		return entries[:consoleMaxMigratedEntries]
	}
	return entries
}

// marshalConsoleLegacyValue 把换算结果序列化成要写入的 JSON 文本，失败时返回带旧键名的错误。
func marshalConsoleLegacyValue(key string, value any) (string, error) {
	encoded, err := jsonx.Marshal(value)
	if err != nil {
		return "", fmt.Errorf("旧配置 %s 的换算结果无法序列化: %w", key, err)
	}
	return string(encoded), nil
}
