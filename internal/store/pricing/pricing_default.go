package pricingstore

import (
	"fmt"
	"strings"

	"github.com/NookMux/NookMux/internal/store/channel"
	"github.com/NookMux/NookMux/internal/store/vendor_meta"
)

// 简化的供应商映射规则
var defaultVendorRules = map[string]string{
	"gpt":      "OpenAI",
	"dall-e":   "OpenAI",
	"whisper":  "OpenAI",
	"o1":       "OpenAI",
	"o3":       "OpenAI",
	"claude":   "Anthropic",
	"gemini":   "Google",
	"moonshot": "Moonshot",
	"kimi":     "Moonshot",
	"chatglm":  "智谱",
	"glm-":     "智谱",
	"deepseek": "DeepSeek",
	"abab":     "MiniMax",
	"ernie":    "百度",
	"360":      "360",
	"llama":    "Meta",
	"kling":    "快手",
	"jimeng":   "即梦",
	"vidu":     "Vidu",
}

// 供应商默认图标映射
var defaultVendorIcons = map[string]string{
	"OpenAI":    "OpenAI",
	"Anthropic": "Claude.Color",
	"Google":    "Gemini.Color",
	"Moonshot":  "Moonshot",
	"智谱":        "Zhipu.Color",
	"DeepSeek":  "DeepSeek.Color",
	"MiniMax":   "Minimax.Color",
	"百度":        "Wenxin.Color",
	"360":       "Ai360.Color",
	"Meta":      "Ollama",
	"快手":        "Kling.Color",
	"即梦":        "Jimeng.Color",
	"Vidu":      "Vidu",
	"微软":        "AzureAI",
	"Microsoft": "AzureAI",
	"Azure":     "AzureAI",
}

// initDefaultVendorMapping 给没有元数据的启用模型补一条元数据：按模型名匹配默认供应商，匹配不到
// 的模型不归属任何供应商。默认供应商在库里不存在时创建，创建失败时返回带着模型名与供应商名的
// 错误。
func initDefaultVendorMapping(metaMap map[string]*vendormetastore.Model, vendorMap map[int]*vendormetastore.Vendor, enableAbilities []channelstore.AbilityWithChannel) error {
	for _, ability := range enableAbilities {
		modelName := ability.Model
		if _, exists := metaMap[modelName]; exists {
			continue
		}

		// 匹配供应商
		vendorID := 0
		modelLower := strings.ToLower(modelName)
		for pattern, vendorName := range defaultVendorRules {
			if strings.Contains(modelLower, pattern) {
				id, err := getOrCreateVendor(vendorName, vendorMap)
				if err != nil {
					return fmt.Errorf("model %s: %w", modelName, err)
				}
				vendorID = id
				break
			}
		}

		// 创建模型元数据
		metaMap[modelName] = &vendormetastore.Model{
			ModelName: modelName,
			VendorID:  vendorID,
			Status:    1,
			NameRule:  vendormetastore.NameRuleExact,
		}
	}
	return nil
}

// getOrCreateVendor 按名称查找供应商；库里没有时创建一个带默认图标的供应商，并记入 vendorMap。
func getOrCreateVendor(vendorName string, vendorMap map[int]*vendormetastore.Vendor) (int, error) {
	// 查找现有供应商
	for id, vendor := range vendorMap {
		if vendor.Name == vendorName {
			return id, nil
		}
	}

	// 创建新供应商
	newVendor := &vendormetastore.Vendor{
		Name:   vendorName,
		Status: 1,
		Icon:   getDefaultVendorIcon(vendorName),
	}

	if err := newVendor.Insert(); err != nil {
		return 0, fmt.Errorf("failed to create default vendor %s: %w", vendorName, err)
	}

	vendorMap[newVendor.Id] = newVendor
	return newVendor.Id, nil
}

// 获取供应商默认图标
func getDefaultVendorIcon(vendorName string) string {
	if icon, exists := defaultVendorIcons[vendorName]; exists {
		return icon
	}
	return ""
}
