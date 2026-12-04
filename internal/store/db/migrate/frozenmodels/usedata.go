// usedata.go 是用量数据模型 QuotaData 的结构副本，取阶段 2 发布时的结构，之后不再随模型改动。

package frozenmodels

// QuotaData 柱状图数据
type QuotaData struct {
	Id        int    `json:"id"`
	UserID    int    `json:"user_id" gorm:"index;index:idx_qdt_dim_time,priority:1"`
	Username  string `json:"username" gorm:"index:idx_qdt_model_user_name,priority:2;size:64;default:''"`
	ModelName string `json:"model_name" gorm:"index:idx_qdt_model_user_name,priority:1;size:64;default:'';index:idx_qdt_dim_time,priority:2"`
	// Platform 为客户端平台识别结果，空串表示未识别或识别功能上线前的历史数据。
	// idx_qdt_dim_time 覆盖落盘路径按 (user_id, model_name, platform, created_at)
	// 的等值 upsert 点查（SaveQuotaDataCache / increaseQuotaData）；username 与
	// user_id 在本管道内一一对应，由 WHERE 残余过滤，不进索引。
	Platform  string `json:"platform" gorm:"column:platform;size:32;default:'';index:idx_qdt_dim_time,priority:3"`
	CreatedAt int64  `json:"created_at" gorm:"bigint;index:idx_qdt_created_at,priority:2;index:idx_qdt_dim_time,priority:4"`
	TokenUsed int    `json:"token_used" gorm:"default:0"`
	Count     int    `json:"count" gorm:"default:0"`
	FailCount int    `json:"fail_count" gorm:"default:0"`
	Quota     int    `json:"quota" gorm:"default:0"`
}
