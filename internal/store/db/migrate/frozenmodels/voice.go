// voice.go 是音色模型 Voice 的结构副本，取阶段 2 发布时的结构，之后不再随模型改动。

package frozenmodels

// Voice 是定制音色的数据库记录。定制音色不绑定单一供应商：MiniMax 为首个支持的上游。
//
// 设计要点：
//   - 音色白名单与重定向不再以系统设置 JSON 存储，而是落到本表。
//   - VoiceID 是用户/对外暴露的音色 ID；RedirectID 是可选的真实上游音色 ID。
//     TTS 请求按 VoiceID 校验白名单，校验通过后用 RedirectID（为空则用 VoiceID）发给上游，
//     避免用户直接传 RedirectID 绕过白名单。
//   - Allowed 控制单条音色是否可用；类型必须为 Created 才允许用于 TTS。
//   - 用户的创建/确认流程写入 OperatorKind=user，管理员新建为 admin。
type Voice struct {
	Id        int64 `json:"id" gorm:"primaryKey;autoIncrement"`
	CreatedAt int64 `json:"created_at" gorm:"bigint;index:idx_voices_created_at"`
	UpdatedAt int64 `json:"updated_at" gorm:"bigint"`
	// Type 状态/类型：preview（试听中）或 created（已创建）。
	Type string `json:"type" gorm:"type:varchar(16);index:idx_voices_type;not null"`
	// OperatorId 操作人 ID：用户创建音色为用户 ID，管理员新建为管理员 ID。
	OperatorId   int    `json:"operator_id" gorm:"index:idx_voices_operator_id"`
	OperatorKind string `json:"operator_kind" gorm:"type:varchar(16)"` // user / admin
	// VoiceId 对外音色 ID（用户使用时的 ID）。
	VoiceId string `json:"voice_id" gorm:"type:varchar(256);column:voice_id;uniqueIndex:uk_voices_voice_id;not null"`
	// QuotaCost 创建该音色时扣减的额度（仅用于审计展示，实际扣费在 service 层完成）。
	QuotaCost int `json:"quota_cost" gorm:"bigint;default:0"`
	// RedirectId 重定向到上游的真实音色 ID；为空则直接使用 VoiceId 发给上游。
	RedirectId string `json:"redirect_id" gorm:"type:varchar(256)"`
	// Allowed 是否允许用于 TTS。Type=created 时才生效；预览中的音色不受此开关约束（仅在定制页面可用）。
	// 确认定制（支付）流转为 created 时自动置 true（支付即激活）；管理员可将其关闭以禁用单个音色。
	Allowed bool `json:"allowed" gorm:"default:false"`
	// Remark 备注（可选）。
	Remark string `json:"remark" gorm:"type:varchar(255)"`
}

func (Voice) TableName() string {
	return "voices"
}
