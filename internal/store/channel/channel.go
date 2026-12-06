package channelstore

import (
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/NookMux/NookMux/internal/common"
	"github.com/NookMux/NookMux/internal/domain/channel/constant"
	"github.com/NookMux/NookMux/internal/domain/shared"
	"github.com/NookMux/NookMux/internal/i18n"
	"github.com/NookMux/NookMux/internal/store/db"
	"github.com/NookMux/NookMux/pkg/jsonx"
	"github.com/samber/lo"
	"gorm.io/gorm/clause"
	"math/rand"
	"strings"
	"sync"
)

type Channel struct {
	Id   int `json:"id"`
	Type int `json:"type" gorm:"default:0"`
	// Key/Other/Models/OtherInfo/OtherSettings 显式 text：多 Key 拼接、上游模型
	// 列表与 JSON 配置均为可超长文本，跨库统一无长度上限的大文本语义；
	// 省略类型声明时 DM8 会按方言默认建成 VARCHAR(8188 CHAR)，超 8188 字符即
	// 写入失败。
	Key                string  `json:"key" gorm:"type:text"`
	OpenAIOrganization *string `json:"openai_organization"`
	TestModel          *string `json:"test_model"`
	Status             int     `json:"status" gorm:"default:1"`
	Name               string  `json:"name" gorm:"index"`
	Weight             *uint   `json:"weight" gorm:"default:0"`
	CreatedTime        int64   `json:"created_time" gorm:"bigint"`
	TestTime           int64   `json:"test_time" gorm:"bigint"`
	ResponseTime       int     `json:"response_time"` // in milliseconds
	BaseURL            *string `json:"base_url" gorm:"column:base_url;default:''"`
	Other              string  `json:"other" gorm:"type:text"`
	Balance            float64 `json:"balance"` // in USD
	BalanceUpdatedTime int64   `json:"balance_updated_time" gorm:"bigint"`
	Models             string  `json:"models" gorm:"type:text"`
	Group              string  `json:"group" gorm:"type:varchar(64);default:'default'"`
	UsedQuota          int64   `json:"used_quota" gorm:"bigint;default:0"`
	ModelMapping       *string `json:"model_mapping" gorm:"type:text"`
	//MaxInputTokens     *int    `json:"max_input_tokens" gorm:"default:0"`
	StatusCodeMapping *string `json:"status_code_mapping" gorm:"type:varchar(1024);default:''"`
	Priority          *int64  `json:"priority" gorm:"bigint;default:0"`
	AutoBan           *int    `json:"auto_ban" gorm:"default:1"`
	OtherInfo         string  `json:"other_info" gorm:"type:text"`
	Tag               *string `json:"tag" gorm:"index"`
	Setting           *string `json:"setting" gorm:"type:text"` // 渠道额外设置
	ParamOverride     *string `json:"param_override" gorm:"type:text"`
	HeaderOverride    *string `json:"header_override" gorm:"type:text"`
	Remark            *string `json:"remark" gorm:"type:varchar(255)" validate:"max=255"`
	// add after v0.8.5
	ChannelInfo ChannelInfo `json:"channel_info" gorm:"type:json"`

	OtherSettings string `json:"settings" gorm:"column:settings;type:text"` // 其他设置，存储azure版本等不需要检索的信息，详见dto.ChannelOtherSettings

	// cache info
	Keys []string `json:"-" gorm:"-"`
}

type ChannelInfo struct {
	IsMultiKey             bool                  `json:"is_multi_key"`                        // 是否多Key模式
	MultiKeySize           int                   `json:"multi_key_size"`                      // 多Key模式下的Key数量
	MultiKeyStatusList     map[int]int           `json:"multi_key_status_list"`               // key状态列表，key index -> status
	MultiKeyDisabledReason map[int]string        `json:"multi_key_disabled_reason,omitempty"` // key禁用原因列表，key index -> reason
	MultiKeyDisabledTime   map[int]int64         `json:"multi_key_disabled_time,omitempty"`   // key禁用时间列表，key index -> time
	MultiKeyPollingIndex   int                   `json:"multi_key_polling_index"`             // 多Key模式下轮询的key索引
	MultiKeyMode           constant.MultiKeyMode `json:"multi_key_mode"`
	IsPlan                 bool                  `json:"is_plan"`   // 是否为套餐渠道
	PlanName               string                `json:"plan_name"` // 套餐标识名称，对应 ChannelSpecialBases 的 key
}

func NormalizeChannelGroupFilter(group string) string {
	group = strings.TrimSpace(group)
	if group == "" || strings.EqualFold(group, "all") || strings.EqualFold(group, "null") {
		return ""
	}
	return group
}

// channelGroupFilter 返回「渠道的分组列表包含 group」的条件：给逗号分隔的分组列表两端补上逗号后，
// 按字面匹配「,group,」。group 经 dbstore.EscapeLike 转义，语句带 ESCAPE '!'。
func channelGroupFilter(group string) clause.Expression {
	return dbstore.Expr("CONCAT(',', ?, ',') LIKE ? ESCAPE '!'",
		clause.Column{Name: "group"}, "%,"+dbstore.EscapeLike(group)+",%")
}

// applyChannelGroupFilter 给渠道查询加上分组过滤：只保留分组列表包含 group 的渠道。group 为空、all
// 或 null 表示不限分组。
func applyChannelGroupFilter(query *dbstore.Handle, group string) *dbstore.Handle {
	group = NormalizeChannelGroupFilter(group)
	if group == "" {
		return query
	}
	return query.Where(channelGroupFilter(group))
}

// Value implements driver.Valuer interface.
// PostgreSQL 的 json/jsonb 列在 pgx 驱动下对 []byte 参数支持不稳定，
// 返回 string 形式的 JSON 能同时兼容 SQLite/MySQL/PostgreSQL。
func (c ChannelInfo) Value() (driver.Value, error) {
	bytes, err := jsonx.Marshal(&c)
	if err != nil {
		return nil, err
	}
	return string(bytes), nil
}

// Scan implements sql.Scanner interface.
// 兼容 nil、string、[]byte，以及空值（恢复为零值 ChannelInfo），
// 避免旧数据/NULL/空字符串导致 Scan 失败。
func (c *ChannelInfo) Scan(value interface{}) error {
	if value == nil {
		*c = ChannelInfo{}
		return nil
	}
	var raw []byte
	switch v := value.(type) {
	case []byte:
		raw = v
	case string:
		raw = []byte(v)
	default:
		return fmt.Errorf("failed to scan ChannelInfo: unsupported type %T", value)
	}
	if len(strings.TrimSpace(string(raw))) == 0 {
		*c = ChannelInfo{}
		return nil
	}
	return jsonx.Unmarshal(raw, c)
}

func (channel *Channel) GetKeys() []string {
	if channel.Key == "" {
		return []string{}
	}
	if len(channel.Keys) > 0 {
		return channel.Keys
	}
	trimmed := strings.TrimSpace(channel.Key)
	// If the key starts with '[', try to parse it as a JSON array (e.g., for Vertex AI scenarios)
	if strings.HasPrefix(trimmed, "[") {
		var arr []json.RawMessage
		if err := jsonx.Unmarshal([]byte(trimmed), &arr); err == nil {
			res := make([]string, len(arr))
			for i, v := range arr {
				res[i] = string(v)
			}
			return res
		}
	}
	// Otherwise, fall back to splitting by newline
	keys := strings.Split(strings.Trim(channel.Key, "\n"), "\n")
	return keys
}

// DetectPlan 检测渠道的 BaseURL 是否为内置套餐地址，并更新 ChannelInfo
func (channel *Channel) DetectPlan() {
	baseURL := ""
	if channel.BaseURL != nil {
		baseURL = strings.TrimSpace(*channel.BaseURL)
	}
	planName, isPlan := constant.IsChannelPlan(baseURL)
	channel.ChannelInfo.IsPlan = isPlan
	channel.ChannelInfo.PlanName = planName
}

func (channel *Channel) GetNextEnabledKey() (string, int, *shared.NookMuxError) {
	// If not in multi-key mode, return the original key string directly.
	if !channel.ChannelInfo.IsMultiKey {
		return channel.Key, 0, nil
	}

	// Obtain all keys (split by \n)
	keys := channel.GetKeys()
	if len(keys) == 0 {
		// No keys available, return error, should disable the channel
		return "", 0, shared.NewError(errors.New("no keys available"), shared.ErrorCodeChannelNoAvailableKey)
	}

	lock := GetChannelPollingLock(channel.Id)
	lock.Lock()
	defer lock.Unlock()

	statusList := channel.ChannelInfo.MultiKeyStatusList
	// helper to get key status, default to enabled when missing
	getStatus := func(idx int) int {
		if statusList == nil {
			return common.ChannelStatusEnabled
		}
		if status, ok := statusList[idx]; ok {
			return status
		}
		return common.ChannelStatusEnabled
	}

	// Collect indexes of enabled keys
	enabledIdx := make([]int, 0, len(keys))
	for i := range keys {
		if getStatus(i) == common.ChannelStatusEnabled {
			enabledIdx = append(enabledIdx, i)
		}
	}
	// If no specific status list or none enabled, return an explicit error so caller can
	// properly handle a channel with no available keys (e.g. mark channel disabled).
	// Returning the first key here caused requests to keep using an already-disabled key.
	if len(enabledIdx) == 0 {
		return "", 0, shared.NewError(errors.New("no enabled keys"), shared.ErrorCodeChannelNoAvailableKey)
	}

	switch channel.ChannelInfo.MultiKeyMode {
	case constant.MultiKeyModeRandom:
		// Randomly pick one enabled key
		selectedIdx := enabledIdx[rand.Intn(len(enabledIdx))]
		return keys[selectedIdx], selectedIdx, nil
	case constant.MultiKeyModePolling:
		// Use channel-specific lock to ensure thread-safe polling

		channelInfo, err := CacheGetChannelInfo(channel.Id)
		if err != nil {
			return "", 0, shared.NewError(err, shared.ErrorCodeGetChannelFailed, shared.ErrOptionWithSkipRetry())
		}
		//println("before polling index:", channel.ChannelInfo.MultiKeyPollingIndex)
		defer func() {
			if common.DebugEnabled {
				println(fmt.Sprintf("channel %d polling index: %d", channel.Id, channel.ChannelInfo.MultiKeyPollingIndex))
			}
			if !common.MemoryCacheEnabled {
				if err := channel.SaveChannelInfo(); err != nil {
					common.SysError(fmt.Sprintf("failed to save channel info: channel_id=%d, error=%v", channel.Id, err))
				}
			}
			// 内存缓存开启时由缓存侧统一失效，无需落库。
		}()
		// Start from the saved polling index and look for the next enabled key
		start := channelInfo.MultiKeyPollingIndex
		if start < 0 || start >= len(keys) {
			start = 0
		}
		for i := 0; i < len(keys); i++ {
			idx := (start + i) % len(keys)
			if getStatus(idx) == common.ChannelStatusEnabled {
				// update polling index for next call (point to the next position)
				channel.ChannelInfo.MultiKeyPollingIndex = (idx + 1) % len(keys)
				return keys[idx], idx, nil
			}
		}
		// Fallback – should not happen, but return first enabled key
		return keys[enabledIdx[0]], enabledIdx[0], nil
	default:
		// Unknown mode, default to first enabled key (or original key string)
		return keys[enabledIdx[0]], enabledIdx[0], nil
	}
}

func (channel *Channel) SaveChannelInfo() error {
	return dbstore.DB.Model(channel).Update("channel_info", channel.ChannelInfo).Error
}

func (channel *Channel) GetModels() []string {
	if channel.Models == "" {
		return []string{}
	}
	return strings.Split(strings.Trim(channel.Models, ","), ",")
}

func (channel *Channel) GetGroups() []string {
	if channel.Group == "" {
		return []string{}
	}
	groups := strings.Split(strings.Trim(channel.Group, ","), ",")
	for i, group := range groups {
		groups[i] = strings.TrimSpace(group)
	}
	return groups
}

func (channel *Channel) GetOtherInfo() map[string]interface{} {
	otherInfo := make(map[string]interface{})
	if channel.OtherInfo != "" {
		err := jsonx.Unmarshal([]byte(channel.OtherInfo), &otherInfo)
		if err != nil {
			common.SysError(fmt.Sprintf("failed to unmarshal other info: channel_id=%d, tag=%s, name=%s, error=%v", channel.Id, channel.GetTag(), channel.Name, err))
		}
	}
	return otherInfo
}

func (channel *Channel) SetOtherInfo(otherInfo map[string]interface{}) {
	otherInfoBytes, err := jsonx.Marshal(otherInfo)
	if err != nil {
		common.SysError(fmt.Sprintf("failed to marshal other info: channel_id=%d, tag=%s, name=%s, error=%v", channel.Id, channel.GetTag(), channel.Name, err))
		return
	}
	channel.OtherInfo = string(otherInfoBytes)
}

func (channel *Channel) GetTag() string {
	if channel.Tag == nil {
		return ""
	}
	return *channel.Tag
}

func (channel *Channel) SetTag(tag string) {
	channel.Tag = &tag
}

func (channel *Channel) GetAutoBan() bool {
	if channel.AutoBan == nil {
		return false
	}
	return *channel.AutoBan == 1
}

// saveStatusState 仅持久化状态流转拥有的列（status/other_info，多 Key 渠道
// 另含 channel_info），避免整行写回覆盖并发编辑的凭据、配置或轮询游标。
func (channel *Channel) saveStatusState(tx *dbstore.Handle) error {
	if channel.Id == 0 {
		return errors.New("channel ID is 0")
	}
	updates := map[string]interface{}{
		"status":     channel.Status,
		"other_info": channel.OtherInfo,
	}
	if channel.ChannelInfo.IsMultiKey {
		updates["channel_info"] = channel.ChannelInfo
	}
	return tx.Model(&Channel{}).Where(clause.Eq{Column: clause.Column{Name: "id"}, Value: channel.Id}).Updates(updates).Error
}

func GetAllChannels(startIdx int, num int, selectAll bool, idSort bool) ([]*Channel, error) {
	var channels []*Channel
	var err error
	if selectAll {
		err = channelListOrder(dbstore.DB, idSort).Find(&channels).Error
	} else {
		err = channelListOrder(dbstore.DB, idSort).Limit(num).Offset(startIdx).Omit("key").Find(&channels).Error
	}
	return channels, err
}

func GetChannelsByTag(tag string, idSort bool, selectAll bool) ([]*Channel, error) {
	return GetChannelsByTagWithGroup(tag, "", idSort, selectAll)
}

func GetChannelsByTagWithGroup(tag string, group string, idSort bool, selectAll bool) ([]*Channel, error) {
	var channels []*Channel
	// 标签聚合模式下固定按优先级、权重排序，忽略 idSort
	query := applyChannelGroupFilter(dbstore.DB.Where(clause.Eq{Column: clause.Column{Name: "tag"}, Value: tag}), group).
		Order(clause.OrderByColumn{Column: clause.Column{Name: "priority"}, Desc: true}).
		Order(clause.OrderByColumn{Column: clause.Column{Name: "weight"}, Desc: true})
	if !selectAll {
		query = query.Omit("key")
	}
	err := query.Find(&channels).Error
	return channels, err
}

// GetEnabledChannelByTypeInGroup 返回分组 group 下处于启用状态、类型为 channelType 的渠道里优先级
// 最高的一条，优先级相同时主键小的在前；没有这样的渠道时返回 dbstore.ErrNotFound。group 的口径见
// applyChannelGroupFilter。
func GetEnabledChannelByTypeInGroup(channelType int, group string) (*Channel, error) {
	var channel Channel
	err := applyChannelGroupFilter(
		dbstore.DB.Model(&Channel{}).Where(clause.Eq{Column: clause.Column{Name: "type"}, Value: channelType}).Where(clause.Eq{Column: clause.Column{Name: "status"}, Value: common.ChannelStatusEnabled}),
		group,
	).Order(clause.OrderByColumn{Column: clause.Column{Name: "priority"}, Desc: true}).
		Order(clause.OrderByColumn{Column: clause.Column{Name: "id"}}).
		First(&channel).Error
	if err != nil {
		return nil, err
	}
	return &channel, nil
}

// searchChannelsDefaultLimit / searchChannelsMaxLimit 限定渠道搜索的单页加载量：
// 搜索结果历史上无 LIMIT 全量加载，渠道量大时放大内存/CPU 消耗。
const (
	searchChannelsDefaultLimit = 100
	searchChannelsMaxLimit     = 500
)

// normalizeSearchChannelsLimit 规范化 limit：<=0 取默认上限，>上限截断防滥用。
func normalizeSearchChannelsLimit(limit int) int {
	if limit <= 0 {
		return searchChannelsDefaultLimit
	}
	if limit > searchChannelsMaxLimit {
		return searchChannelsMaxLimit
	}
	return limit
}

// NormalizeChannelSearchLimit 供 controller 在计算分页 offset 前统一 page_size，
// 与 SQL LIMIT 使用同一有效值，避免 page_size 超上限时因两者不一致丢数据。
func NormalizeChannelSearchLimit(pageSize int) int {
	return normalizeSearchChannelsLimit(pageSize)
}

// channelKeywordCondition 返回渠道搜索的关键字条件：主键、名称、密钥或基础地址命中 keyword，并且
// 模型列表包含 model。名称、基础地址与模型列表按字面子串匹配。
func channelKeywordCondition(keyword string, model string) clause.Expression {
	return clause.And(
		clause.Or(
			clause.Eq{Column: "id", Value: common.String2Int(keyword)},
			dbstore.Contains(clause.Column{Name: "name"}, keyword),
			clause.Eq{Column: clause.Column{Name: "key"}, Value: keyword},
			dbstore.Contains(clause.Column{Name: "base_url"}, keyword),
		),
		dbstore.Contains(clause.Column{Name: "models"}, model),
	)
}

// buildSearchChannelsQuery 构造渠道搜索的基础查询（keyword/group/model/id/name/tag
// 条件），供分页查询、标签查询与 total/type_counts 聚合查询复用。
func buildSearchChannelsQuery(keyword string, group string, model string, idFilter int, nameFilter string, tagFilter string) *dbstore.Handle {
	baseQuery := applyChannelGroupFilter(dbstore.DB.Model(&Channel{}).Omit("key").Where(channelKeywordCondition(keyword, model)), group)

	// 独立过滤条件（AND 叠加），支持字段级服务端过滤
	if idFilter > 0 {
		baseQuery = baseQuery.Where(clause.Eq{Column: clause.PrimaryColumn, Value: idFilter})
	}
	if nameFilter != "" {
		baseQuery = baseQuery.Where(dbstore.Contains(clause.Column{Name: "name"}, nameFilter))
	}
	if tagFilter != "" {
		baseQuery = baseQuery.Where(dbstore.Contains(clause.Column{Name: "tag"}, tagFilter))
	}
	return baseQuery
}

// channelListOrder 给渠道查询加上排序：idSort 为真时按主键倒序，否则按名称（不分大小写）升序、主键升序。
func channelListOrder(query *dbstore.Handle, idSort bool) *dbstore.Handle {
	if idSort {
		return query.Order(clause.OrderByColumn{Column: clause.Column{Name: "id"}, Desc: true})
	}
	return query.Clauses(clause.OrderBy{
		Expression: dbstore.Expr("LOWER(?) ASC, ? ASC", clause.Column{Name: "name"}, clause.Column{Name: "id"}),
	})
}

func SearchChannels(keyword string, group string, model string, idSort bool, idFilter int, nameFilter string, tagFilter string, offset int, limit int) ([]*Channel, error) {
	var channels []*Channel

	// 执行查询（SQL 层分页，避免全量加载）
	err := channelListOrder(buildSearchChannelsQuery(keyword, group, model, idFilter, nameFilter, tagFilter), idSort).
		Offset(offset).
		Limit(normalizeSearchChannelsLimit(limit)).
		Find(&channels).Error
	if err != nil {
		return nil, err
	}
	return channels, nil
}

// SearchChannelsWithMeta 在 SearchChannels 的分页查询之外，一并返回跨页聚合：
// total 为满足 where 条件的记录总数，typeCounts 为按 type 分组的计数。
//
// statusFilter 语义与控制器历史内存过滤保持一致，直接下推到 SQL：
//   - 传入 common.ChannelStatusEnabled（1）→ 只统计 enabled；
//   - 传入 0 → 只统计非 enabled（status != 1）；
//   - 传入 -1 → 不过滤。
//
// typeFilter 只作用于 items 与 total，不参与 typeCounts 聚合（与原实现
// "status 过滤后、type 过滤前统计 type_counts" 的语义一致）。
func SearchChannelsWithMeta(keyword string, group string, model string, idSort bool, idFilter int, nameFilter, tagFilter string, statusFilter int, typeFilter int, offset int, limit int) ([]*Channel, int64, map[int64]int64, error) {
	applyStatusFilter := func(query *dbstore.Handle) *dbstore.Handle {
		if statusFilter == common.ChannelStatusEnabled {
			return query.Where(clause.Eq{Column: clause.Column{Name: "status"}, Value: common.ChannelStatusEnabled})
		}
		if statusFilter == 0 {
			return query.Where("? != ?", clause.Column{Name: "status"}, common.ChannelStatusEnabled)
		}
		return query
	}

	// type_counts：where（keyword/group/id/name/tag + status）聚合，不带 type 条件
	typeCounts, err := countChannelsByType(applyStatusFilter(buildSearchChannelsQuery(keyword, group, model, idFilter, nameFilter, tagFilter)))
	if err != nil {
		return nil, 0, nil, err
	}

	// total：where + status + type
	var total int64
	countQuery := applyStatusFilter(buildSearchChannelsQuery(keyword, group, model, idFilter, nameFilter, tagFilter))
	if typeFilter >= 0 {
		countQuery = countQuery.Where(clause.Eq{Column: clause.Column{Name: "type"}, Value: typeFilter})
	}
	if err := countQuery.Count(&total).Error; err != nil {
		return nil, 0, nil, err
	}

	// items：where + status + type + 分页
	itemsQuery := applyStatusFilter(buildSearchChannelsQuery(keyword, group, model, idFilter, nameFilter, tagFilter))
	if typeFilter >= 0 {
		itemsQuery = itemsQuery.Where(clause.Eq{Column: clause.Column{Name: "type"}, Value: typeFilter})
	}
	var channels []*Channel
	err = channelListOrder(itemsQuery, idSort).
		Offset(offset).
		Limit(normalizeSearchChannelsLimit(limit)).
		Find(&channels).Error
	if err != nil {
		return nil, 0, nil, err
	}
	return channels, total, typeCounts, nil
}

func GetChannelById(id int, selectAll bool) (*Channel, error) {
	return getChannelById(dbstore.DB, id, selectAll)
}

// getChannelById 在 handle 上读取渠道 id，selectAll 为 false 时不读取密钥列。
func getChannelById(handle *dbstore.Handle, id int, selectAll bool) (*Channel, error) {
	channel := &Channel{Id: id}
	var err error
	if selectAll {
		err = handle.Where(clause.Eq{Column: clause.PrimaryColumn, Value: id}).First(channel).Error
	} else {
		err = handle.Omit("key").Where(clause.Eq{Column: clause.PrimaryColumn, Value: id}).First(channel).Error
	}
	if err != nil {
		return nil, err
	}
	return channel, nil
}

func BatchInsertChannels(channels []Channel) error {
	if len(channels) == 0 {
		return nil
	}
	return dbstore.DB.Transaction(func(tx *dbstore.Handle) error {
		if err := tx.InsertBatches(&channels); err != nil {
			return err
		}
		for i := range channels {
			if err := channels[i].addAbilitiesTx(tx); err != nil {
				return err
			}
		}
		return nil
	})
}

func BatchDeleteChannels(ids []int) error {
	if len(ids) == 0 {
		return nil
	}
	// 使用事务 分批删除channel表和abilities表
	return dbstore.DB.Transaction(func(tx *dbstore.Handle) error {
		for _, chunk := range lo.Chunk(ids, dbstore.MaxInListItems) {
			if err := tx.Where("? IN (?)", clause.Column{Name: "id"}, chunk).Delete(&Channel{}).Error; err != nil {
				return err
			}
			if err := tx.Where("? IN (?)", clause.Column{Name: "channel_id"}, chunk).Delete(&Ability{}).Error; err != nil {
				return err
			}
		}
		return nil
	})
}

func (channel *Channel) GetPriority() int64 {
	if channel.Priority == nil {
		return 0
	}
	return *channel.Priority
}

func (channel *Channel) GetWeight() int {
	if channel.Weight == nil {
		return 0
	}
	return int(*channel.Weight)
}

func (channel *Channel) GetBaseURL() string {
	if channel.BaseURL == nil {
		return ""
	}
	url := *channel.BaseURL
	if url == "" {
		url = constant.ChannelBaseURLs[channel.Type]
	}
	return url
}

func (channel *Channel) GetModelMapping() string {
	if channel.ModelMapping == nil {
		return ""
	}
	return *channel.ModelMapping
}

func (channel *Channel) GetStatusCodeMapping() string {
	if channel.StatusCodeMapping == nil {
		return ""
	}
	return *channel.StatusCodeMapping
}

// Insert 新建渠道并按它的模型与分组写入渠道能力。渠道行与能力行在同一事务里写入，任一步
// 失败都不落库。
func (channel *Channel) Insert() error {
	return dbstore.DB.Transaction(func(tx *dbstore.Handle) error {
		if err := tx.Create(channel).Error; err != nil {
			return err
		}
		return channel.addAbilitiesTx(tx)
	})
}

// Update 保存渠道的修改，并按落库后的模型、分组、状态、优先级、权重与标签重建渠道能力。
// 渠道行的更新、读回与能力的重建在同一事务里完成，任一步失败整体回滚；返回后 channel
// 是数据库里的完整渠道。
func (channel *Channel) Update() error {
	if channel.ChannelInfo.IsMultiKey {
		var keyStr string
		if channel.Key != "" {
			keyStr = channel.Key
		} else {
			// If key is not provided, read the existing key from the database
			if existing, err := GetChannelById(channel.Id, true); err == nil {
				keyStr = existing.Key
			}
		}
		// Parse the key list (supports newline separation or JSON array)
		keys := []string{}
		if keyStr != "" {
			trimmed := strings.TrimSpace(keyStr)
			if strings.HasPrefix(trimmed, "[") {
				var arr []json.RawMessage
				if err := jsonx.Unmarshal([]byte(trimmed), &arr); err == nil {
					keys = make([]string, len(arr))
					for i, v := range arr {
						keys[i] = string(v)
					}
				}
			}
			if len(keys) == 0 { // fallback to newline split
				keys = strings.Split(strings.Trim(keyStr, "\n"), "\n")
			}
		}
		channel.ChannelInfo.MultiKeySize = len(keys)
		// Clean up status data that exceeds the new key count to prevent index out of range
		if channel.ChannelInfo.MultiKeyStatusList != nil {
			for idx := range channel.ChannelInfo.MultiKeyStatusList {
				if idx >= channel.ChannelInfo.MultiKeySize {
					delete(channel.ChannelInfo.MultiKeyStatusList, idx)
				}
			}
		}
	}
	return dbstore.DB.Transaction(func(tx *dbstore.Handle) error {
		if err := tx.Model(channel).Updates(channel).Error; err != nil {
			return err
		}
		// 读回落库后的渠道：重建能力所依据的字段以数据库里的值为准
		if err := tx.Model(channel).Where(clause.Eq{Column: clause.PrimaryColumn, Value: channel.Id}).First(channel).Error; err != nil {
			return fmt.Errorf("failed to reload channel %d: %w", channel.Id, err)
		}
		return channel.updateAbilitiesTx(tx)
	})
}

func (channel *Channel) UpdateResponseTime(responseTime int64) {
	err := dbstore.DB.Model(channel).Select("response_time", "test_time").Updates(Channel{
		TestTime:     common.GetTimestamp(),
		ResponseTime: int(responseTime),
	}).Error
	if err != nil {
		common.SysError(fmt.Sprintf("failed to update response time: channel_id=%d, error=%v", channel.Id, err))
	}
}

func (channel *Channel) UpdateBalance(balance float64) {
	err := dbstore.DB.Model(channel).Select("balance_updated_time", "balance").Updates(Channel{
		BalanceUpdatedTime: common.GetTimestamp(),
		Balance:            balance,
	}).Error
	if err != nil {
		common.SysError(fmt.Sprintf("failed to update balance: channel_id=%d, error=%v", channel.Id, err))
	}
}

// Delete 删除渠道及其全部能力行。两步在同一事务里完成，任一步失败都保持原样。
func (channel *Channel) Delete() error {
	return dbstore.DB.Transaction(func(tx *dbstore.Handle) error {
		if err := tx.Delete(channel).Error; err != nil {
			return err
		}
		return channel.DeleteAbilities(tx)
	})
}

// channelStatusLock 串行化内存缓存开启时的渠道状态切换。
var channelStatusLock sync.Mutex

// channelPollingLocks stores locks for each channel.id to ensure thread-safe polling
var channelPollingLocks sync.Map

// GetChannelPollingLock returns or creates a mutex for the given channel ID
func GetChannelPollingLock(channelId int) *sync.Mutex {
	if lock, exists := channelPollingLocks.Load(channelId); exists {
		return lock.(*sync.Mutex)
	}
	// Create new lock for this channel
	newLock := &sync.Mutex{}
	actual, _ := channelPollingLocks.LoadOrStore(channelId, newLock)
	return actual.(*sync.Mutex)
}

func handlerMultiKeyUpdate(channel *Channel, usingKey string, status int, reason string) {
	keys := channel.GetKeys()
	if len(keys) == 0 {
		channel.Status = status
	} else {
		keyIndex := -1
		for i, key := range keys {
			if key == usingKey {
				keyIndex = i
				break
			}
		}
		if keyIndex < 0 {
			return
		}
		if channel.ChannelInfo.MultiKeyStatusList == nil {
			channel.ChannelInfo.MultiKeyStatusList = make(map[int]int)
		}
		if status == common.ChannelStatusEnabled {
			delete(channel.ChannelInfo.MultiKeyStatusList, keyIndex)
			if channel.ChannelInfo.MultiKeyDisabledReason != nil {
				delete(channel.ChannelInfo.MultiKeyDisabledReason, keyIndex)
			}
			if channel.ChannelInfo.MultiKeyDisabledTime != nil {
				delete(channel.ChannelInfo.MultiKeyDisabledTime, keyIndex)
			}
		} else {
			channel.ChannelInfo.MultiKeyStatusList[keyIndex] = status
			if channel.ChannelInfo.MultiKeyDisabledReason == nil {
				channel.ChannelInfo.MultiKeyDisabledReason = make(map[int]string)
			}
			if channel.ChannelInfo.MultiKeyDisabledTime == nil {
				channel.ChannelInfo.MultiKeyDisabledTime = make(map[int]int64)
			}
			channel.ChannelInfo.MultiKeyDisabledReason[keyIndex] = reason
			channel.ChannelInfo.MultiKeyDisabledTime[keyIndex] = common.GetTimestamp()
		}

		enabledKeys := 0
		for i := range keys {
			if channel.ChannelInfo.MultiKeyStatusList[i] == common.ChannelStatusEnabled || channel.ChannelInfo.MultiKeyStatusList[i] == 0 {
				enabledKeys++
			}
		}
		if enabledKeys == 0 {
			channel.Status = common.ChannelStatusAutoDisabled
			info := channel.GetOtherInfo()
			info["status_reason"] = "All keys are disabled"
			info["status_time"] = common.GetTimestamp()
			channel.SetOtherInfo(info)
		} else if status == common.ChannelStatusEnabled {
			channel.Status = common.ChannelStatusEnabled
		}
	}
}

// UpdateChannelStatus 把渠道 channelId 切换到 status，多 Key 渠道只切换 usingKey 这一个 Key 的
// 状态。渠道行与渠道能力的启用状态在一个事务里写入，任一步失败整体回滚；事务提交之后才把
// 新状态同步进内存缓存，err 非 nil 时数据库与内存缓存都保持调用前的状态。
//
// updated 为 true 表示这次调用写入了状态变化；渠道本来就处于目标状态时为 false，没有写入。
func UpdateChannelStatus(channelId int, usingKey string, status int, reason string) (updated bool, err error) {
	if common.MemoryCacheEnabled {
		channelStatusLock.Lock()
		defer channelStatusLock.Unlock()
	}

	updated, err = persistChannelStatus(channelId, usingKey, status, reason)
	if err != nil || !updated {
		return false, err
	}
	if common.MemoryCacheEnabled {
		syncChannelStatusCache(channelId, usingKey, status, reason)
	}
	return true, nil
}

// persistChannelStatus 在一个事务里把渠道 channelId 切换到 status，并让渠道能力的启用状态跟上
// 渠道状态。changed 为 false 表示渠道本来就处于目标状态，没有写入。
func persistChannelStatus(channelId int, usingKey string, status int, reason string) (changed bool, err error) {
	// 多 Key 的键状态与轮询游标（channel_info）共享同一份 JSON，读取、变更、写入直到提交
	// 全程持有与读侧相同的按渠道锁，两个写者不可能互相覆盖。
	pollingLock := GetChannelPollingLock(channelId)
	pollingLock.Lock()
	defer pollingLock.Unlock()

	// saved 为真表示事务里的语句全部成功、回调已经返回：此后出错的只能是提交。
	saved := false
	err = dbstore.DB.Transaction(func(tx *dbstore.Handle) error {
		var err error
		changed, err = switchChannelStatusTx(tx, channelId, usingKey, status, reason)
		if err != nil {
			return err
		}
		saved = true
		return nil
	})
	if err != nil && saved {
		return false, fmt.Errorf("failed to commit status of channel %d: %w", channelId, err)
	}
	return changed, err
}

// switchChannelStatusTx 在事务 tx 里把渠道 channelId 切换到 status，并让渠道能力的启用状态跟上渠道
// 状态。changed 为 false 表示渠道本来就处于目标状态，没有写入。
func switchChannelStatusTx(tx *dbstore.Handle, channelId int, usingKey string, status int, reason string) (changed bool, err error) {
	channel, err := getChannelById(tx, channelId, true)
	if err != nil {
		return false, fmt.Errorf("failed to load channel %d: %w", channelId, err)
	}
	if channel.Status == status {
		return false, nil
	}

	statusChanged := false
	if channel.ChannelInfo.IsMultiKey {
		beforeStatus := channel.Status
		handlerMultiKeyUpdate(channel, usingKey, status, reason)
		statusChanged = beforeStatus != channel.Status
	} else {
		info := channel.GetOtherInfo()
		info["status_reason"] = reason
		info["status_time"] = common.GetTimestamp()
		channel.SetOtherInfo(info)
		channel.Status = status
		statusChanged = true
	}
	if err := channel.saveStatusState(tx); err != nil {
		return false, fmt.Errorf("failed to save status of channel %d: %w", channelId, err)
	}
	if statusChanged {
		if err := updateAbilityStatusTx(tx, channelId, channel.Status == common.ChannelStatusEnabled); err != nil {
			return false, fmt.Errorf("failed to update abilities of channel %d: %w", channelId, err)
		}
	}
	return true, nil
}

// syncChannelStatusCache 把已经提交到数据库的状态变化同步进内存缓存：多 Key 渠道更新缓存里
// 各个 Key 的状态；渠道状态变了，再把渠道加进或移出各分组、模型的可用渠道列表。缓存里没有
// 这个渠道时没有可同步的条目，下一次缓存重建读到的是已提交的状态。
func syncChannelStatusCache(channelId int, usingKey string, status int, reason string) {
	cached, found := cachedChannel(channelId)
	if !found {
		return
	}
	if !cached.ChannelInfo.IsMultiKey {
		CacheUpdateChannelStatus(channelId, status)
		return
	}

	pollingLock := GetChannelPollingLock(channelId)
	pollingLock.Lock()
	beforeStatus := cached.Status
	handlerMultiKeyUpdate(cached, usingKey, status, reason)
	pollingLock.Unlock()
	if beforeStatus != cached.Status {
		CacheUpdateChannelStatus(channelId, cached.Status)
	}
}

// setChannelsStatusByTag 把标签 tag 下的全部渠道切换到 status，渠道行与能力行的启用状态在同一
// 事务里写入，任一步失败整体回滚。
func setChannelsStatusByTag(tag string, status int) error {
	return dbstore.DB.Transaction(func(tx *dbstore.Handle) error {
		if err := tx.Model(&Channel{}).Where(clause.Eq{Column: clause.Column{Name: "tag"}, Value: tag}).Update("status", status).Error; err != nil {
			return err
		}
		return updateAbilityStatusByTagTx(tx, tag, status == common.ChannelStatusEnabled)
	})
}

// EnableChannelByTag 启用标签 tag 下的全部渠道。
func EnableChannelByTag(tag string) error {
	return setChannelsStatusByTag(tag, common.ChannelStatusEnabled)
}

// DisableChannelByTag 手动停用标签 tag 下的全部渠道。
func DisableChannelByTag(tag string) error {
	return setChannelsStatusByTag(tag, common.ChannelStatusManuallyDisabled)
}

// EditChannelByTag 按标签批量编辑渠道，模型或分组变更时按新值重建这些渠道的能力。渠道行的
// 更新、读回与能力的重建在同一事务里完成，任一步失败整体回滚。
func EditChannelByTag(tag string, newTag *string, modelMapping *string, models *string, group *string, paramOverride *string, headerOverride *string) error {
	updateData := Channel{}
	shouldReCreateAbilities := false
	// 如果 newTag 不为空且不等于 tag，则更新 tag
	if newTag != nil && *newTag != tag {
		updateData.Tag = newTag
	}
	if modelMapping != nil && *modelMapping != "" {
		updateData.ModelMapping = modelMapping
	}
	if models != nil && *models != "" {
		shouldReCreateAbilities = true
		updateData.Models = *models
	}
	if group != nil && *group != "" {
		shouldReCreateAbilities = true
		updateData.Group = *group
	}
	if paramOverride != nil {
		updateData.ParamOverride = paramOverride
	}
	if headerOverride != nil {
		updateData.HeaderOverride = headerOverride
	}

	return dbstore.DB.Transaction(func(tx *dbstore.Handle) error {
		// 先取标签下的渠道主键：之后的更新与能力重建都只作用于这一批渠道
		var channelIds []int
		if err := tx.Model(&Channel{}).Where(clause.Eq{Column: clause.Column{Name: "tag"}, Value: tag}).Pluck("id", &channelIds).Error; err != nil {
			return fmt.Errorf("failed to load channels of tag %s: %w", tag, err)
		}
		for _, channelId := range channelIds {
			if err := tx.Model(&Channel{}).Where(clause.Eq{Column: clause.Column{Name: "id"}, Value: channelId}).Updates(updateData).Error; err != nil {
				return fmt.Errorf("failed to update channel %d of tag %s: %w", channelId, tag, err)
			}
			if !shouldReCreateAbilities {
				continue
			}
			// 渠道在事务内读回：拿到的是本事务刚写入的模型与分组，据此重建能力
			channel, err := getChannelById(tx, channelId, false)
			if err != nil {
				return fmt.Errorf("failed to reload channel %d of tag %s: %w", channelId, tag, err)
			}
			if err := channel.updateAbilitiesTx(tx); err != nil {
				return fmt.Errorf("failed to rebuild abilities of channel %d: %w", channelId, err)
			}
		}
		if !shouldReCreateAbilities {
			// 模型与分组不变，能力行只跟随渠道改标签
			if err := updateAbilityByTagTx(tx, tag, newTag); err != nil {
				return fmt.Errorf("failed to retag abilities of tag %s: %w", tag, err)
			}
		}
		return nil
	})
}

func UpdateChannelUsedQuota(id int, quota int) {
	if common.BatchUpdateEnabled {
		dbstore.AddNewRecord(dbstore.BatchUpdateTypeChannelUsedQuota, id, quota)
		return
	}
	updateChannelUsedQuota(id, quota)
}

func updateChannelUsedQuota(id int, quota int) {
	err := dbstore.DB.Model(&Channel{}).Where(clause.Eq{Column: clause.Column{Name: "id"}, Value: id}).Update("used_quota", dbstore.Expr("? + ?", clause.Column{Name: "used_quota"}, quota)).Error
	if err != nil {
		common.SysError(fmt.Sprintf("failed to update channel used quota: channel_id=%d, delta_quota=%d, error=%v", id, quota, err))
	}
}

// deleteChannelsWhere 删除满足 condition 的渠道及其全部能力行，返回删除的渠道数。待删除的渠道行
// 在事务里先行锁定，删除期间它们的启用状态不会被并发改动；能力行与渠道行在同一事务里删除，任一步
// 失败整体回滚，返回的渠道数为 0。
func deleteChannelsWhere(condition clause.Expression) (int64, error) {
	var deleted int64
	err := dbstore.DB.Transaction(func(tx *dbstore.Handle) error {
		var ids []int
		if err := tx.Model(&Channel{}).Clauses(clause.Locking{Strength: "UPDATE"}).Where(condition).Pluck("id", &ids).Error; err != nil {
			return fmt.Errorf("failed to load channels to delete: %w", err)
		}
		for _, chunk := range lo.Chunk(ids, dbstore.MaxInListItems) {
			if err := tx.Where("? IN (?)", clause.Column{Name: "channel_id"}, chunk).Delete(&Ability{}).Error; err != nil {
				return fmt.Errorf("failed to delete abilities of channels %v: %w", chunk, err)
			}
			result := tx.Where("? IN (?)", clause.Column{Name: "id"}, chunk).Delete(&Channel{})
			if result.Error != nil {
				return fmt.Errorf("failed to delete channels %v: %w", chunk, result.Error)
			}
			deleted += result.RowsAffected
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return deleted, nil
}

// DeleteDisabledChannel 删除全部已停用的渠道（自动禁用与手动停用）及其能力行，返回删除的渠道数。
func DeleteDisabledChannel() (int64, error) {
	return deleteChannelsWhere(clause.Or(
		clause.Eq{Column: "status", Value: common.ChannelStatusAutoDisabled},
		clause.Eq{Column: "status", Value: common.ChannelStatusManuallyDisabled},
	))
}

// channelListQuery 返回渠道列表的基础查询，只保留满足过滤条件的渠道：group 的口径见
// applyChannelGroupFilter；statusFilter 为 common.ChannelStatusEnabled 时只要启用的渠道，为 0 时只要
// 未启用的，其余取值不限；typeFilter 非负时只要该类型的渠道，负数不限。
func channelListQuery(group string, statusFilter int, typeFilter int) *dbstore.Handle {
	query := applyChannelGroupFilter(dbstore.DB.Model(&Channel{}), group)
	if statusFilter == common.ChannelStatusEnabled {
		query = query.Where(clause.Eq{Column: clause.Column{Name: "status"}, Value: common.ChannelStatusEnabled})
	} else if statusFilter == 0 {
		query = query.Where("? != ?", clause.Column{Name: "status"}, common.ChannelStatusEnabled)
	}
	if typeFilter >= 0 {
		query = query.Where(clause.Eq{Column: clause.Column{Name: "type"}, Value: typeFilter})
	}
	return query
}

// ListChannelTags 返回渠道列表的一页标签：标签去重、空标签不计，先按标签名的小写形式升序，小写形式
// 相同的标签再按标签名升序，先后取决于所在数据库的排序规则。只有大小写不同的标签之间顺序因此固定，
// 翻页时每个标签只出现在一页里。跳过 offset 个、至多 limit 个。过滤条件的口径见 channelListQuery。
func ListChannelTags(group string, statusFilter int, typeFilter int, offset int, limit int) ([]*string, error) {
	var tags []*string
	err := channelListQuery(group, statusFilter, typeFilter).
		Select("tag").
		Where("? IS NOT NULL AND ? != ''", clause.Column{Name: "tag"}, clause.Column{Name: "tag"}).
		Group("tag").
		Clauses(clause.OrderBy{
			Expression: dbstore.Expr("LOWER(?) ASC, ? ASC", clause.Column{Name: "tag"}, clause.Column{Name: "tag"}),
		}).
		Offset(offset).
		Limit(limit).
		Find(&tags).Error
	return tags, err
}

// GetPaginatedTags 返回全部渠道的标签页，不限分组、状态与类型，其余口径同 ListChannelTags。
func GetPaginatedTags(offset int, limit int) ([]*string, error) {
	return ListChannelTags("", -1, -1, offset, limit)
}

// ListChannelsByTag 返回标签 tag 下满足过滤条件的全部渠道，按优先级、权重降序，不读取密钥列。
// 过滤条件的口径见 channelListQuery。
func ListChannelsByTag(tag string, group string, statusFilter int, typeFilter int) ([]*Channel, error) {
	var channels []*Channel
	err := channelListQuery(group, statusFilter, typeFilter).
		Where(clause.Eq{Column: clause.Column{Name: "tag"}, Value: tag}).
		Order(clause.OrderByColumn{Column: clause.Column{Name: "priority"}, Desc: true}).Order(clause.OrderByColumn{Column: clause.Column{Name: "weight"}, Desc: true}).
		Omit("key").
		Find(&channels).Error
	return channels, err
}

func SearchTags(keyword string, group string, model string, idSort bool, idFilter int, nameFilter string, tagFilter string) ([]*string, error) {
	// 与 SearchChannels 使用同一组条件，取有标签的渠道
	subQuery := channelListOrder(buildSearchChannelsQuery(keyword, group, model, idFilter, nameFilter, tagFilter), idSort).
		Select("tag").
		Where("? != ''", clause.Column{Name: "tag"})

	var tags []*string
	err := dbstore.DB.Table("(?) AS ?", subQuery, clause.Table{Name: "sub"}).
		Select("DISTINCT ?", clause.Column{Name: "tag"}).
		Find(&tags).Error

	if err != nil {
		return nil, err
	}

	return tags, nil
}

func (channel *Channel) ValidateSettings() error {
	channelParams := &shared.ChannelSettings{}
	if channel.Setting != nil && *channel.Setting != "" {
		err := jsonx.Unmarshal([]byte(*channel.Setting), channelParams)
		if err != nil {
			return err
		}

		// 拒绝已移除的字段，避免旧客户端静默写入导致"配置存在但运行时不生效"
		var rawMap map[string]json.RawMessage
		if err := jsonx.Unmarshal([]byte(*channel.Setting), &rawMap); err == nil {
			if _, ok := rawMap["system_prompt"]; ok {
				return i18n.NewErrorWithFallback(`channel setting "system_prompt" 已移除，请删除该字段`, i18n.MsgChannelSettingFieldRemoved, map[string]any{"Scope": "setting", "Field": "system_prompt"})
			}
			if _, ok := rawMap["system_prompt_override"]; ok {
				return i18n.NewErrorWithFallback(`channel setting "system_prompt_override" 已移除，请删除该字段`, i18n.MsgChannelSettingFieldRemoved, map[string]any{"Scope": "setting", "Field": "system_prompt_override"})
			}
		}
	}

	if channel.OtherSettings != "" {
		otherSettings := &shared.ChannelOtherSettings{}
		if err := jsonx.UnmarshalJsonStr(channel.OtherSettings, otherSettings); err != nil {
			return err
		}
		if _, ok := otherSettings.ParseImageAutoConvertToURLMode(); !ok {
			return i18n.NewErrorWithFallback("invalid image_auto_convert_to_url_mode", i18n.MsgChannelSettingInvalidImageMode)
		}

		var rawMap map[string]json.RawMessage
		if err := jsonx.Unmarshal([]byte(channel.OtherSettings), &rawMap); err == nil {
			if _, ok := rawMap["image_auto_convert_to_url"]; ok {
				return i18n.NewErrorWithFallback(`channel other setting "image_auto_convert_to_url" 已移除，请删除该字段`, i18n.MsgChannelSettingFieldRemoved, map[string]any{"Scope": "other setting", "Field": "image_auto_convert_to_url"})
			}
			if rawMode, ok := rawMap["image_auto_convert_to_url_mode"]; ok {
				var mode string
				if err := jsonx.Unmarshal(rawMode, &mode); err != nil {
					return i18n.NewErrorWithFallback(`channel other setting "image_auto_convert_to_url_mode" 必须是字符串`, i18n.MsgChannelSettingFieldMustBeString, map[string]any{"Scope": "other setting", "Field": "image_auto_convert_to_url_mode"})
				}
				if strings.EqualFold(strings.TrimSpace(mode), "third_party_model") {
					return i18n.NewErrorWithFallback(`channel other setting "image_auto_convert_to_url_mode=third_party_model" 已移除，请改用 "mcp"`, i18n.MsgChannelSettingImageModeThirdPartyRemove, map[string]any{"Scope": "other setting"})
				}
			}
		}

		if otherSettings.OpenRouterRouting != nil {
			if channel.Type != constant.ChannelTypeOpenRouter {
				return i18n.NewErrorWithFallback(`channel other setting "openrouter_routing" 仅支持 OpenRouter 渠道`, i18n.MsgChannelSettingOpenRouterOnly, map[string]any{"Scope": "other setting", "Field": "openrouter_routing"})
			}
			if err := otherSettings.OpenRouterRouting.Validate(); err != nil {
				return err
			}
			// 拒绝 openrouter_routing 内的未知字段：拼写错误的配置若被静默
			// 丢弃，会出现"保存成功但运行时永不生效"的隐形失效。
			var routingRaw map[string]json.RawMessage
			if err := jsonx.Unmarshal(rawMap["openrouter_routing"], &routingRaw); err != nil {
				return i18n.NewErrorWithFallback(fmt.Sprintf(`channel other setting "openrouter_routing" 必须是对象: %v`, err), i18n.MsgChannelSettingMustBeJSONObject, map[string]any{"Scope": `other setting "openrouter_routing"`}).WithCause(err)
			}
			for key := range routingRaw {
				if !shared.KnownOpenRouterRoutingKeys[key] {
					return i18n.NewErrorWithFallback(fmt.Sprintf(`channel other setting "openrouter_routing.%s" 不是有效字段，请检查拼写`, key), i18n.MsgChannelSettingInvalidField, map[string]any{"Scope": "other setting", "Field": "openrouter_routing." + key})
				}
			}
			if sortRaw, ok := routingRaw["sort"]; ok {
				var sortRawMap map[string]json.RawMessage
				if err := jsonx.Unmarshal(sortRaw, &sortRawMap); err == nil {
					for key := range sortRawMap {
						if key != "by" && key != "partition" {
							return i18n.NewErrorWithFallback(fmt.Sprintf(`channel other setting "openrouter_routing.sort.%s" 不是有效字段，请检查拼写`, key), i18n.MsgChannelSettingInvalidField, map[string]any{"Scope": "other setting", "Field": "openrouter_routing.sort." + key})
						}
					}
				}
			}
		}
	}

	// 校验 param_override / header_override：非空时必须是合法 JSON，避免在数据库边界报 SQLSTATE 22P02
	if err := validateOptionalJSONField(channel.ParamOverride, "param_override"); err != nil {
		return err
	}
	if err := validateOptionalJSONField(channel.HeaderOverride, "header_override"); err != nil {
		return err
	}
	// 规整化：空白指针统一为 nil，避免把空字符串写入可能的 JSON 列
	channel.ParamOverride = normalizeOptionalJSONPointer(channel.ParamOverride)
	channel.HeaderOverride = normalizeOptionalJSONPointer(channel.HeaderOverride)
	channel.Setting = normalizeOptionalJSONPointer(channel.Setting)
	return nil
}

// validateOptionalJSONField 校验可选 JSON 字符串指针字段：nil 或空白视为未设置，非空必须是合法 JSON。
func validateOptionalJSONField(value *string, fieldName string) error {
	if value == nil {
		return nil
	}
	trimmed := strings.TrimSpace(*value)
	if trimmed == "" {
		return nil
	}
	var raw json.RawMessage
	if err := jsonx.Unmarshal([]byte(trimmed), &raw); err != nil {
		return i18n.NewErrorWithFallback(fmt.Sprintf("channel %s 必须是合法的 JSON：%v", fieldName, err), i18n.MsgChannelSettingMustBeJSON, map[string]any{"Scope": fieldName, "Error": err.Error()}).WithCause(err)
	}
	return nil
}

// normalizeOptionalJSONPointer 把空白/纯空白的指针字段归一化为 nil，
// 非空白则去除首尾空白，避免向数据库写入可能被解析为 JSON 的空字符串。
func normalizeOptionalJSONPointer(value *string) *string {
	if value == nil {
		return nil
	}
	trimmed := strings.TrimSpace(*value)
	if trimmed == "" {
		return nil
	}
	return &trimmed
}

func (channel *Channel) GetSetting() shared.ChannelSettings {
	setting := shared.ChannelSettings{}
	if channel.Setting != nil && *channel.Setting != "" {
		raw := []byte(*channel.Setting)
		err := jsonx.Unmarshal(raw, &setting)
		if err != nil {
			common.SysError(fmt.Sprintf("failed to unmarshal setting: channel_id=%d, error=%v", channel.Id, err))
			channel.Setting = nil // 清空设置以避免后续错误
			if err := dbstore.DB.Model(&Channel{}).Where(clause.Eq{Column: clause.Column{Name: "id"}, Value: channel.Id}).Update("setting", channel.Setting).Error; err != nil {
				common.SysError(fmt.Sprintf("failed to save reset setting: channel_id=%d, error=%v", channel.Id, err))
			}
			setting.PassThroughHeadersEnabled = true
			setting.OpenAIWireAPI = shared.OpenAIWireAPIBoth
			return setting
		}

		// Backward-compatible defaulting:
		// - Existing channels may have a JSON setting without "pass_through_headers_enabled".
		// - Default is enabled (true) unless explicitly set to false.
		var rawMap map[string]json.RawMessage
		if err := jsonx.Unmarshal(raw, &rawMap); err == nil {
			if _, ok := rawMap["pass_through_headers_enabled"]; !ok {
				setting.PassThroughHeadersEnabled = true
			}
			if _, ok := rawMap["openai_wire_api"]; !ok {
				setting.OpenAIWireAPI = shared.OpenAIWireAPIBoth
			}
		}
	} else {
		setting.PassThroughHeadersEnabled = true
		setting.OpenAIWireAPI = shared.OpenAIWireAPIBoth
	}
	return setting
}

func (channel *Channel) SetSetting(setting shared.ChannelSettings) {
	settingBytes, err := jsonx.Marshal(setting)
	if err != nil {
		common.SysError(fmt.Sprintf("failed to marshal setting: channel_id=%d, error=%v", channel.Id, err))
		return
	}
	channel.Setting = common.GetPointer[string](string(settingBytes))
}

func (channel *Channel) GetOtherSettings() shared.ChannelOtherSettings {
	setting := shared.ChannelOtherSettings{}
	if channel.OtherSettings != "" {
		err := jsonx.UnmarshalJsonStr(channel.OtherSettings, &setting)
		if err != nil {
			common.SysError(fmt.Sprintf("failed to unmarshal setting: channel_id=%d, error=%v", channel.Id, err))
			channel.OtherSettings = "{}" // 清空设置以避免后续错误
			if err := dbstore.DB.Model(&Channel{}).Where(clause.Eq{Column: clause.Column{Name: "id"}, Value: channel.Id}).Update("settings", channel.OtherSettings).Error; err != nil {
				common.SysError(fmt.Sprintf("failed to save reset other settings: channel_id=%d, error=%v", channel.Id, err))
			}
		}
	}
	return setting
}

func (channel *Channel) SetOtherSettings(setting shared.ChannelOtherSettings) {
	settingBytes, err := jsonx.Marshal(setting)
	if err != nil {
		common.SysError(fmt.Sprintf("failed to marshal setting: channel_id=%d, error=%v", channel.Id, err))
		return
	}
	channel.OtherSettings = string(settingBytes)
}

func (channel *Channel) GetParamOverride() map[string]interface{} {
	paramOverride := make(map[string]interface{})
	if channel.ParamOverride != nil && *channel.ParamOverride != "" {
		err := jsonx.Unmarshal([]byte(*channel.ParamOverride), &paramOverride)
		if err != nil {
			common.SysError(fmt.Sprintf("failed to unmarshal param override: channel_id=%d, error=%v", channel.Id, err))
		}
	}
	return paramOverride
}

func (channel *Channel) GetHeaderOverride() map[string]interface{} {
	headerOverride := make(map[string]interface{})
	if channel.HeaderOverride != nil && *channel.HeaderOverride != "" {
		err := jsonx.Unmarshal([]byte(*channel.HeaderOverride), &headerOverride)
		if err != nil {
			common.SysError(fmt.Sprintf("failed to unmarshal header override: channel_id=%d, error=%v", channel.Id, err))
		}
	}
	return headerOverride
}

func GetChannelsByIds(ids []int) ([]*Channel, error) {
	var channels []*Channel
	for _, chunk := range lo.Chunk(ids, dbstore.MaxInListItems) {
		// 每一段读进自己的切片：查询会把传入的切片重置成这一次的结果
		var loaded []*Channel
		if err := dbstore.DB.Where("? IN (?)", clause.Column{Name: "id"}, chunk).Find(&loaded).Error; err != nil {
			return nil, err
		}
		channels = append(channels, loaded...)
	}
	return channels, nil
}

// BatchSetChannelTag 把渠道 ids 的标签改为 tag（nil 表示清除标签），并让这些渠道的能力行跟随新
// 标签。渠道行的更新、读回与能力的重建在同一事务里完成，任一步失败整体回滚。
func BatchSetChannelTag(ids []int, tag *string) error {
	return dbstore.DB.Transaction(func(tx *dbstore.Handle) error {
		for _, chunk := range lo.Chunk(ids, dbstore.MaxInListItems) {
			if err := tx.Model(&Channel{}).Where("? IN (?)", clause.Column{Name: "id"}, chunk).Update("tag", tag).Error; err != nil {
				return err
			}
		}
		// 渠道在事务内读回：拿到的是本事务刚写入的标签，据此重建能力
		var channels []*Channel
		for _, chunk := range lo.Chunk(ids, dbstore.MaxInListItems) {
			// 每一段读进自己的切片：查询会把传入的切片重置成这一次的结果
			var loaded []*Channel
			if err := tx.Omit("key").Where("? IN (?)", clause.Column{Name: "id"}, chunk).Find(&loaded).Error; err != nil {
				return fmt.Errorf("failed to load channels %v: %w", ids, err)
			}
			channels = append(channels, loaded...)
		}
		for _, channel := range channels {
			if err := channel.updateAbilitiesTx(tx); err != nil {
				return fmt.Errorf("failed to rebuild abilities of channel %d: %w", channel.Id, err)
			}
		}
		return nil
	})
}

// CountAllChannels returns total channels in DB
func CountAllChannels() (int64, error) {
	var total int64
	err := dbstore.DB.Model(&Channel{}).Count(&total).Error
	return total, err
}

// CountAllTags returns number of non-empty distinct tags
func CountAllTags() (int64, error) {
	return CountChannelTags("", -1, -1)
}

// CountChannelTags 返回渠道列表里不同标签的个数，空标签不计。过滤条件的口径见 channelListQuery。
func CountChannelTags(group string, statusFilter int, typeFilter int) (int64, error) {
	var total int64
	err := channelListQuery(group, statusFilter, typeFilter).
		Where("? IS NOT NULL AND ? != ''", clause.Column{Name: "tag"}, clause.Column{Name: "tag"}).
		Distinct("tag").
		Count(&total).Error
	return total, err
}

// CountChannels 返回渠道列表里满足过滤条件的渠道总数。过滤条件的口径见 channelListQuery。
func CountChannels(group string, statusFilter int, typeFilter int) (int64, error) {
	var total int64
	err := channelListQuery(group, statusFilter, typeFilter).Count(&total).Error
	return total, err
}

// ListChannels 返回渠道列表的一页渠道：idSort 为真时按主键倒序，否则按名称（不分大小写）升序、主键
// 升序；跳过 offset 行、至多返回 limit 行，不读取密钥列。没有渠道时返回空切片。
// 过滤条件的口径见 channelListQuery。
func ListChannels(group string, statusFilter int, typeFilter int, offset int, limit int, idSort bool) ([]*Channel, error) {
	channels := make([]*Channel, 0)
	err := channelListOrder(channelListQuery(group, statusFilter, typeFilter), idSort).
		Limit(limit).
		Offset(offset).
		Omit("key").
		Find(&channels).Error
	return channels, err
}

// ChannelTypeCounts 返回渠道列表里各类型的渠道数。统计范围是分组与状态过滤之后的全部渠道，
// 不受类型过滤影响。
func ChannelTypeCounts(group string, statusFilter int) (map[int64]int64, error) {
	return countChannelsByType(channelListQuery(group, statusFilter, -1))
}

// typeCountResult 是按类型分组计数的一行。
type typeCountResult struct {
	Type  int64 `gorm:"column:type"`
	Count int64 `gorm:"column:count"`
}

// countChannelsByType 按 query 命中的渠道统计各类型的数量。
func countChannelsByType(query *dbstore.Handle) (map[int64]int64, error) {
	var results []typeCountResult
	if err := query.Select("?, count(*) as ?", clause.Column{Name: "type"}, clause.Column{Name: "count"}).Group("type").Find(&results).Error; err != nil {
		return nil, err
	}
	counts := make(map[int64]int64)
	for _, r := range results {
		counts[r.Type] = r.Count
	}
	return counts, nil
}

// Get channels of specified type with pagination
func GetChannelsByType(startIdx int, num int, idSort bool, channelType int) ([]*Channel, error) {
	var channels []*Channel
	err := channelListOrder(dbstore.DB.Where(clause.Eq{Column: clause.Column{Name: "type"}, Value: channelType}), idSort).Limit(num).Offset(startIdx).Omit("key").Find(&channels).Error
	return channels, err
}

// Count channels of specific type
func CountChannelsByType(channelType int) (int64, error) {
	var count int64
	err := dbstore.DB.Model(&Channel{}).Where(clause.Eq{Column: clause.Column{Name: "type"}, Value: channelType}).Count(&count).Error
	return count, err
}

// Return map[type]count for all channels
func CountChannelsGroupByType() (map[int64]int64, error) {
	type result struct {
		Type  int64 `gorm:"column:type"`
		Count int64 `gorm:"column:count"`
	}
	var results []result
	err := dbstore.DB.Model(&Channel{}).Select("?, count(*) as ?", clause.Column{Name: "type"}, clause.Column{Name: "count"}).Group("type").Find(&results).Error
	if err != nil {
		return nil, err
	}
	counts := make(map[int64]int64)
	for _, r := range results {
		counts[r.Type] = r.Count
	}
	return counts, nil
}

// init 把渠道已用额度的批量落库函数注册到 dbstore 的批量更新器。
// BatchUpdateTypeChannelUsedQuota 的批量条目只会由本包写入。
func init() {
	dbstore.RegisterBatchFlushers(dbstore.BatchFlushers{
		ChannelUsedQuota: updateChannelUsedQuota,
	})
}
