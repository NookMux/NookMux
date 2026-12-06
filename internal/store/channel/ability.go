package channelstore

import (
	"errors"
	"fmt"
	"strings"
	"sync"

	"github.com/NookMux/NookMux/internal/common"
	relayconstant "github.com/NookMux/NookMux/internal/relay/constant"
	"github.com/NookMux/NookMux/internal/store/db"
	"github.com/samber/lo"
	"gorm.io/gorm/clause"
)

// abilityModelColumn 是 abilities 表的 model 列。model 是保留字，写进条件时经 clause.Column
// 交给方言引用，不直接拼列名。
const abilityModelColumn = "model"

// abilityKey 是渠道能力行的全部主键列：只插入时按它判断能力行是否已经存在。
var abilityKey = []string{"group", "model", "channel_id"}

// enabledAbilityCondition 返回「分组 group 下模型 model 处于启用状态的能力」的条件。条件里的列名都经 ?
// 由 clause.Column 交给方言引用，group、model 是其中的保留字列。
func enabledAbilityCondition(group string, model string) clause.Expression {
	return dbstore.Expr("? = ? AND ? = ? AND ? = ?",
		clause.Column{Name: "group"}, group,
		clause.Column{Name: abilityModelColumn}, model,
		clause.Column{Name: "enabled"}, true,
	)
}

type Ability struct {
	Group     string  `json:"group" gorm:"type:varchar(64);primaryKey;autoIncrement:false"`
	Model     string  `json:"model" gorm:"type:varchar(255);primaryKey;autoIncrement:false"`
	ChannelId int     `json:"channel_id" gorm:"primaryKey;autoIncrement:false;index"`
	Enabled   bool    `json:"enabled"`
	Priority  *int64  `json:"priority" gorm:"bigint;default:0;index"`
	Weight    uint    `json:"weight" gorm:"default:0;index"`
	Tag       *string `json:"tag" gorm:"index"`
}

type AbilityWithChannel struct {
	Ability
	ChannelType int `json:"channel_type"`
}

func GetAllEnableAbilityWithChannels() ([]AbilityWithChannel, error) {
	var abilities []AbilityWithChannel
	err := dbstore.DB.Table("abilities").
		Select("abilities.*, channels.type as channel_type").
		Joins("left join channels on abilities.channel_id = channels.id").
		Where("abilities.enabled = ?", true).
		Scan(&abilities).Error
	return abilities, err
}

// GetGroupEnabledModels 返回分组 group 下处于启用状态的模型（去重），读取失败时返回错误。
func GetGroupEnabledModels(group string) ([]string, error) {
	var models []string
	err := dbstore.DB.Model(&Ability{}).
		Where(dbstore.Expr("? = ? AND ? = ?", clause.Column{Name: "group"}, group, clause.Column{Name: "enabled"}, true)).
		Distinct().
		Select("?", clause.Column{Name: abilityModelColumn}).
		Find(&models).Error
	return models, err
}

// GetEnabledModels 返回全部处于启用状态的模型（去重），读取失败时返回错误。
func GetEnabledModels() ([]string, error) {
	var models []string
	err := dbstore.DB.Model(&Ability{}).
		Where(clause.Eq{Column: clause.Column{Name: "enabled"}, Value: true}).
		Distinct().
		Select("?", clause.Column{Name: abilityModelColumn}).
		Find(&models).Error
	return models, err
}

// GetAllEnableAbilities 返回全部处于启用状态的能力，读取失败时返回错误。
func GetAllEnableAbilities() ([]Ability, error) {
	var abilities []Ability
	err := dbstore.DB.Where(clause.Eq{Column: clause.Column{Name: "enabled"}, Value: true}).Find(&abilities).Error
	return abilities, err
}

func getPriority(group string, model string, retry int) (int, error) {

	var priorities []int
	err := dbstore.DB.Model(&Ability{}).
		Select("DISTINCT(?)", clause.Column{Name: "priority"}).
		Where(enabledAbilityCondition(group, model)).
		Order(clause.OrderByColumn{Column: clause.Column{Name: "priority"}, Desc: true}). // 按优先级降序排序
		Pluck("priority", &priorities).Error                                              // Pluck用于将查询的结果直接扫描到一个切片中

	if err != nil {
		// 处理错误
		return 0, err
	}

	if len(priorities) == 0 {
		// 如果没有查询到优先级，则返回错误
		return 0, errors.New("数据库一致性被破坏")
	}

	// 确定要使用的优先级
	var priorityToUse int
	if retry >= len(priorities) {
		// 如果重试次数大于优先级数，则使用最小的优先级
		priorityToUse = priorities[len(priorities)-1]
	} else {
		priorityToUse = priorities[retry]
	}
	return priorityToUse, nil
}

// getPriorityCountDB 返回某分组/模型的启用能力在数据库里的优先级档数，统计失败时返回错误。
func getPriorityCountDB(group string, model string) (int, error) {
	var count int64
	if err := dbstore.DB.Model(&Ability{}).Where(enabledAbilityCondition(group, model)).Distinct("priority").Count(&count).Error; err != nil {
		return 0, err
	}
	return int(count), nil
}

func getChannelQuery(group string, model string, priorityIndex int, excludeChannelId int) (*dbstore.Handle, error) {
	condition := enabledAbilityCondition(group, model)
	var priorityCondition clause.Expression = dbstore.Expr("? = (?)", clause.Column{Name: "priority"},
		dbstore.DB.Model(&Ability{}).Select("MAX(?)", clause.Column{Name: "priority"}).Where(condition))
	if priorityIndex != 0 {
		priority, err := getPriority(group, model, priorityIndex)
		if err != nil {
			return nil, err
		}
		priorityCondition = clause.Eq{Column: "priority", Value: priority}
	}
	channelQuery := dbstore.DB.Where(clause.And(condition, priorityCondition))
	if excludeChannelId > 0 {
		channelQuery = channelQuery.Where("? != ?", clause.Column{Name: "channel_id"}, excludeChannelId)
	}
	return channelQuery, nil
}

func GetChannel(group string, model string, priorityIndex int, preferredAPIType int, excludeChannelId int) (*Channel, error) {
	return GetChannelWithRelayFormat(group, model, priorityIndex, preferredAPIType, "", excludeChannelId)
}

func chooseChannelIDFromAbilities(abilities []Ability, preferredAPIType int, relayFormat relayconstant.RelayFormat) int {
	if len(abilities) == 0 {
		return 0
	}
	abilities = preferAbilitiesByRequestFormat(abilities, preferredAPIType, relayFormat)
	weightSum := uint(0)
	for _, ability := range abilities {
		weightSum += ability.Weight + 10
	}
	weight := common.GetRandomInt(int(weightSum))
	for _, ability := range abilities {
		weight -= int(ability.Weight) + 10
		if weight <= 0 {
			return ability.ChannelId
		}
	}
	return 0
}

func GetChannelWithRelayFormat(group string, model string, priorityIndex int, preferredAPIType int, relayFormat relayconstant.RelayFormat, excludeChannelId int) (*Channel, error) {
	return getChannelWithRelayFormat(group, model, priorityIndex, preferredAPIType, relayFormat, excludeChannelId, false)
}

func getChannelWithRelayFormat(group string, model string, priorityIndex int, preferredAPIType int, relayFormat relayconstant.RelayFormat, excludeChannelId int, allowExcludedFallback bool) (*Channel, error) {
	var abilities []Ability

	var err error
	channelQuery, err := getChannelQuery(group, model, priorityIndex, excludeChannelId)
	if err != nil {
		return nil, err
	}
	err = channelQuery.Order(clause.OrderByColumn{Column: clause.Column{Name: "weight"}, Desc: true}).Find(&abilities).Error
	if err != nil {
		return nil, err
	}
	channel := Channel{Id: chooseChannelIDFromAbilities(abilities, preferredAPIType, relayFormat)}
	if channel.Id == 0 {
		// If exclusion left no candidates at current priority, fall through to next lower priority
		// 如果排除后在当前优先级无候选渠道，降级到下一个优先级
		if excludeChannelId > 0 {
			numPriorities, countErr := getPriorityCountDB(group, model)
			if countErr != nil {
				return nil, countErr
			}
			if priorityIndex+1 < numPriorities {
				fallbackQuery, fallbackErr := getChannelQuery(group, model, priorityIndex+1, 0)
				if fallbackErr != nil {
					return nil, fallbackErr
				}
				if fallbackErr = fallbackQuery.Order(clause.OrderByColumn{Column: clause.Column{Name: "weight"}, Desc: true}).Find(&abilities).Error; fallbackErr != nil {
					return nil, fallbackErr
				}
				channel.Id = chooseChannelIDFromAbilities(abilities, preferredAPIType, relayFormat)
			}
		}
		// No alternative exists: retry the original priority without exclusion so
		// one-channel and final-priority setups still honor RetryTimes.
		if channel.Id == 0 && excludeChannelId > 0 && allowExcludedFallback {
			fallbackQuery, fallbackErr := getChannelQuery(group, model, priorityIndex, 0)
			if fallbackErr != nil {
				return nil, fallbackErr
			}
			abilities = nil
			if fallbackErr = fallbackQuery.Order(clause.OrderByColumn{Column: clause.Column{Name: "weight"}, Desc: true}).Find(&abilities).Error; fallbackErr != nil {
				return nil, fallbackErr
			}
			channel.Id = chooseChannelIDFromAbilities(abilities, preferredAPIType, relayFormat)
		}
		if channel.Id == 0 {
			return nil, nil
		}
	}
	err = dbstore.DB.Where(clause.Eq{Column: clause.PrimaryColumn, Value: channel.Id}).First(&channel).Error
	return &channel, err
}

// newAbility 返回渠道在分组 group 下提供模型 model 的能力行：启用状态、优先级、权重与标签取自渠道。
func (channel *Channel) newAbility(group string, model string) Ability {
	return Ability{
		Group:     group,
		Model:     model,
		ChannelId: channel.Id,
		Enabled:   channel.Status == common.ChannelStatusEnabled,
		Priority:  channel.Priority,
		Weight:    uint(channel.GetWeight()),
		Tag:       channel.Tag,
	}
}

// AddAbilities 按渠道的模型与分组写入渠道能力，每个（分组 × 模型）一行；已经存在的
// 能力行保持不变。写入在自己的事务里完成。
func (channel *Channel) AddAbilities() error {
	return dbstore.DB.Transaction(channel.addAbilitiesTx)
}

// addAbilitiesTx 在事务 tx 里按渠道的模型与分组写入渠道能力，每个（分组 × 模型）一行；已经存在的
// 能力行保持不变。
func (channel *Channel) addAbilitiesTx(tx *dbstore.Handle) error {
	models_ := strings.Split(channel.Models, ",")
	groups_ := strings.Split(channel.Group, ",")
	abilitySet := make(map[string]struct{})
	abilities := make([]Ability, 0, len(models_))
	for _, model := range models_ {
		for _, group := range groups_ {
			key := group + "|" + model
			if _, exists := abilitySet[key]; exists {
				continue
			}
			abilitySet[key] = struct{}{}
			abilities = append(abilities, channel.newAbility(group, model))
		}
	}
	return tx.InsertIgnore(&abilities, abilityKey)
}

// DeleteAbilities 在事务 tx 里删除渠道的全部能力行。
func (channel *Channel) DeleteAbilities(tx *dbstore.Handle) error {
	return tx.Where(clause.Eq{Column: clause.Column{Name: "channel_id"}, Value: channel.Id}).Delete(&Ability{}).Error
}

// updateAbilitiesTx 在调用方的事务 tx 里按渠道的模型、分组、状态、优先级、权重与标签重建渠道能力：
// 先删除渠道现有的全部能力行，再写入新的能力行。调用方把渠道行的修改与这次重建放进同一个事务，
// 两边的改动一起提交或一起回滚。
func (channel *Channel) updateAbilitiesTx(tx *dbstore.Handle) error {
	if err := channel.DeleteAbilities(tx); err != nil {
		return err
	}
	return channel.addAbilitiesTx(tx)
}

// updateAbilityStatusTx 在调用方的事务 tx 里，让渠道 channelId 的能力行启用（enabled 为 true）或停用，与渠道状态保持一致。
func updateAbilityStatusTx(tx *dbstore.Handle, channelId int, enabled bool) error {
	return tx.Model(&Ability{}).Where(clause.Eq{Column: clause.Column{Name: "channel_id"}, Value: channelId}).Select("enabled").Update("enabled", enabled).Error
}

// updateAbilityStatusByTagTx 在调用方的事务 tx 里，让标签 tag 下全部渠道的能力行启用或停用，与渠道状态保持一致。
func updateAbilityStatusByTagTx(tx *dbstore.Handle, tag string, enabled bool) error {
	return tx.Model(&Ability{}).Where(clause.Eq{Column: clause.Column{Name: "tag"}, Value: tag}).Select("enabled").Update("enabled", enabled).Error
}

// updateAbilityByTagTx 在调用方的事务 tx 里，让标签 tag 下的能力行改挂到 newTag，与渠道的标签保持一致。
func updateAbilityByTagTx(tx *dbstore.Handle, tag string, newTag *string) error {
	ability := Ability{}
	if newTag != nil {
		ability.Tag = newTag
	}
	return tx.Model(&Ability{}).Where(clause.Eq{Column: clause.Column{Name: "tag"}, Value: tag}).Updates(ability).Error
}

var fixLock = sync.Mutex{}

// ErrAbilitiesNotRebuilt 表示 FixAbility 重建渠道能力时有渠道的能力没有写入成功：能力表与渠道
// 不一致，内存渠道缓存保持上一次构建的内容。
var ErrAbilitiesNotRebuilt = errors.New("channel abilities were not rebuilt for some channels")

// FixAbility 清空渠道能力表，按渠道表重建全部渠道能力，重建完成后刷新内存渠道缓存。
// 清空能力表或读取渠道失败时按错误返回。有渠道的能力没有重建成功时，能力表与渠道不一致：
// 按 ErrAbilitiesNotRebuilt 返回成功与失败的渠道数，不刷新内存渠道缓存；这些失败连同涉及的
// 渠道主键与原因记入系统错误日志。
func FixAbility() (int, int, error) {
	lock := fixLock.TryLock()
	if !lock {
		return 0, 0, errors.New("已经有一个修复任务在运行中，请稍后再试")
	}
	defer fixLock.Unlock()

	// truncate abilities table
	if err := dbstore.DB.Truncate(&Ability{}); err != nil {
		common.SysError(fmt.Sprintf("Truncate abilities failed: %s", err.Error()))
		return 0, 0, err
	}
	var channels []*Channel
	// Find all channels
	err := dbstore.DB.Model(&Channel{}).Find(&channels).Error
	if err != nil {
		return 0, 0, fmt.Errorf("failed to query channels: %w", err)
	}
	if len(channels) == 0 {
		return 0, 0, InitChannelCache()
	}
	successCount := 0
	failCount := 0
	for _, chunk := range lo.Chunk(channels, dbstore.MaxInListItems) {
		ids := lo.Map(chunk, func(c *Channel, _ int) int { return c.Id })
		// Delete all abilities of this channel
		err = dbstore.DB.Where("? IN ?", clause.Column{Name: "channel_id"}, ids).Delete(&Ability{}).Error
		if err != nil {
			common.SysError(fmt.Sprintf("Delete abilities of channels %v failed: %v", ids, err))
			failCount += len(chunk)
			continue
		}
		// Then add new abilities
		for _, channel := range chunk {
			err = channel.AddAbilities()
			if err != nil {
				common.SysError(fmt.Sprintf("Add abilities for channel %d failed: %v", channel.Id, err))
				failCount++
			} else {
				successCount++
			}
		}
	}
	if failCount > 0 {
		return successCount, failCount, fmt.Errorf("%w: %d of %d channels", ErrAbilitiesNotRebuilt, failCount, successCount+failCount)
	}
	return successCount, failCount, InitChannelCache()
}
