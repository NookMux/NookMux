package pricingstore

import (
	"fmt"
	"github.com/NookMux/NookMux/internal/common"
	"github.com/NookMux/NookMux/internal/config/ratio"
	"github.com/NookMux/NookMux/internal/domain/billing/contract"
	"github.com/NookMux/NookMux/internal/domain/channel/constant"
	"github.com/NookMux/NookMux/internal/domain/shared"
	"github.com/NookMux/NookMux/internal/store/channel"
	"github.com/NookMux/NookMux/internal/store/db"
	"github.com/NookMux/NookMux/internal/store/vendor_meta"
	"github.com/NookMux/NookMux/pkg/jsonx"
	"strings"
	"sync"
	"time"
)

type Pricing struct {
	ModelName            string                         `json:"model_name"`
	Description          string                         `json:"description,omitempty" gorm:"type:text"`
	Icon                 string                         `json:"icon,omitempty"`
	Tags                 string                         `json:"tags,omitempty"`
	VendorID             int                            `json:"vendor_id,omitempty"`
	ContextLength        int                            `json:"context_length,omitempty"`
	MaxOutputTokens      int                            `json:"max_output_tokens,omitempty"`
	InputModalities      []string                       `json:"input_modalities,omitempty"`
	OutputModalities     []string                       `json:"output_modalities,omitempty"`
	Capabilities         []string                       `json:"capabilities,omitempty"`
	KnowledgeCutoff      string                         `json:"knowledge_cutoff,omitempty"`
	ReleaseDate          string                         `json:"release_date,omitempty"`
	ParameterCount       string                         `json:"parameter_count,omitempty"`
	QuotaType            int                            `json:"quota_type"`
	Available            bool                           `json:"available"`
	ModelRatio           float64                        `json:"model_ratio"`
	ModelPrice           float64                        `json:"model_price"`
	OwnerBy              string                         `json:"owner_by"`
	CompletionRatio      float64                        `json:"completion_ratio"`
	CacheRatio           *float64                       `json:"cache_ratio,omitempty"`
	CreateCacheRatio     *float64                       `json:"create_cache_ratio,omitempty"`
	AudioRatio           *float64                       `json:"audio_ratio,omitempty"`
	AudioCompletionRatio *float64                       `json:"audio_completion_ratio,omitempty"`
	ContextPricing       *contract.ContextPricingConfig `json:"context_pricing,omitempty"`
	// omitempty：匿名 pricing 响应置 nil 时整个字段不出现在 JSON 中，
	// 避免输出 "enable_groups": null。
	EnableGroup            []string                `json:"enable_groups,omitempty"`
	SupportedEndpointTypes []constant.EndpointType `json:"supported_endpoint_types"`
}

type PricingVendor struct {
	ID                int    `json:"id"`
	Name              string `json:"name"`
	Description       string `json:"description,omitempty" gorm:"type:text"`
	Icon              string `json:"icon,omitempty"`
	DataRetentionDays *int   `json:"data_retention_days,omitempty"`
	TrainingOptOut    *bool  `json:"training_opt_out,omitempty"`
}

var (
	// pricingCacheLock 保护下面几项定价缓存。重新加载在锁外按数据库算好全部结果，持写锁期间
	// 只做整体替换；读取方持读锁取走切片或映射，随后在锁外使用，不被重新加载拖住。取走的切片
	// 与映射归缓存所有，重新加载只会整体换成新的，读取方不得改写。
	pricingCacheLock          sync.RWMutex
	pricingMap                []Pricing
	vendorsList               []PricingVendor
	supportedEndpointMap      map[string]common.EndpointInfo
	modelSupportEndpointTypes map[string][]constant.EndpointType
	// 缓存映射：模型名 -> 启用分组 / 计费类型
	modelEnableGroups  map[string][]string
	modelQuotaTypeMap  map[string]int
	lastGetPricingTime time.Time
	// lastPricingReloadFailureTime 是最近一次重新加载失败的时刻，重新加载的重试间隔按它计算。
	lastPricingReloadFailureTime time.Time

	// updatePricingLock 串行化重新加载：同一时刻只有一次重新加载在读库。
	updatePricingLock sync.Mutex
)

// pricingCacheTTL 是定价缓存不为空时，距上次成功加载之后再次按数据库重新加载的间隔。缓存为空时不看
// 这个间隔，见 pricingNeedsReload。
const pricingCacheTTL = time.Minute

// pricingReloadRetryInterval 是一次重新加载失败之后，再次按数据库重新加载至少要间隔的时间。
const pricingReloadRetryInterval = 5 * time.Second

// GetPricing 返回当前的定价缓存。缓存需要重新加载时（见 pricingNeedsReload），先按数据库重新加载：
// 加载失败时保留现有缓存，错误记入系统日志，此后 pricingReloadRetryInterval 之内的请求不再重新加载。
// 返回的切片归缓存所有，调用方只读、不得改写。
func GetPricing() []Pricing {
	if pricingNeedsReload() {
		updatePricingLock.Lock()
		// 拿到锁之后再判断一次：等锁期间缓存可能已经被别的请求重新加载过。
		if pricingNeedsReload() {
			if err := updatePricing(); err != nil {
				common.SysError("failed to reload pricing cache: " + err.Error())
			}
		}
		updatePricingLock.Unlock()
	}
	pricingCacheLock.RLock()
	defer pricingCacheLock.RUnlock()
	return pricingMap
}

// pricingNeedsReload 报告定价缓存是否需要按数据库重新加载：缓存为空，或者距上次成功加载已超过
// pricingCacheTTL；并且距最近一次重新加载失败已超过 pricingReloadRetryInterval。
//
// 缓存为空时每次调用都重新加载：实例上还没有启用的渠道能力时缓存记为空，之后启用的第一条渠道能力
// 在下一次请求时就读进缓存，不必等到期。缓存不为空时沿用到期判定。
//
// 重新加载失败后的重试间隔之内，读到缓存（为空的或过期的）的请求沿用保留的缓存，不读库、不记日志，
// 数据库故障期间不会每个请求都重试一次；间隔过后恢复重试。
func pricingNeedsReload() bool {
	pricingCacheLock.RLock()
	defer pricingCacheLock.RUnlock()
	if len(pricingMap) == 0 || time.Since(lastGetPricingTime) > pricingCacheTTL {
		return time.Since(lastPricingReloadFailureTime) > pricingReloadRetryInterval
	}
	return false
}

// GetVendors 返回当前定价接口使用到的供应商信息。定价缓存需要重新加载时先按 GetPricing 的
// 方式重新加载，加载失败时保留现有的供应商列表。返回的切片归缓存所有，调用方只读、不得改写。
func GetVendors() []PricingVendor {
	if pricingNeedsReload() {
		// 保证先刷新一次
		GetPricing()
	}
	pricingCacheLock.RLock()
	defer pricingCacheLock.RUnlock()
	return vendorsList
}

// GetModelSupportEndpointTypes 返回模型支持的端点类型，第一个端点是优先使用的端点；缓存里
// 没有这个模型时返回空切片。返回的切片归缓存所有，调用方只读、不得改写。
func GetModelSupportEndpointTypes(model string) []constant.EndpointType {
	if model == "" {
		return make([]constant.EndpointType, 0)
	}
	pricingCacheLock.RLock()
	defer pricingCacheLock.RUnlock()
	if endpoints, ok := modelSupportEndpointTypes[model]; ok {
		return endpoints
	}
	return make([]constant.EndpointType, 0)
}

// updatePricing 按数据库重新计算定价相关的全部缓存：渠道能力、模型元数据、供应商三项读取都
// 成功、默认供应商也都建立之后，才把各项缓存整体换成这一次的结果。任何一步出错都返回带着
// 上下文的错误，现有缓存保持不变，并把出错的时刻记为最近一次重新加载失败的时刻。
func updatePricing() (err error) {
	defer func() {
		if err != nil {
			pricingCacheLock.Lock()
			lastPricingReloadFailureTime = time.Now()
			pricingCacheLock.Unlock()
		}
	}()

	enableAbilities, err := channelstore.GetAllEnableAbilityWithChannels()
	if err != nil {
		return fmt.Errorf("failed to query enabled abilities with channels: %w", err)
	}
	// 预加载模型元数据与供应商一次，避免循环查询
	var allMeta []vendormetastore.Model
	if err := dbstore.DB.Find(&allMeta).Error; err != nil {
		return fmt.Errorf("failed to query model metadata: %w", err)
	}
	metaMap := make(map[string]*vendormetastore.Model)
	prefixList := make([]*vendormetastore.Model, 0)
	suffixList := make([]*vendormetastore.Model, 0)
	containsList := make([]*vendormetastore.Model, 0)
	for i := range allMeta {
		m := &allMeta[i]
		if m.NameRule == vendormetastore.NameRuleExact {
			metaMap[m.ModelName] = m
		} else {
			switch m.NameRule {
			case vendormetastore.NameRulePrefix:
				prefixList = append(prefixList, m)
			case vendormetastore.NameRuleSuffix:
				suffixList = append(suffixList, m)
			case vendormetastore.NameRuleContains:
				containsList = append(containsList, m)
			}
		}
	}

	// 将非精确规则模型匹配到 metaMap
	for _, m := range prefixList {
		for _, pricingModel := range enableAbilities {
			if strings.HasPrefix(pricingModel.Model, m.ModelName) {
				if _, exists := metaMap[pricingModel.Model]; !exists {
					metaMap[pricingModel.Model] = m
				}
			}
		}
	}
	for _, m := range suffixList {
		for _, pricingModel := range enableAbilities {
			if strings.HasSuffix(pricingModel.Model, m.ModelName) {
				if _, exists := metaMap[pricingModel.Model]; !exists {
					metaMap[pricingModel.Model] = m
				}
			}
		}
	}
	for _, m := range containsList {
		for _, pricingModel := range enableAbilities {
			if strings.Contains(pricingModel.Model, m.ModelName) {
				if _, exists := metaMap[pricingModel.Model]; !exists {
					metaMap[pricingModel.Model] = m
				}
			}
		}
	}

	// 预加载供应商
	var vendors []vendormetastore.Vendor
	if err := dbstore.DB.Find(&vendors).Error; err != nil {
		return fmt.Errorf("failed to query vendors: %w", err)
	}
	vendorMap := make(map[int]*vendormetastore.Vendor)
	for i := range vendors {
		vendorMap[vendors[i].Id] = &vendors[i]
	}

	// 初始化默认供应商映射
	if err := initDefaultVendorMapping(metaMap, vendorMap, enableAbilities); err != nil {
		return err
	}

	// 构建对前端友好的供应商列表
	newVendors := make([]PricingVendor, 0, len(vendorMap))
	for _, v := range vendorMap {
		newVendors = append(newVendors, PricingVendor{
			ID:                v.Id,
			Name:              v.Name,
			Description:       v.Description,
			Icon:              v.Icon,
			DataRetentionDays: v.DataRetentionDays,
			TrainingOptOut:    v.TrainingOptOut,
		})
	}

	modelGroupsMap := make(map[string]*shared.Set[string])

	for _, ability := range enableAbilities {
		groups, ok := modelGroupsMap[ability.Model]
		if !ok {
			groups = shared.NewSet[string]()
			modelGroupsMap[ability.Model] = groups
		}
		groups.Add(ability.Group)
	}

	//这里使用切片而不是Set，因为一个模型可能支持多个端点类型，并且第一个端点是优先使用端点
	modelSupportEndpointsStr := make(map[string][]string)

	// 先根据已有能力填充原生端点
	for _, ability := range enableAbilities {
		endpoints := modelSupportEndpointsStr[ability.Model]
		channelTypes := common.GetEndpointTypesByChannelType(ability.ChannelType, ability.Model)
		for _, channelType := range channelTypes {
			if !common.StringsContains(endpoints, string(channelType)) {
				endpoints = append(endpoints, string(channelType))
			}
		}
		modelSupportEndpointsStr[ability.Model] = endpoints
	}

	// 再补充模型自定义端点：若配置有效则替换默认端点，不做合并
	for modelName, meta := range metaMap {
		if strings.TrimSpace(meta.Endpoints) == "" {
			continue
		}
		var raw map[string]interface{}
		if err := jsonx.Unmarshal([]byte(meta.Endpoints), &raw); err == nil {
			endpoints := make([]string, 0, len(raw))
			for k, v := range raw {
				switch v.(type) {
				case string, map[string]interface{}:
					if !common.StringsContains(endpoints, k) {
						endpoints = append(endpoints, k)
					}
				}
			}
			if len(endpoints) > 0 {
				modelSupportEndpointsStr[modelName] = endpoints
			}
		}
	}

	newModelSupportEndpointTypes := make(map[string][]constant.EndpointType)
	for model, endpoints := range modelSupportEndpointsStr {
		supportedEndpoints := make([]constant.EndpointType, 0)
		for _, endpointStr := range endpoints {
			endpointType := constant.EndpointType(endpointStr)
			supportedEndpoints = append(supportedEndpoints, endpointType)
		}
		newModelSupportEndpointTypes[model] = supportedEndpoints
	}

	// 构建 supportedEndpointMap（默认 + 自定义覆盖）
	newSupportedEndpointMap := make(map[string]common.EndpointInfo)
	// 1. 默认端点
	for _, endpoints := range newModelSupportEndpointTypes {
		for _, et := range endpoints {
			if info, ok := common.GetDefaultEndpointInfo(et); ok {
				if _, exists := newSupportedEndpointMap[string(et)]; !exists {
					newSupportedEndpointMap[string(et)] = info
				}
			}
		}
	}
	// 2. 自定义端点（models 表）覆盖默认
	for _, meta := range metaMap {
		if strings.TrimSpace(meta.Endpoints) == "" {
			continue
		}
		var raw map[string]interface{}
		if err := jsonx.Unmarshal([]byte(meta.Endpoints), &raw); err == nil {
			for k, v := range raw {
				switch val := v.(type) {
				case string:
					newSupportedEndpointMap[k] = common.EndpointInfo{Path: val, Method: "POST"}
				case map[string]interface{}:
					ep := common.EndpointInfo{Method: "POST"}
					if p, ok := val["path"].(string); ok {
						ep.Path = p
					}
					if m, ok := val["method"].(string); ok {
						ep.Method = strings.ToUpper(m)
					}
					newSupportedEndpointMap[k] = ep
				default:
					// ignore unsupported types
				}
			}
		}
	}

	newPricing := make([]Pricing, 0, len(modelGroupsMap))
	for model, groups := range modelGroupsMap {
		pricing := Pricing{
			ModelName:              model,
			EnableGroup:            groups.Items(),
			SupportedEndpointTypes: newModelSupportEndpointTypes[model],
		}

		// 补充模型元数据（描述、标签、供应商、状态）
		if meta, ok := metaMap[model]; ok {
			// 若模型被禁用(status!=1)，则直接跳过，不返回给前端
			if meta.Status != 1 {
				continue
			}
			pricing.Description = meta.Description
			pricing.Icon = meta.Icon
			pricing.Tags = meta.Tags
			pricing.VendorID = meta.VendorID
			pricing.ContextLength = meta.ContextLength
			pricing.MaxOutputTokens = meta.MaxOutputTokens
			pricing.InputModalities = meta.InputModalities
			pricing.OutputModalities = meta.OutputModalities
			pricing.Capabilities = meta.Capabilities
			pricing.KnowledgeCutoff = meta.KnowledgeCutoff
			pricing.ReleaseDate = meta.ReleaseDate
			pricing.ParameterCount = meta.ParameterCount
		}
		modelPrice, findPrice := ratio.GetModelPrice(model, false)
		if findPrice {
			pricing.ModelPrice = modelPrice
			pricing.QuotaType = 1
			pricing.Available = true
		} else {
			modelRatio, success, _ := ratio.GetModelRatio(model)
			pricing.ModelRatio = modelRatio
			pricing.CompletionRatio = ratio.GetCompletionRatio(model)
			pricing.QuotaType = 0
			pricing.Available = success
		}
		// 额外倍率：仅在显式配置（含内置默认映射）时写入；避免把兜底默认值(如 1/1.25)暴露给前端
		if v, ok := ratio.GetCacheRatio(model); ok {
			pricing.CacheRatio = &v
		}
		if v, ok := ratio.GetCreateCacheRatio(model); ok {
			pricing.CreateCacheRatio = &v
		}
		if ratio.ContainsAudioRatio(model) {
			v := ratio.GetAudioRatio(model)
			pricing.AudioRatio = &v
		}
		if ratio.ContainsAudioCompletionRatio(model) {
			v := ratio.GetAudioCompletionRatio(model)
			pricing.AudioCompletionRatio = &v
		}
		if cfg, ok := ratio.GetContextPricingConfig(model); ok && cfg.Enabled && len(cfg.Tiers) > 0 {
			pricing.ContextPricing = &cfg
			pricing.QuotaType = 0
			pricing.Available = true
			if result, _, err := ratio.MatchContextPricingTier(model, cfg.Tiers[0].MinTokens); err == nil && result != nil {
				pricing.ModelPrice = 0
				pricing.ModelRatio = result.Prices.ModelRatio
				pricing.CompletionRatio = result.Prices.CompletionRatio
				cacheRatio := result.Prices.CacheRatio
				createCacheRatio := result.Prices.CacheCreationRatio
				audioRatio := result.Prices.AudioRatio
				audioCompletionRatio := result.Prices.AudioCompletionRatio
				pricing.CacheRatio = &cacheRatio
				pricing.CreateCacheRatio = &createCacheRatio
				pricing.AudioRatio = &audioRatio
				pricing.AudioCompletionRatio = &audioCompletionRatio
			}
		}
		newPricing = append(newPricing, pricing)
	}

	// 供快速查询的缓存映射：模型名 -> 启用分组 / 计费类型。
	newModelEnableGroups := make(map[string][]string, len(newPricing))
	newModelQuotaTypeMap := make(map[string]int, len(newPricing))
	for _, p := range newPricing {
		newModelEnableGroups[p.ModelName] = p.EnableGroup
		newModelQuotaTypeMap[p.ModelName] = p.QuotaType
	}

	// 各项缓存同时换成这一次的结果。
	pricingCacheLock.Lock()
	pricingMap = newPricing
	vendorsList = newVendors
	supportedEndpointMap = newSupportedEndpointMap
	modelSupportEndpointTypes = newModelSupportEndpointTypes
	modelEnableGroups = newModelEnableGroups
	modelQuotaTypeMap = newModelQuotaTypeMap
	lastGetPricingTime = time.Now()
	pricingCacheLock.Unlock()
	return nil
}

// GetSupportedEndpointMap 返回全局端点到路径的映射。返回的映射归缓存所有，调用方只读、不得改写。
func GetSupportedEndpointMap() map[string]common.EndpointInfo {
	pricingCacheLock.RLock()
	defer pricingCacheLock.RUnlock()
	return supportedEndpointMap
}
