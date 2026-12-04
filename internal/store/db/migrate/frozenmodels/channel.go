// channel.go 是渠道相关模型（Channel、Ability、DynamicRatioRule）与它们用到的 ChannelInfo 类型的结构副本，取阶段 2 发布时的结构，之后不再随模型改动。

package frozenmodels

import (
	"database/sql/driver"
	"github.com/NookMux/NookMux/internal/domain/channel/constant"
	"github.com/NookMux/NookMux/pkg/jsonx"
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

type Ability struct {
	Group     string  `json:"group" gorm:"type:varchar(64);primaryKey;autoIncrement:false"`
	Model     string  `json:"model" gorm:"type:varchar(255);primaryKey;autoIncrement:false"`
	ChannelId int     `json:"channel_id" gorm:"primaryKey;autoIncrement:false;index"`
	Enabled   bool    `json:"enabled"`
	Priority  *int64  `json:"priority" gorm:"bigint;default:0;index"`
	Weight    uint    `json:"weight" gorm:"default:0;index"`
	Tag       *string `json:"tag" gorm:"index"`
}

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
