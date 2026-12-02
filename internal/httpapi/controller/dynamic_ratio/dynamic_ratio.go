package dynamicratiocontroller

import (
	"fmt"
	"github.com/NookMux/NookMux/internal/common"
	audit "github.com/NookMux/NookMux/internal/domain/audit"
	domaingroup "github.com/NookMux/NookMux/internal/domain/group"
	"github.com/NookMux/NookMux/internal/httpapi"
	"github.com/NookMux/NookMux/internal/i18n"
	"github.com/NookMux/NookMux/internal/store/audit"
	"github.com/NookMux/NookMux/internal/store/channel"
	"github.com/NookMux/NookMux/internal/store/option"
	"github.com/NookMux/NookMux/internal/store/user"
	"github.com/gin-gonic/gin"
	"strconv"
	"strings"
)

// GetDynamicRatioRules 获取规则列表
func GetDynamicRatioRules(c *gin.Context) {
	rules, err := channelstore.GetDynamicRatioRules()
	if err != nil {
		common.SysError("failed to get dynamic ratio rules: " + err.Error())
		httpapi.ApiErrorI18n(c, i18n.MsgDatabaseError)
		return
	}
	httpapi.ApiSuccess(c, rules)
}

// CreateDynamicRatioRule 创建规则
func CreateDynamicRatioRule(c *gin.Context) {
	var rule channelstore.DynamicRatioRule
	if err := c.ShouldBindJSON(&rule); err != nil {
		httpapi.ApiErrorI18n(c, i18n.MsgInvalidRequestBody)
		return
	}
	if err := rule.Validate(); err != nil {
		httpapi.ApiErrorI18n(c, i18n.MsgInvalidParams)
		return
	}
	if err := channelstore.CreateDynamicRatioRule(&rule); err != nil {
		common.SysError("failed to create dynamic ratio rule: " + err.Error())
		httpapi.ApiErrorI18n(c, i18n.MsgDatabaseError)
		return
	}
	refreshDynamicRatioCache("creation", fmt.Sprintf("id %d", rule.Id))
	audit.RecordAudit(c, auditstore.AuditModuleDynamicRatio, auditstore.AuditActionCreate, "新增动态倍率规则", nil, rule)
	httpapi.ApiSuccess(c, rule)
}

// UpdateDynamicRatioRule 更新规则
func UpdateDynamicRatioRule(c *gin.Context) {
	var rule channelstore.DynamicRatioRule
	if err := c.ShouldBindJSON(&rule); err != nil {
		httpapi.ApiErrorI18n(c, i18n.MsgInvalidRequestBody)
		return
	}
	if rule.Id == 0 {
		httpapi.ApiErrorI18n(c, i18n.MsgDynamicRatioRuleIDRequired)
		return
	}
	if err := rule.Validate(); err != nil {
		httpapi.ApiErrorI18n(c, i18n.MsgInvalidParams)
		return
	}
	// 查询更新前的原始数据用于审计差异对比
	origin, err := channelstore.GetDynamicRatioRuleById(rule.Id)
	if err != nil {
		common.SysError("failed to get dynamic ratio rule by id: " + err.Error())
		httpapi.ApiErrorI18n(c, i18n.MsgDatabaseError)
		return
	}
	if err := channelstore.UpdateDynamicRatioRule(&rule); err != nil {
		common.SysError("failed to update dynamic ratio rule: " + err.Error())
		httpapi.ApiErrorI18n(c, i18n.MsgDatabaseError)
		return
	}
	refreshDynamicRatioCache("update", fmt.Sprintf("id %d", rule.Id))
	audit.RecordAudit(c, auditstore.AuditModuleDynamicRatio, auditstore.AuditActionUpdate, "修改动态倍率规则", origin, rule)
	httpapi.ApiSuccess(c, rule)
}

// DeleteDynamicRatioRule 删除规则
func DeleteDynamicRatioRule(c *gin.Context) {
	idStr := c.Param("id")
	id, err := strconv.ParseInt(idStr, 10, 64)
	if err != nil {
		httpapi.ApiErrorI18n(c, i18n.MsgDynamicRatioInvalidRuleID)
		return
	}
	if err := channelstore.DeleteDynamicRatioRule(id); err != nil {
		common.SysError("failed to delete dynamic ratio rule: " + err.Error())
		httpapi.ApiErrorI18n(c, i18n.MsgDatabaseError)
		return
	}
	refreshDynamicRatioCache("deletion", fmt.Sprintf("id %d", id))
	audit.RecordAudit(c, auditstore.AuditModuleDynamicRatio, auditstore.AuditActionDelete, "删除动态倍率规则 #"+strconv.FormatInt(id, 10), nil, map[string]interface{}{"id": id})
	httpapi.ApiSuccess(c, nil)
}

// ReorderDynamicRatioRules 重排优先级
func ReorderDynamicRatioRules(c *gin.Context) {
	var req struct {
		Ids []int64 `json:"ids"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		httpapi.ApiErrorI18n(c, i18n.MsgInvalidRequestBody)
		return
	}
	if len(req.Ids) == 0 {
		httpapi.ApiErrorI18n(c, i18n.MsgDynamicRatioIDListRequired)
		return
	}
	if err := channelstore.ReorderDynamicRatioRules(req.Ids); err != nil {
		common.SysError("failed to reorder dynamic ratio rules: " + err.Error())
		httpapi.ApiErrorI18n(c, i18n.MsgDatabaseError)
		return
	}
	refreshDynamicRatioCache("reorder", fmt.Sprintf("ids %v", req.Ids))
	audit.RecordAudit(c, auditstore.AuditModuleDynamicRatio, auditstore.AuditActionUpdate, "重排动态倍率规则", nil, map[string]interface{}{"ids": req.Ids})
	httpapi.ApiSuccess(c, nil)
}

// refreshDynamicRatioCache 在规则的新增、修改、删除与重排落库之后按数据库刷新动态倍率缓存，action 与
// target 指明是哪一次改动。操作本身已经成功，刷新出错不改变操作的结果：缓存保留原有的规则，错误
// 带着原因记入系统错误日志。
func refreshDynamicRatioCache(action, target string) {
	if err := channelstore.InitDynamicRatioCache(); err != nil {
		common.SysError(fmt.Sprintf("dynamic ratio rule %s (%s) succeeded but dynamic ratio cache was not refreshed: %v", action, target, err))
	}
}

// SetDynamicRatioEnabled 全局开关
func SetDynamicRatioEnabled(c *gin.Context) {
	var req struct {
		Enabled bool `json:"enabled"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		httpapi.ApiErrorI18n(c, i18n.MsgInvalidRequestBody)
		return
	}
	if err := optionstore.UpdateOption("DynamicRatioEnabled", strconv.FormatBool(req.Enabled)); err != nil {
		common.SysError("failed to update DynamicRatioEnabled option: " + err.Error())
		httpapi.ApiErrorI18n(c, i18n.MsgDatabaseError)
		return
	}
	audit.RecordAudit(c, auditstore.AuditModuleDynamicRatio, auditstore.AuditActionUpdate, "设置动态倍率开关: "+strconv.FormatBool(req.Enabled), nil, map[string]interface{}{"enabled": req.Enabled})
	httpapi.ApiSuccess(c, nil)
}

// GetDynamicRatioStatus 用户端动态倍率状态
func GetDynamicRatioStatus(c *gin.Context) {
	group := strings.TrimSpace(c.Query("group"))
	userId := c.GetInt("id")
	user, err := userstore.GetUserById(userId, false)
	if err != nil {
		common.SysError("failed to get user by id: " + err.Error())
		httpapi.ApiErrorI18n(c, i18n.MsgDatabaseError)
		return
	}

	if group != "" {
		if !domaingroup.GroupInUserUsableGroups(user.Group, group) {
			httpapi.ApiErrorI18n(c, i18n.MsgDynamicRatioGroupForbidden)
			return
		}
		httpapi.ApiSuccess(c, channelstore.GetDynamicRatioStatus(group))
		return
	}

	usableGroups := domaingroup.GetUserUsableGroups(user.Group)
	groups := make([]string, 0, len(usableGroups)+1)
	for usableGroup := range usableGroups {
		groups = append(groups, usableGroup)
	}
	if user.Group != "" {
		groups = append(groups, user.Group)
	}

	status := channelstore.GetDynamicRatioStatusForGroups(groups)
	httpapi.ApiSuccess(c, status)
}
