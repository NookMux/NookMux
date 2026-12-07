package channelstore

import (
	"fmt"
	"github.com/NookMux/NookMux/internal/common"
	"github.com/NookMux/NookMux/internal/config/ratio"
	"github.com/NookMux/NookMux/internal/store/db"
	"github.com/NookMux/NookMux/pkg/jsonx"
	"gorm.io/gorm/clause"
	"math"
	"sort"
	"strings"
	"time"
)

// DynamicRatioRule 动态倍率规则
type DynamicRatioRule struct {
	Id          int64   `json:"id" gorm:"primaryKey"`
	Enable      bool    `json:"enable" gorm:"default:true"`
	Group       string  `json:"group" gorm:"not null;index"`
	Models      string  `json:"models" gorm:"default:''"` // JSON 数组字符串，为空表示匹配所有模型
	Concurrency *int64  `json:"concurrency" gorm:""`
	Weekdays    string  `json:"weekdays" gorm:"default:''"`
	StartTime   string  `json:"start_time" gorm:"default:''"`
	EndTime     string  `json:"end_time" gorm:"default:''"`
	Ratio       float64 `json:"ratio" gorm:"not null"`
	Priority    int     `json:"priority" gorm:"default:0;index"`
	CreatedAt   int64   `json:"created_at" gorm:"not null"`
	UpdatedAt   int64   `json:"updated_at" gorm:"not null"`
}

func (DynamicRatioRule) TableName() string {
	return "dynamic_ratio_rules"
}

// Validate 校验规则字段
func (r *DynamicRatioRule) Validate() error {
	if r.Group == "" {
		return fmt.Errorf("分组不能为空")
	}
	if !ratio.ContainsGroupRatio(r.Group) {
		return fmt.Errorf("分组 %s 不存在", r.Group)
	}
	if r.Models != "" {
		var models []string
		if err := jsonx.UnmarshalJsonStr(r.Models, &models); err != nil {
			return fmt.Errorf("模型列表格式错误，应为 JSON 字符串数组")
		}
		for _, m := range models {
			if strings.TrimSpace(m) == "" {
				return fmt.Errorf("模型名称不能为空")
			}
		}
	}
	if r.Ratio <= 0 {
		return fmt.Errorf("倍率必须大于 0")
	}
	if r.Concurrency != nil && *r.Concurrency <= 0 {
		return fmt.Errorf("并发阈值必须大于 0")
	}
	if (r.StartTime == "") != (r.EndTime == "") {
		return fmt.Errorf("开始时间和结束时间必须同时设置或同时留空")
	}
	if r.StartTime != "" {
		if _, err := time.Parse("15:04", r.StartTime); err != nil {
			return fmt.Errorf("开始时间格式错误，应为 HH:MM")
		}
	}
	if r.EndTime != "" {
		if _, err := time.Parse("15:04", r.EndTime); err != nil {
			return fmt.Errorf("结束时间格式错误，应为 HH:MM")
		}
	}
	if r.Weekdays != "" {
		var days []int
		if err := jsonx.UnmarshalJsonStr(r.Weekdays, &days); err != nil {
			return fmt.Errorf("星期格式错误，应为 JSON 数组")
		}
		for _, d := range days {
			if d < 0 || d > 6 {
				return fmt.Errorf("星期值必须在 0-6 范围内")
			}
		}
	}
	return nil
}

// GetDynamicRatioRules 获取所有规则
func GetDynamicRatioRules() ([]*DynamicRatioRule, error) {
	var rules []*DynamicRatioRule
	err := dbstore.DB.Order(clause.OrderByColumn{Column: clause.Column{Name: "priority"}}).Order(clause.OrderByColumn{Column: clause.Column{Name: "id"}}).Find(&rules).Error
	return rules, err
}

// GetDynamicRatioRuleById 按 ID 获取规则
func GetDynamicRatioRuleById(id int64) (*DynamicRatioRule, error) {
	var rule DynamicRatioRule
	err := dbstore.DB.Where(clause.Eq{Column: clause.PrimaryColumn, Value: id}).First(&rule).Error
	return &rule, err
}

// CreateDynamicRatioRule 创建规则。enable 等取值按调用方给定的值落库，停用的规则
// 不会被默认值改成启用。
func CreateDynamicRatioRule(rule *DynamicRatioRule) error {
	now := time.Now().Unix()
	rule.CreatedAt = now
	rule.UpdatedAt = now
	return dbstore.DB.CreateExact(rule)
}

// UpdateDynamicRatioRule 按主键把规则的全部数据列写成 rule 当前的取值，零值同样写入，更新时间取当前时刻；
// 规则不在库里时不写入任何行。
func UpdateDynamicRatioRule(rule *DynamicRatioRule) error {
	rule.UpdatedAt = time.Now().Unix()
	return dbstore.DB.Model(&DynamicRatioRule{}).Where(clause.Eq{Column: clause.Column{Name: "id"}, Value: rule.Id}).Updates(map[string]interface{}{
		"enable":      rule.Enable,
		"group":       rule.Group,
		"models":      rule.Models,
		"concurrency": rule.Concurrency,
		"weekdays":    rule.Weekdays,
		"start_time":  rule.StartTime,
		"end_time":    rule.EndTime,
		"ratio":       rule.Ratio,
		"priority":    rule.Priority,
		"updated_at":  rule.UpdatedAt,
	}).Error
}

// DeleteDynamicRatioRule 删除规则
func DeleteDynamicRatioRule(id int64) error {
	return dbstore.DB.Where(clause.Eq{Column: clause.PrimaryColumn, Value: id}).Delete(&DynamicRatioRule{}).Error
}

// ReorderDynamicRatioRules 重排优先级
func ReorderDynamicRatioRules(ids []int64) error {
	return dbstore.DB.Transaction(func(tx *dbstore.Handle) error {
		for i, id := range ids {
			if err := tx.Model(&DynamicRatioRule{}).Where(clause.Eq{Column: clause.Column{Name: "id"}, Value: id}).Update("priority", i).Error; err != nil {
				return err
			}
		}
		return nil
	})
}

// DynamicRatioStatus 用户端动态倍率状态
type DynamicRatioStatus struct {
	Enabled     bool                  `json:"enabled"`
	ActiveRatio float64               `json:"active_ratio"`
	ActiveGroup string                `json:"active_group,omitempty"`
	Timezone    string                `json:"timezone"`
	RulesCount  int                   `json:"rules_count"`
	Rules       []DynamicRatioSummary `json:"rules"`
}

// DynamicRatioSummary 规则摘要
type DynamicRatioSummary struct {
	Group       string  `json:"group"`
	Concurrency *int64  `json:"concurrency"`
	Weekdays    string  `json:"weekdays"`
	StartTime   string  `json:"start_time"`
	EndTime     string  `json:"end_time"`
	Ratio       float64 `json:"ratio"`
	Priority    int     `json:"priority"`
}

// GetDynamicRatioStatus 获取指定分组的动态倍率状态
func GetDynamicRatioStatus(group string) DynamicRatioStatus {
	return GetDynamicRatioStatusForGroups([]string{group})
}

// GetDynamicRatioStatusForGroups 获取多个可用分组中的动态倍率状态
func GetDynamicRatioStatusForGroups(groups []string) DynamicRatioStatus {
	status := DynamicRatioStatus{
		Enabled:     common.DynamicRatioEnabled,
		ActiveRatio: 1.0,
		Timezone:    common.StartupTimezoneName(),
	}

	if !common.DynamicRatioEnabled {
		return status
	}

	groups = normalizeDynamicRatioGroups(groups)
	if len(groups) == 0 {
		return status
	}
	groupSet := make(map[string]struct{}, len(groups))
	for _, group := range groups {
		groupSet[group] = struct{}{}
	}

	dynamicRatioCacheLock.RLock()
	rules := make([]parsedDynamicRatioRule, len(dynamicRatioRules))
	copy(rules, dynamicRatioRules)
	dynamicRatioCacheLock.RUnlock()

	var groupRules []parsedDynamicRatioRule
	for _, r := range rules {
		if _, ok := groupSet[r.Group]; ok {
			groupRules = append(groupRules, r)
		}
	}

	status.RulesCount = len(groupRules)
	status.Rules = make([]DynamicRatioSummary, 0, len(groupRules))
	for _, r := range groupRules {
		status.Rules = append(status.Rules, DynamicRatioSummary{
			Group:       r.Group,
			Concurrency: r.Concurrency,
			Weekdays:    r.Weekdays,
			StartTime:   r.StartTime,
			EndTime:     r.EndTime,
			Ratio:       r.Ratio,
			Priority:    r.Priority,
		})
	}

	// 计算当前生效倍率（状态概览不区分模型，展示所有匹配规则的最高倍率）
	concurrency := getActiveConnections()
	now := common.NowInStartupTimezone()
	hasActiveRatio := false
	for _, group := range groups {
		activeRatio := matchDynamicRatioIgnoreModel(rules, group, concurrency, now)
		if activeRatio <= 0 {
			continue
		}
		if !hasActiveRatio || math.Abs(activeRatio-1) > math.Abs(status.ActiveRatio-1) {
			status.ActiveRatio = activeRatio
			status.ActiveGroup = group
			hasActiveRatio = true
		}
	}

	return status
}

func normalizeDynamicRatioGroups(groups []string) []string {
	groupSet := make(map[string]struct{}, len(groups))
	for _, group := range groups {
		group = strings.TrimSpace(group)
		if group == "" {
			continue
		}
		groupSet[group] = struct{}{}
	}

	result := make([]string, 0, len(groupSet))
	for group := range groupSet {
		result = append(result, group)
	}
	sort.Strings(result)
	return result
}

// GetMatchedDynamicRatio 从缓存中匹配动态倍率，返回倍率值（0 表示未命中）
func GetMatchedDynamicRatio(group string, modelName string) float64 {
	if !common.DynamicRatioEnabled {
		return 0
	}

	dynamicRatioCacheLock.RLock()
	rules := dynamicRatioRules
	dynamicRatioCacheLock.RUnlock()

	return matchDynamicRatio(rules, group, modelName, getActiveConnections(), common.NowInStartupTimezone())
}

// matchDynamicRatio 核心匹配逻辑（纯函数，方便测试）
func matchDynamicRatio(rules []parsedDynamicRatioRule, group string, modelName string, concurrency int64, now time.Time) float64 {
	type scoredRule struct {
		rule           parsedDynamicRatioRule
		hasConcurrency bool
		concurrencyGap int64
		hasModel       bool
	}

	var matched []scoredRule
	currentMinutes := now.Hour()*60 + now.Minute()

	for _, r := range rules {
		if !r.Enable {
			continue
		}
		if r.Group != group {
			continue
		}

		// 检查模型条件
		modelMatched := false
		if r.ParsedModels != nil {
			// 规则指定了模型列表，需要匹配
			for _, pattern := range r.ParsedModels {
				if matchModelPattern(modelName, pattern) {
					modelMatched = true
					break
				}
			}
			if !modelMatched {
				continue
			}
		}

		effectiveWeekday := int(now.Weekday())

		// 检查时间段条件（使用预解析的分钟值）
		if r.HasTimeRange {
			startMinutes := r.ParsedStartMin
			endMinutes := r.ParsedEndMin

			if startMinutes <= endMinutes {
				// 不跨天
				if currentMinutes < startMinutes || currentMinutes >= endMinutes {
					continue
				}
			} else {
				// 跨天
				if currentMinutes < startMinutes && currentMinutes >= endMinutes {
					continue
				}
				if currentMinutes < endMinutes {
					effectiveWeekday = int(now.AddDate(0, 0, -1).Weekday())
				}
			}
		}

		// 检查并发条件
		if r.Concurrency != nil {
			if concurrency <= *r.Concurrency {
				// 当前并发 <= 阈值，不满足（需要严格大于）
				continue
			}
		}

		// 检查星期条件（使用预解析的数组）
		if r.ParsedWeekdays != nil {
			found := false
			for _, d := range r.ParsedWeekdays {
				if d == effectiveWeekday {
					found = true
					break
				}
			}
			if !found {
				continue
			}
		}

		sr := scoredRule{
			rule:           r,
			hasConcurrency: r.Concurrency != nil,
			hasModel:       r.ParsedModels != nil,
		}
		if r.Concurrency != nil {
			sr.concurrencyGap = concurrency - *r.Concurrency
		}
		matched = append(matched, sr)
	}

	if len(matched) == 0 {
		return 0
	}

	// 优先级裁决
	best := matched[0]
	for _, m := range matched[1:] {
		// 有模型条件的规则优先于无模型条件的规则
		if m.hasModel && !best.hasModel {
			best = m
		} else if !m.hasModel && best.hasModel {
			continue
		} else if m.hasConcurrency && !best.hasConcurrency {
			best = m
		} else if !m.hasConcurrency && best.hasConcurrency {
			continue
		} else if m.hasConcurrency && best.hasConcurrency {
			if m.concurrencyGap < best.concurrencyGap {
				best = m
			} else if m.concurrencyGap == best.concurrencyGap {
				if m.rule.Priority < best.rule.Priority {
					best = m
				} else if m.rule.Priority == best.rule.Priority && m.rule.Id < best.rule.Id {
					best = m
				}
			}
		} else {
			// 都没有并发条件
			if m.rule.Priority < best.rule.Priority {
				best = m
			} else if m.rule.Priority == best.rule.Priority && m.rule.Id < best.rule.Id {
				best = m
			}
		}
	}

	return best.rule.Ratio
}

// matchModelPattern 检查模型名是否匹配模式（支持 * 通配符）
func matchModelPattern(modelName string, pattern string) bool {
	if modelName == "" {
		return false
	}
	pattern = strings.TrimSpace(pattern)
	if pattern == "*" {
		return true
	}
	// 精确匹配
	if pattern == modelName {
		return true
	}
	// 前缀通配符: gpt-4*
	if strings.HasSuffix(pattern, "*") && !strings.Contains(pattern[:len(pattern)-1], "*") {
		prefix := pattern[:len(pattern)-1]
		return strings.HasPrefix(modelName, prefix)
	}
	// 后缀通配符: *-preview
	if strings.HasPrefix(pattern, "*") && !strings.Contains(pattern[1:], "*") {
		suffix := pattern[1:]
		return strings.HasSuffix(modelName, suffix)
	}
	return false
}

// matchDynamicRatioIgnoreModel 匹配动态倍率但忽略模型条件，用于状态概览
func matchDynamicRatioIgnoreModel(rules []parsedDynamicRatioRule, group string, concurrency int64, now time.Time) float64 {
	type scoredRule struct {
		rule           parsedDynamicRatioRule
		hasConcurrency bool
		concurrencyGap int64
	}

	var matched []scoredRule
	currentMinutes := now.Hour()*60 + now.Minute()

	for _, r := range rules {
		if !r.Enable {
			continue
		}
		if r.Group != group {
			continue
		}

		effectiveWeekday := int(now.Weekday())

		if r.HasTimeRange {
			startMinutes := r.ParsedStartMin
			endMinutes := r.ParsedEndMin

			if startMinutes <= endMinutes {
				if currentMinutes < startMinutes || currentMinutes >= endMinutes {
					continue
				}
			} else {
				if currentMinutes < startMinutes && currentMinutes >= endMinutes {
					continue
				}
				if currentMinutes < endMinutes {
					effectiveWeekday = int(now.AddDate(0, 0, -1).Weekday())
				}
			}
		}

		if r.Concurrency != nil {
			if concurrency <= *r.Concurrency {
				continue
			}
		}

		if r.ParsedWeekdays != nil {
			found := false
			for _, d := range r.ParsedWeekdays {
				if d == effectiveWeekday {
					found = true
					break
				}
			}
			if !found {
				continue
			}
		}

		sr := scoredRule{
			rule:           r,
			hasConcurrency: r.Concurrency != nil,
		}
		if r.Concurrency != nil {
			sr.concurrencyGap = concurrency - *r.Concurrency
		}
		matched = append(matched, sr)
	}

	if len(matched) == 0 {
		return 0
	}

	best := matched[0]
	for _, m := range matched[1:] {
		if m.hasConcurrency && !best.hasConcurrency {
			best = m
		} else if !m.hasConcurrency && best.hasConcurrency {
			continue
		} else if m.hasConcurrency && best.hasConcurrency {
			if m.concurrencyGap < best.concurrencyGap {
				best = m
			} else if m.concurrencyGap == best.concurrencyGap {
				if m.rule.Priority < best.rule.Priority {
					best = m
				} else if m.rule.Priority == best.rule.Priority && m.rule.Id < best.rule.Id {
					best = m
				}
			}
		} else {
			if m.rule.Priority < best.rule.Priority {
				best = m
			} else if m.rule.Priority == best.rule.Priority && m.rule.Id < best.rule.Id {
				best = m
			}
		}
	}

	return best.rule.Ratio
}

// getActiveConnections 获取当前 relay 并发数
func getActiveConnections() int64 {
	if common.GetActiveConnectionsFunc != nil {
		return common.GetActiveConnectionsFunc()
	}
	return 0
}
