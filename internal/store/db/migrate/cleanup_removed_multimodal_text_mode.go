package dbmigrate

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/NookMux/NookMux/internal/common"
	"github.com/NookMux/NookMux/internal/domain/shared"
	"github.com/NookMux/NookMux/internal/store/channel"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	dbschema "github.com/NookMux/NookMux/internal/store/db/schema"
	"github.com/NookMux/NookMux/pkg/jsonx"
)

// removedThirdPartyMultimodalOptionKeys 是第三方多模态转文本留在 options 表里的配置键。
var removedThirdPartyMultimodalOptionKeys = []string{
	"global.third_party_multimodal_model_id",
	"global.third_party_multimodal_call_api_type",
	"global.third_party_multimodal_system_prompt",
	"global.third_party_multimodal_first_user_prompt",
	"global.third_party_multimodal_user_agent",
	"global.third_party_multimodal_x_title",
	"global.third_party_multimodal_http_referer",
}

// markerRemovedMultimodalTextMode is the one-shot migration marker recorded in
// the options table once this cleanup has fully completed. Subsequent startups
// skip the otherwise-every-start scan over the channels table. Delete the row to
// force a re-run (e.g. after importing legacy data).
const markerRemovedMultimodalTextMode = "data_migration.removed_multimodal_text_mode.v1.done"

// CleanupRemovedMultimodalTextMode 是启动路径上按一次性迁移标记调用第三方多模态转文本清理：主库连接尚未建立时
// 返回错误；标记已经在主库 options 表里时不执行；标记读取失败时不执行；清理过程中的写入失败不写标记并返回
// 错误；清理完成之后写标记，写入失败同样返回错误。
func CleanupRemovedMultimodalTextMode() error {
	if dbstore.DB == nil {
		return mainDatabaseNotConnected("multimodal text-mode cleanup")
	}
	return runMarkedMigration(markerRemovedMultimodalTextMode, "multimodal text-mode cleanup", mainHandleContext(), removeMultimodalTextMode)
}

// channelSettingsRow 是回填渠道设置时从 channels 表读出的两列：主键与 settings。
type channelSettingsRow struct {
	Id            int    `gorm:"column:id"`
	OtherSettings string `gorm:"column:settings"`
}

// removeMultimodalTextMode 是数据版本 remove_multimodal_text_mode 的函数：删除已下线的第三方多模态转文本留在
// options 表里的七个配置行，并把渠道设置里图片自动转地址的模式归一到仅剩的 MCP URL 模式。每个配置行的删除各经
// 一个 Batch 提交，出错即停。渠道按主键区间遍历，每个区间里按主键分批读出 settings 里带有图片自动转地址的
// 开关或模式的行，在 Go 里解析 settings：归一后有变化的行逐行更新，一批的更新经 Batch 提交；settings 解析
// 失败或取值的类型不对时按错误返回。幂等：归一后的 settings 仍带着模式键，但不再有变化，不产生写入。
func removeMultimodalTextMode(ctx dbschema.Context) error {
	start := time.Now()

	for _, key := range removedThirdPartyMultimodalOptionKeys {
		if err := ctx.Batch(func(c dbschema.Context) error {
			return removeOptionRow(c.DB(), key)
		}); err != nil {
			return err
		}
	}

	var scannedChannels, updatedCount int64
	err := forEachIDRange(ctx, &channelstore.Channel{}, func(low, high int) error {
		lastID := low
		for {
			var channels []channelSettingsRow
			// Single Where with explicit parentheses so the OR stays grouped regardless
			// of how GORM merges conditions, keeping precedence identical across
			// SQLite/MySQL/PostgreSQL.
			if err := ctx.DB().Model(&channelstore.Channel{}).
				Select("id", "settings").
				Where("(id > ? AND id <= ?) AND (settings IS NOT NULL AND settings <> ?) AND (settings LIKE ? OR settings LIKE ?)",
					lastID, high, "", "%image_auto_convert_to_url%", "%image_auto_convert_to_url_mode%").
				Order("id").
				Limit(rowCleanupBatchSize).
				Find(&channels).Error; err != nil {
				return err
			}
			if len(channels) == 0 {
				return nil
			}

			var changed []channelSettingsRow
			for i := range channels {
				scannedChannels++
				normalized, normalize, err := normalizeRemovedMultimodalChannelOtherSettingsJSON(channels[i].OtherSettings)
				if err != nil {
					return fmt.Errorf("normalize channel %d settings failed: %w", channels[i].Id, err)
				}
				if !normalize {
					continue
				}
				channels[i].OtherSettings = normalized
				changed = append(changed, channels[i])
			}
			if len(changed) > 0 {
				if err := ctx.Batch(func(c dbschema.Context) error {
					for _, ch := range changed {
						if err := c.DB().Model(&channelstore.Channel{}).Where("id = ?", ch.Id).Update("settings", ch.OtherSettings).Error; err != nil {
							return fmt.Errorf("update channel %d settings failed: %w", ch.Id, err)
						}
					}
					return nil
				}); err != nil {
					return err
				}
				updatedCount += int64(len(changed))
			}

			lastID = channels[len(channels)-1].Id
			if len(channels) < rowCleanupBatchSize {
				return nil
			}
		}
	})
	if err != nil {
		return fmt.Errorf("channel multimodal cleanup failed: %w", err)
	}

	common.SysLog(fmt.Sprintf("multimodal text-mode cleanup: scanned %d channels, normalized %d channels to MCP URL mode in %s",
		scannedChannels, updatedCount, time.Since(start).Round(time.Millisecond)))
	return nil
}

// normalizeRemovedMultimodalChannelOtherSettingsJSON 把渠道 settings JSON 里图片自动转地址的模式归一到 off 与 MCP
// 两种取值，删掉旧开关 image_auto_convert_to_url，返回归一后的 JSON 与是否有变化。
func normalizeRemovedMultimodalChannelOtherSettingsJSON(raw string) (normalized string, changed bool, err error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return raw, false, nil
	}

	settings := make(map[string]interface{})
	if err := jsonx.UnmarshalJsonStr(trimmed, &settings); err != nil {
		return "", false, err
	}

	modeRaw, hasMode := settings["image_auto_convert_to_url_mode"]
	mode := ""
	if hasMode {
		modeValue, ok := modeRaw.(string)
		if !ok {
			return "", false, fmt.Errorf("image_auto_convert_to_url_mode must be a string, got %T", modeRaw)
		}
		mode = strings.TrimSpace(strings.ToLower(modeValue))
		switch mode {
		case "", string(shared.ImageAutoConvertToURLModeOff):
			if modeValue != string(shared.ImageAutoConvertToURLModeOff) {
				settings["image_auto_convert_to_url_mode"] = string(shared.ImageAutoConvertToURLModeOff)
				changed = true
			}
		case string(shared.ImageAutoConvertToURLModeMCP):
			if modeValue != string(shared.ImageAutoConvertToURLModeMCP) {
				settings["image_auto_convert_to_url_mode"] = string(shared.ImageAutoConvertToURLModeMCP)
				changed = true
			}
		case "third_party_model":
			settings["image_auto_convert_to_url_mode"] = string(shared.ImageAutoConvertToURLModeMCP)
			mode = string(shared.ImageAutoConvertToURLModeMCP)
			changed = true
		default:
			return "", false, fmt.Errorf("unsupported image_auto_convert_to_url_mode: %q", modeValue)
		}
	}

	if legacyRaw, ok := settings["image_auto_convert_to_url"]; ok {
		legacyEnabled, ok := legacyRaw.(bool)
		if !ok {
			return "", false, fmt.Errorf("image_auto_convert_to_url must be a bool, got %T", legacyRaw)
		}
		if legacyEnabled && mode == "" {
			settings["image_auto_convert_to_url_mode"] = string(shared.ImageAutoConvertToURLModeMCP)
		}
		delete(settings, "image_auto_convert_to_url")
		changed = true
	}

	if !changed {
		return raw, false, nil
	}

	settingBytes, err := jsonx.Marshal(settings)
	if err != nil {
		return "", false, err
	}

	var normalizedMap map[string]json.RawMessage
	if err := jsonx.Unmarshal(settingBytes, &normalizedMap); err != nil {
		return "", false, err
	}
	if len(normalizedMap) == 0 {
		return "{}", true, nil
	}

	return string(settingBytes), true, nil
}
