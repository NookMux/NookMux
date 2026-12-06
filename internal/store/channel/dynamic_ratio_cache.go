package channelstore

import (
	"fmt"
	"github.com/NookMux/NookMux/internal/common"
	"github.com/NookMux/NookMux/internal/store/db"
	"github.com/NookMux/NookMux/pkg/jsonx"
	"gorm.io/gorm/clause"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// parsedDynamicRatioRule 预解析后的缓存规则，避免热路径重复 JSON 解析
type parsedDynamicRatioRule struct {
	DynamicRatioRule          // 嵌入原始规则，保留所有原始字段供前端展示
	ParsedWeekdays   []int    // 预解析后的星期数组，nil 表示不限
	ParsedModels     []string // 预解析后的模型列表，nil 表示不限（匹配所有模型）
	ParsedStartMin   int      // 预解析后的开始时间（分钟），-1 表示不限
	ParsedEndMin     int      // 预解析后的结束时间（分钟），-1 表示不限
	HasTimeRange     bool     // 是否有时间条件
}

var (
	dynamicRatioRules     []parsedDynamicRatioRule
	dynamicRatioCacheLock sync.RWMutex
)

// parseDynamicRatioRules 将 DB 规则转换为预解析后的缓存规则
func parseDynamicRatioRules(rules []DynamicRatioRule) []parsedDynamicRatioRule {
	result := make([]parsedDynamicRatioRule, 0, len(rules))
	for _, r := range rules {
		parsed := parsedDynamicRatioRule{
			DynamicRatioRule: r,
			ParsedStartMin:   -1,
			ParsedEndMin:     -1,
		}

		// 预解析 Weekdays
		if r.Weekdays != "" {
			var days []int
			if err := jsonx.UnmarshalJsonStr(r.Weekdays, &days); err == nil && len(days) > 0 {
				parsed.ParsedWeekdays = days
			}
		}

		// 预解析 Models
		if r.Models != "" {
			var models []string
			if err := jsonx.UnmarshalJsonStr(r.Models, &models); err == nil && len(models) > 0 {
				parsed.ParsedModels = models
			}
		}

		// 预解析 StartTime / EndTime
		if r.StartTime != "" && r.EndTime != "" {
			startParts := strings.Split(r.StartTime, ":")
			endParts := strings.Split(r.EndTime, ":")
			if len(startParts) == 2 && len(endParts) == 2 {
				sh, _ := strconv.Atoi(startParts[0])
				sm, _ := strconv.Atoi(startParts[1])
				eh, _ := strconv.Atoi(endParts[0])
				em, _ := strconv.Atoi(endParts[1])
				parsed.ParsedStartMin = sh*60 + sm
				parsed.ParsedEndMin = eh*60 + em
				parsed.HasTimeRange = parsed.ParsedStartMin != parsed.ParsedEndMin
			}
		}

		result = append(result, parsed)
	}
	return result
}

// InitDynamicRatioCache 按数据库重新加载动态倍率缓存：启动时加载，规则的新增、修改、删除与重排落库
// 之后刷新，定时同步也走这里。缓存里只放启用的规则，按 priority 与主键升序排列。读库出错时返回带着
// 原因的错误，缓存保持不变。
func InitDynamicRatioCache() error {
	var rules []DynamicRatioRule
	if err := dbstore.DB.Where(clause.Eq{Column: clause.Column{Name: "enable"}, Value: true}).
		Order(clause.OrderByColumn{Column: clause.Column{Name: "priority"}}).
		Order(clause.OrderByColumn{Column: clause.Column{Name: "id"}}).
		Find(&rules).Error; err != nil {
		return fmt.Errorf("failed to load dynamic ratio rules: %w", err)
	}

	parsed := parseDynamicRatioRules(rules)

	dynamicRatioCacheLock.Lock()
	dynamicRatioRules = parsed
	dynamicRatioCacheLock.Unlock()

	common.SysLog("dynamic ratio rules synced from database")
	return nil
}

// SyncDynamicRatioCache 按给定的频率（秒）定时按数据库同步动态倍率缓存。
func SyncDynamicRatioCache(frequency int) {
	for {
		time.Sleep(time.Duration(frequency) * time.Second)
		syncDynamicRatioCache()
	}
}

// syncDynamicRatioCache 按数据库同步一次动态倍率缓存。同步出错时缓存保持不变，错误带着原因记入
// 系统错误日志，之后的同步照常进行。
func syncDynamicRatioCache() {
	common.SysLog("syncing dynamic ratio rules from database")
	if err := InitDynamicRatioCache(); err != nil {
		common.SysError("failed to sync dynamic ratio rules from database: " + err.Error())
	}
}

// SetDynamicRatioRulesForTest 测试用：直接设置缓存规则
func SetDynamicRatioRulesForTest(rules []DynamicRatioRule) {
	// 排序：priority ASC, id ASC
	sort.Slice(rules, func(i, j int) bool {
		if rules[i].Priority != rules[j].Priority {
			return rules[i].Priority < rules[j].Priority
		}
		return rules[i].Id < rules[j].Id
	})

	parsed := parseDynamicRatioRules(rules)

	dynamicRatioCacheLock.Lock()
	dynamicRatioRules = parsed
	dynamicRatioCacheLock.Unlock()
}

// GetDynamicRatioRulesFromCache 获取缓存中的规则（测试用）
func GetDynamicRatioRulesFromCache() []parsedDynamicRatioRule {
	dynamicRatioCacheLock.RLock()
	defer dynamicRatioCacheLock.RUnlock()
	result := make([]parsedDynamicRatioRule, len(dynamicRatioRules))
	copy(result, dynamicRatioRules)
	return result
}
