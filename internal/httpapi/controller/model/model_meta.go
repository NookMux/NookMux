package modelcontroller

import (
	"fmt"

	"github.com/NookMux/NookMux/internal/common"
	audit "github.com/NookMux/NookMux/internal/domain/audit"
	"github.com/NookMux/NookMux/internal/domain/channel/constant"
	"github.com/NookMux/NookMux/internal/httpapi"
	"github.com/NookMux/NookMux/internal/i18n"
	"github.com/NookMux/NookMux/internal/store/audit"
	"github.com/NookMux/NookMux/internal/store/db"
	"github.com/NookMux/NookMux/internal/store/pricing"
	"github.com/NookMux/NookMux/internal/store/vendor_meta"
	"github.com/NookMux/NookMux/pkg/jsonx"
	"github.com/gin-gonic/gin"
	"sort"
	"strconv"
	"strings"
)

// GetAllModelsMeta 获取模型列表（分页）
func GetAllModelsMeta(c *gin.Context) {

	pageInfo := common.GetPageQuery(c)
	modelsMeta, err := vendormetastore.GetAllModels(pageInfo.GetStartIdx(), pageInfo.GetPageSize())
	if err != nil {
		common.SysError("failed to get all models: " + err.Error())
		httpapi.ApiErrorI18n(c, i18n.MsgDatabaseError)
		return
	}
	// 批量填充附加字段，提升列表接口性能
	if err := enrichModels(modelsMeta); err != nil {
		common.SysError("failed to enrich models: " + err.Error())
		httpapi.ApiErrorI18n(c, i18n.MsgDatabaseError)
		return
	}
	var total int64
	if err := dbstore.DB.Model(&vendormetastore.Model{}).Count(&total).Error; err != nil {
		common.SysError("failed to count models: " + err.Error())
		httpapi.ApiErrorI18n(c, i18n.MsgDatabaseError)
		return
	}

	// 统计供应商计数（全部数据，不受分页影响）
	vendorCounts, err := vendormetastore.GetVendorModelCounts()
	if err != nil {
		common.SysError("failed to get vendor model counts: " + err.Error())
		httpapi.ApiErrorI18n(c, i18n.MsgDatabaseError)
		return
	}

	pageInfo.SetTotal(int(total))
	pageInfo.SetItems(modelsMeta)
	httpapi.ApiSuccess(c, gin.H{
		"items":         modelsMeta,
		"total":         total,
		"page":          pageInfo.GetPage(),
		"page_size":     pageInfo.GetPageSize(),
		"vendor_counts": vendorCounts,
	})
}

// SearchModelsMeta 搜索模型列表
func SearchModelsMeta(c *gin.Context) {

	keyword := c.Query("keyword")
	vendor := c.Query("vendor")
	pageInfo := common.GetPageQuery(c)

	modelsMeta, total, err := vendormetastore.SearchModels(keyword, vendor, pageInfo.GetStartIdx(), pageInfo.GetPageSize())
	if err != nil {
		common.SysError("failed to search models: " + err.Error())
		httpapi.ApiErrorI18n(c, i18n.MsgDatabaseError)
		return
	}
	// 批量填充附加字段，提升列表接口性能
	if err := enrichModels(modelsMeta); err != nil {
		common.SysError("failed to enrich models: " + err.Error())
		httpapi.ApiErrorI18n(c, i18n.MsgDatabaseError)
		return
	}
	pageInfo.SetTotal(int(total))
	pageInfo.SetItems(modelsMeta)
	httpapi.ApiSuccess(c, pageInfo)
}

// GetModelMeta 根据 ID 获取单条模型信息
func GetModelMeta(c *gin.Context) {
	idStr := c.Param("id")
	id, err := strconv.Atoi(idStr)
	if err != nil {
		httpapi.ApiErrorI18n(c, i18n.MsgInvalidParams)
		return
	}
	var m vendormetastore.Model
	if err := dbstore.DB.First(&m, id).Error; err != nil {
		common.SysError("failed to get model by id: " + err.Error())
		httpapi.ApiErrorI18n(c, i18n.MsgDatabaseError)
		return
	}
	if err := enrichModels([]*vendormetastore.Model{&m}); err != nil {
		common.SysError("failed to enrich model: " + err.Error())
		httpapi.ApiErrorI18n(c, i18n.MsgDatabaseError)
		return
	}
	httpapi.ApiSuccess(c, &m)
}

// CreateModelMeta 新建模型
func CreateModelMeta(c *gin.Context) {
	var m vendormetastore.Model
	if err := c.ShouldBindJSON(&m); err != nil {
		httpapi.ApiErrorI18n(c, i18n.MsgInvalidRequestBody)
		return
	}
	if m.ModelName == "" {
		httpapi.ApiErrorI18n(c, i18n.MsgModelMetaNameRequired)
		return
	}
	// 名称冲突检查
	if dup, err := vendormetastore.IsModelNameDuplicated(0, m.ModelName); err != nil {
		common.SysError("failed to check model name duplication: " + err.Error())
		httpapi.ApiErrorI18n(c, i18n.MsgDatabaseError)
		return
	} else if dup {
		httpapi.ApiErrorI18n(c, i18n.MsgModelMetaNameExists)
		return
	}

	if err := m.Insert(); err != nil {
		common.SysError("failed to insert model: " + err.Error())
		httpapi.ApiErrorI18n(c, i18n.MsgDatabaseError)
		return
	}
	refreshPricingCache("creation", m.Id)
	audit.RecordAudit(c, auditstore.AuditModuleModel, auditstore.AuditActionCreate, "新增模型: "+m.ModelName, nil, m)
	httpapi.ApiSuccess(c, &m)
}

// UpdateModelMeta 更新模型
func UpdateModelMeta(c *gin.Context) {
	statusOnly := c.Query("status_only") == "true"

	var m vendormetastore.Model
	if err := c.ShouldBindJSON(&m); err != nil {
		httpapi.ApiErrorI18n(c, i18n.MsgInvalidRequestBody)
		return
	}
	if m.Id == 0 {
		httpapi.ApiErrorI18n(c, i18n.MsgModelMetaMissingID)
		return
	}

	// 查询更新前的原始数据用于审计差异对比
	var origin vendormetastore.Model
	if err := dbstore.DB.First(&origin, "id = ?", m.Id).Error; err != nil {
		common.SysError("failed to get model origin: " + err.Error())
		httpapi.ApiErrorI18n(c, i18n.MsgDatabaseError)
		return
	}

	if statusOnly {
		// 只更新状态，防止误清空其他字段
		if err := dbstore.DB.Model(&vendormetastore.Model{}).Where("id = ?", m.Id).Update("status", m.Status).Error; err != nil {
			common.SysError("failed to update model status: " + err.Error())
			httpapi.ApiErrorI18n(c, i18n.MsgDatabaseError)
			return
		}
		// after 使用 origin 副本+新 status，避免请求体零值字段产生噪声 diff
		afterModel := origin
		afterModel.Status = m.Status
		audit.RecordAudit(c, auditstore.AuditModuleModel, auditstore.AuditActionUpdate, "修改模型: "+origin.ModelName, origin, afterModel)
	} else {
		// 名称冲突检查
		if dup, err := vendormetastore.IsModelNameDuplicated(m.Id, m.ModelName); err != nil {
			common.SysError("failed to check model name duplication: " + err.Error())
			httpapi.ApiErrorI18n(c, i18n.MsgDatabaseError)
			return
		} else if dup {
			httpapi.ApiErrorI18n(c, i18n.MsgModelMetaNameExists)
			return
		}

		if err := m.Update(); err != nil {
			common.SysError("failed to update model: " + err.Error())
			httpapi.ApiErrorI18n(c, i18n.MsgDatabaseError)
			return
		}
		audit.RecordAudit(c, auditstore.AuditModuleModel, auditstore.AuditActionUpdate, "修改模型: "+m.ModelName, origin, m)
	}
	refreshPricingCache("update", m.Id)
	httpapi.ApiSuccess(c, &m)
}

// DeleteModelMeta 删除模型
func DeleteModelMeta(c *gin.Context) {
	idStr := c.Param("id")
	id, err := strconv.Atoi(idStr)
	if err != nil {
		httpapi.ApiErrorI18n(c, i18n.MsgInvalidParams)
		return
	}
	if err := dbstore.DB.Delete(&vendormetastore.Model{}, id).Error; err != nil {
		common.SysError("failed to delete model: " + err.Error())
		httpapi.ApiErrorI18n(c, i18n.MsgDatabaseError)
		return
	}
	refreshPricingCache("deletion", id)
	audit.RecordAudit(c, auditstore.AuditModuleModel, auditstore.AuditActionDelete, "删除模型 #"+strconv.Itoa(id), nil, map[string]interface{}{"id": id})
	httpapi.ApiSuccess(c, nil)
}

// refreshPricingCache 在模型元数据的新增、修改、删除落库之后重新计算定价缓存。操作本身已经
// 成功，重新计算出错不改变操作的结果：定价缓存保留原有的数据，到期之后 GetPricing 会再按
// 数据库重新加载；错误带着原因记入系统错误日志。
func refreshPricingCache(action string, modelID int) {
	if err := pricingstore.RefreshPricing(); err != nil {
		common.SysError(fmt.Sprintf("model %s (id %d) succeeded but pricing cache was not refreshed: %v", action, modelID, err))
	}
}

// enrichModels 批量填充附加信息：端点、渠道、分组、计费类型，避免 N+1 查询。
// 绑定渠道查询失败时返回错误，调用方不得把缺少渠道信息的模型当作完整结果返回。
func enrichModels(models []*vendormetastore.Model) error {
	if len(models) == 0 {
		return nil
	}

	// 1) 拆分精确与规则匹配
	exactNames := make([]string, 0)
	exactIdx := make(map[string][]int) // modelName -> indices in models
	ruleIndices := make([]int, 0)
	for i, m := range models {
		if m == nil {
			continue
		}
		if m.NameRule == vendormetastore.NameRuleExact {
			exactNames = append(exactNames, m.ModelName)
			exactIdx[m.ModelName] = append(exactIdx[m.ModelName], i)
		} else {
			ruleIndices = append(ruleIndices, i)
		}
	}

	// 2) 批量查询精确模型的绑定渠道
	channelsByModel, err := vendormetastore.GetBoundChannelsByModelsMap(exactNames)
	if err != nil {
		return err
	}

	// 3) 精确模型：端点从缓存、渠道批量映射、分组/计费类型从缓存
	for name, indices := range exactIdx {
		chs := channelsByModel[name]
		for _, idx := range indices {
			mm := models[idx]
			if mm.Endpoints == "" {
				eps := pricingstore.GetModelSupportEndpointTypes(mm.ModelName)
				if b, err := jsonx.Marshal(eps); err == nil {
					mm.Endpoints = string(b)
				}
			}
			mm.BoundChannels = chs
			mm.EnableGroups = pricingstore.GetModelEnableGroups(mm.ModelName)
			mm.QuotaTypes = pricingstore.GetModelQuotaTypes(mm.ModelName)
		}
	}

	if len(ruleIndices) == 0 {
		return nil
	}

	// 4) 一次性读取定价缓存，内存匹配所有规则模型
	pricings := pricingstore.GetPricing()

	// 为全部规则模型收集匹配名集合、端点并集、分组并集、配额集合
	matchedNamesByIdx := make(map[int][]string)
	endpointSetByIdx := make(map[int]map[constant.EndpointType]struct{})
	groupSetByIdx := make(map[int]map[string]struct{})
	quotaSetByIdx := make(map[int]map[int]struct{})

	for _, p := range pricings {
		for _, idx := range ruleIndices {
			mm := models[idx]
			var matched bool
			switch mm.NameRule {
			case vendormetastore.NameRulePrefix:
				matched = strings.HasPrefix(p.ModelName, mm.ModelName)
			case vendormetastore.NameRuleSuffix:
				matched = strings.HasSuffix(p.ModelName, mm.ModelName)
			case vendormetastore.NameRuleContains:
				matched = strings.Contains(p.ModelName, mm.ModelName)
			}
			if !matched {
				continue
			}
			matchedNamesByIdx[idx] = append(matchedNamesByIdx[idx], p.ModelName)

			es := endpointSetByIdx[idx]
			if es == nil {
				es = make(map[constant.EndpointType]struct{})
				endpointSetByIdx[idx] = es
			}
			for _, et := range p.SupportedEndpointTypes {
				es[et] = struct{}{}
			}

			gs := groupSetByIdx[idx]
			if gs == nil {
				gs = make(map[string]struct{})
				groupSetByIdx[idx] = gs
			}
			for _, g := range p.EnableGroup {
				gs[g] = struct{}{}
			}

			qs := quotaSetByIdx[idx]
			if qs == nil {
				qs = make(map[int]struct{})
				quotaSetByIdx[idx] = qs
			}
			qs[p.QuotaType] = struct{}{}
		}
	}

	// 5) 汇总所有匹配到的模型名称，批量查询一次渠道
	allMatchedSet := make(map[string]struct{})
	for _, names := range matchedNamesByIdx {
		for _, n := range names {
			allMatchedSet[n] = struct{}{}
		}
	}
	allMatched := make([]string, 0, len(allMatchedSet))
	for n := range allMatchedSet {
		allMatched = append(allMatched, n)
	}
	matchedChannelsByModel, err := vendormetastore.GetBoundChannelsByModelsMap(allMatched)
	if err != nil {
		return err
	}

	// 6) 回填每个规则模型的并集信息
	for _, idx := range ruleIndices {
		mm := models[idx]

		// 端点并集 -> 序列化
		if es, ok := endpointSetByIdx[idx]; ok && mm.Endpoints == "" {
			eps := make([]constant.EndpointType, 0, len(es))
			for et := range es {
				eps = append(eps, et)
			}
			if b, err := jsonx.Marshal(eps); err == nil {
				mm.Endpoints = string(b)
			}
		}

		// 分组并集
		if gs, ok := groupSetByIdx[idx]; ok {
			groups := make([]string, 0, len(gs))
			for g := range gs {
				groups = append(groups, g)
			}
			mm.EnableGroups = groups
		}

		// 配额类型集合（保持去重并排序）
		if qs, ok := quotaSetByIdx[idx]; ok {
			arr := make([]int, 0, len(qs))
			for k := range qs {
				arr = append(arr, k)
			}
			sort.Ints(arr)
			mm.QuotaTypes = arr
		}

		// 渠道并集
		names := matchedNamesByIdx[idx]
		channelSet := make(map[string]vendormetastore.BoundChannel)
		for _, n := range names {
			for _, ch := range matchedChannelsByModel[n] {
				key := ch.Name + "_" + strconv.Itoa(ch.Type)
				channelSet[key] = ch
			}
		}
		if len(channelSet) > 0 {
			chs := make([]vendormetastore.BoundChannel, 0, len(channelSet))
			for _, ch := range channelSet {
				chs = append(chs, ch)
			}
			mm.BoundChannels = chs
		}

		// 匹配信息
		mm.MatchedModels = names
		mm.MatchedCount = len(names)
	}
	return nil
}
