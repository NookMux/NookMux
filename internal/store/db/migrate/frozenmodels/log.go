// log.go 是日志模型 Log 的结构副本，取阶段 2 发布时的结构，之后不再随模型改动。

package frozenmodels

type Log struct {
	Id               int    `json:"id" gorm:"index:idx_created_at_id,priority:1;index:idx_user_id_id,priority:2"`
	UserId           int    `json:"user_id" gorm:"index;index:idx_user_id_id,priority:1"`
	CreatedAt        int64  `json:"created_at" gorm:"bigint;index:idx_created_at_id,priority:2;index:idx_created_at_type"`
	Type             int    `json:"type" gorm:"index:idx_created_at_type"`
	Content          string `json:"content" gorm:"type:text"`
	Username         string `json:"username" gorm:"index;index:index_username_model_name,priority:2;default:''"`
	TokenName        string `json:"token_name" gorm:"index;default:''"`
	ModelName        string `json:"model_name" gorm:"index;index:index_username_model_name,priority:1;default:''"`
	Quota            int    `json:"quota" gorm:"default:0"`
	PromptTokens     int    `json:"prompt_tokens" gorm:"default:0"`
	CompletionTokens int    `json:"completion_tokens" gorm:"default:0"`
	UseTime          int    `json:"use_time" gorm:"default:0"`
	IsStream         bool   `json:"is_stream"`
	ChannelId        int    `json:"channel" gorm:"index"`
	// ChannelName 为请求时刻的渠道名快照，随日志写入持久化；渠道后续改名
	// 不影响历史行，渠道已删除或无法匹配时为空串。
	ChannelName string `json:"channel_name" gorm:"default:''"`
	TokenId     int    `json:"token_id" gorm:"default:0;index"`
	Group       string `json:"group" gorm:"index"`
	Ip          string `json:"ip" gorm:"index;default:''"`
	// 客户端请求头，原存于 Other JSON，现独立为列以便检索与裁剪。
	// 使用显式 text 类型而非依赖 string+default:''，避免 MySQL 下因带默认值
	// 被生成为 varchar(191)，导致长 UA/Referer 在严格模式下写入失败或被截断。
	Ua          string `json:"ua" gorm:"column:ua;type:text"`
	XTitle      string `json:"x_title" gorm:"column:x_title;type:text"`
	HttpReferer string `json:"http_referer" gorm:"column:http_referer;type:text"`
	// Platform 为客户端平台识别结果（由 DetectPlatform 从 ua/x_title/http_referer 派生），
	// 空串表示未识别。受控短枚举，varchar(32) 足够且便于等值比较。
	Platform          string `json:"platform" gorm:"column:platform;type:varchar(32);default:''"`
	RequestId         string `json:"request_id,omitempty" gorm:"type:varchar(64);index:idx_logs_request_id;default:''"`
	UpstreamRequestId string `json:"upstream_request_id,omitempty" gorm:"type:varchar(128);index:idx_logs_upstream_request_id;default:''"`
	// Other 存用量统计等 JSON 详情，可超长，显式 text 与其余大文本列语义一致。
	Other     string `json:"other" gorm:"type:text"`
	ModelIcon string `json:"model_icon,omitempty" gorm:"-"`
}
