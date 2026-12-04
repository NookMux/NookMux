// audit.go 是审计日志模型 AuditLog 的结构副本，取阶段 2 发布时的结构，之后不再随模型改动。

package frozenmodels

// AuditLog 审计日志，记录管理员对系统资源的增删改操作。
// 仅持久化到主库（DB），不写入 LOG_DB，避免与消费日志混淆。
type AuditLog struct {
	Id          int64  `json:"id" gorm:"primaryKey;autoIncrement"`
	CreatedAt   int64  `json:"created_at" gorm:"bigint;index:idx_audit_created_at"`
	Username    string `json:"username" gorm:"type:varchar(255);index:idx_audit_username"`
	Ip          string `json:"ip" gorm:"type:varchar(64);index:idx_audit_ip"`
	Module      string `json:"module" gorm:"type:varchar(32);index:idx_audit_module"`
	ActionType  string `json:"action_type" gorm:"type:varchar(16);index:idx_audit_action_type"`
	Description string `json:"description" gorm:"type:varchar(255)"`
	BeforeData  string `json:"before_data,omitempty" gorm:"type:text"`
	AfterData   string `json:"after_data,omitempty" gorm:"type:text"`
}
