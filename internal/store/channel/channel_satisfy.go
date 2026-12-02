package channelstore

import (
	"fmt"
	"github.com/NookMux/NookMux/internal/common"
	"github.com/NookMux/NookMux/internal/config/ratio"
	"github.com/NookMux/NookMux/internal/store/db"
	"gorm.io/gorm/clause"
)

// enabledAbilityOfChannelCondition 是「分组 group 下模型 model 由渠道 channelID 启用」的查询条件。
// group、model 都是保留字列：group 取 dbstore.CommonGroupCol 的引用形式，model 经占位符交给
// 方言引用。
func enabledAbilityOfChannelCondition(group, model string, channelID int) (string, []any) {
	return dbstore.CommonGroupCol + " = ? AND ? = ? AND channel_id = ? AND enabled = ?",
		[]any{group, clause.Column{Name: abilityModelColumn}, model, channelID, true}
}

// IsChannelEnabledForGroupModel 判断渠道 channelID 是否在分组 group 下提供模型 modelName。
// 内存缓存关闭时读取数据库；读取失败时渠道按不可用处理，错误记入系统错误日志。这条判定位于
// 请求分发的路径上，结果只决定本次是否沿用亲和渠道：读取失败时按常规重新选渠道，不让请求失败。
func IsChannelEnabledForGroupModel(group string, modelName string, channelID int) bool {
	if group == "" || modelName == "" || channelID <= 0 {
		return false
	}
	if !common.MemoryCacheEnabled {
		enabled, err := isChannelEnabledForGroupModelDB(group, modelName, channelID)
		if err != nil {
			common.SysError(fmt.Sprintf("failed to check whether channel %d serves model %s in group %s: %v", channelID, modelName, group, err))
		}
		return enabled
	}

	channelSyncLock.RLock()
	defer channelSyncLock.RUnlock()

	if group2model2channels == nil {
		return false
	}

	if isChannelIDInList(group2model2channels[group][modelName], channelID) {
		return true
	}
	normalized := ratio.FormatMatchingModelName(modelName)
	if normalized != "" && normalized != modelName {
		return isChannelIDInList(group2model2channels[group][normalized], channelID)
	}
	return false
}

func IsChannelEnabledForAnyGroupModel(groups []string, modelName string, channelID int) bool {
	if len(groups) == 0 {
		return false
	}
	for _, g := range groups {
		if IsChannelEnabledForGroupModel(g, modelName, channelID) {
			return true
		}
	}
	return false
}

// isChannelEnabledForGroupModelDB 从数据库判断渠道 channelID 是否在分组 group 下启用模型
// modelName：先按模型名查，没有时再按归一化后的模型名查。统计失败时返回错误。
func isChannelEnabledForGroupModelDB(group string, modelName string, channelID int) (bool, error) {
	var count int64
	condition, args := enabledAbilityOfChannelCondition(group, modelName, channelID)
	if err := dbstore.DB.Model(&Ability{}).Where(condition, args...).Count(&count).Error; err != nil {
		return false, err
	}
	if count > 0 {
		return true, nil
	}
	normalized := ratio.FormatMatchingModelName(modelName)
	if normalized == "" || normalized == modelName {
		return false, nil
	}
	condition, args = enabledAbilityOfChannelCondition(group, normalized, channelID)
	if err := dbstore.DB.Model(&Ability{}).Where(condition, args...).Count(&count).Error; err != nil {
		return false, err
	}
	return count > 0, nil
}

func isChannelIDInList(list []int, channelID int) bool {
	for _, id := range list {
		if id == channelID {
			return true
		}
	}
	return false
}
