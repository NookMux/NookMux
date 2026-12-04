// token.go 是令牌模型 Token 的结构副本，取阶段 2 发布时的结构，之后不再随模型改动。

package frozenmodels

import (
	"gorm.io/gorm"
)

type Token struct {
	Id     int `json:"id"`
	UserId int `json:"user_id" gorm:"index"`
	// Key 完整令牌密钥（密钥前缀 + 48 位随机串，随机部分字符集不含 '-'），
	// 是鉴权、展示与存储的唯一形态，前端不再拼接前缀。
	Key                string `json:"key" gorm:"type:varchar(64);uniqueIndex"`
	Status             int    `json:"status" gorm:"default:1"`
	Name               string `json:"name" gorm:"index" `
	CreatedTime        int64  `json:"created_time" gorm:"bigint"`
	AccessedTime       int64  `json:"accessed_time" gorm:"bigint"`
	ExpiredTime        int64  `json:"expired_time" gorm:"bigint;default:-1"` // -1 means never expired
	RemainQuota        int    `json:"remain_quota" gorm:"default:0"`
	UnlimitedQuota     bool   `json:"unlimited_quota"`
	ModelLimitsEnabled bool   `json:"model_limits_enabled"`
	// MySQL 禁止 TEXT 列携带字面量 DEFAULT（Error 1101），且写入路径始终显式
	// 携带该列值，数据库层默认值无意义，因此 tag 不声明 default。
	ModelLimits     string  `json:"model_limits" gorm:"type:text"`
	ModelMapping    *string `json:"model_mapping" gorm:"type:text"` // 令牌级模型重定向规则 (JSON 字符串)
	AllowIps        *string `json:"allow_ips" gorm:"default:''"`
	UsedQuota       int     `json:"used_quota" gorm:"default:0"` // used quota
	Group           string  `json:"group" gorm:"default:''"`
	CrossGroupRetry bool    `json:"cross_group_retry"` // 跨分组重试，仅auto分组有效

	// 限额类型：0=无限额度, 1=永久限额, 2=时段限额, 3=时段+周期限额
	QuotaType int `json:"quota_type" gorm:"default:0"`

	// 时段限额相关字段（quota_type=2,3 时生效）
	WindowHours     int `json:"window_hours" gorm:"default:0"`      // 窗口时长（小时）
	WindowQuota     int `json:"window_quota" gorm:"default:0"`      // 每个窗口的额度
	WindowStartHour int `json:"window_start_hour" gorm:"default:0"` // 窗口起始小时（0-23）

	// 周期限额相关字段（quota_type=3 时生效）
	CycleDays  int `json:"cycle_days" gorm:"default:0"`  // 周期天数
	CycleQuota int `json:"cycle_quota" gorm:"default:0"` // 周期总额度

	// 运行时状态字段（自动计算，不由用户设置）
	WindowUsedQuota int   `json:"window_used_quota" gorm:"default:0"` // 当前窗口已用额度
	WindowStartTime int64 `json:"window_start_time" gorm:"default:0"` // 当前窗口开始时间（unix timestamp）
	CycleUsedQuota  int   `json:"cycle_used_quota" gorm:"default:0"`  // 当前周期已用额度
	CycleStartTime  int64 `json:"cycle_start_time" gorm:"default:0"`  // 当前周期开始时间（unix timestamp）

	// 缓存完整性元数据：签名与时效界仅存在于 Redis 哈希，不落库。
	CacheExpiresAt int64  `json:"-" gorm:"-"`
	CacheMAC       string `json:"-" gorm:"-"`

	DeletedAt gorm.DeletedAt `gorm:"index"`
}
