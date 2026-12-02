package dbcleanup

import (
	"encoding/json"
	"fmt"
	"github.com/NookMux/NookMux/internal/common"
	"github.com/NookMux/NookMux/internal/domain/shared"
	"github.com/NookMux/NookMux/internal/store/channel"
	"github.com/NookMux/NookMux/internal/store/db"
	"github.com/NookMux/NookMux/internal/store/option"
	"github.com/NookMux/NookMux/pkg/jsonx"
	"gorm.io/gorm"
	"strings"
	"time"
)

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

// CleanupRemovedMultimodalTextMode 删除已下线的第三方多模态转文本配置，并把渠道设置里
// 图片自动转地址的模式归一到仅剩的 MCP URL 模式。经一次性迁移标记只完整执行一次：标记
// 读取失败时不执行清理；标记落库失败与清理过程中的写入失败同样返回错误，由调用方终止
// 迁移。主库连接尚未建立时不执行清理，返回错误。
func CleanupRemovedMultimodalTextMode() error {
	if dbstore.DB == nil {
		return mainDatabaseNotConnected("multimodal text-mode cleanup")
	}

	done, err := optionstore.IsDataMigrationDone(markerRemovedMultimodalTextMode)
	if err != nil {
		return fmt.Errorf("multimodal text-mode cleanup: %w", err)
	}
	if done {
		return nil
	}

	start := time.Now()

	for _, key := range removedThirdPartyMultimodalOptionKeys {
		if err := removeOptionRow(key); err != nil {
			return err
		}
	}

	type channelSettingsRow struct {
		Id            int    `gorm:"column:id"`
		OtherSettings string `gorm:"column:settings"`
	}

	// Text-level pre-filter narrows the scan to rows that can possibly need
	// normalization: encoding/json serializes keys verbatim, so any row that truly
	// needs a change must contain one of these substrings. Rows that match the
	// filter but turn out not to need a change are skipped after precise Go-level
	// JSON parsing in normalizeRemovedMultimodalChannelOtherSettingsJSON.
	var scannedChannels int64
	var updatedCount int64
	var channels []channelSettingsRow
	result := dbstore.DB.Model(&channelstore.Channel{}).
		Select("id", "settings").
		// Single Where with explicit parentheses so the OR stays grouped regardless
		// of how GORM merges conditions, keeping precedence identical across
		// SQLite/MySQL/PostgreSQL.
		Where("(settings IS NOT NULL AND settings <> ?) AND (settings LIKE ? OR settings LIKE ?)",
			"", "%image_auto_convert_to_url%", "%image_auto_convert_to_url_mode%").
		FindInBatches(&channels, 200, func(tx *gorm.DB, _ int) error {
			for i := range channels {
				scannedChannels++
				ch := channels[i]
				normalized, changed, err := normalizeRemovedMultimodalChannelOtherSettingsJSON(ch.OtherSettings)
				if err != nil {
					return fmt.Errorf("normalize channel %d settings failed: %w", ch.Id, err)
				}
				if !changed {
					continue
				}
				if err := tx.Model(&channelstore.Channel{}).Where("id = ?", ch.Id).Update("settings", normalized).Error; err != nil {
					return fmt.Errorf("update channel %d settings failed: %w", ch.Id, err)
				}
				updatedCount++
			}
			return nil
		})
	if result.Error != nil {
		return fmt.Errorf("channel multimodal cleanup failed: %w", result.Error)
	}

	common.SysLog(fmt.Sprintf("multimodal text-mode cleanup: scanned %d channels, normalized %d channels to MCP URL mode in %s",
		scannedChannels, updatedCount, time.Since(start).Round(time.Millisecond)))

	if err := optionstore.MarkDataMigrationDone(markerRemovedMultimodalTextMode); err != nil {
		return fmt.Errorf("multimodal text-mode cleanup: %w", err)
	}
	return nil
}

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
