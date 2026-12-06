package testsupport

import (
	"testing"

	"github.com/NookMux/NookMux/internal/config/operation"
	"github.com/NookMux/NookMux/internal/infra/runtime"
	auditstore "github.com/NookMux/NookMux/internal/store/audit"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	logstore "github.com/NookMux/NookMux/internal/store/log"
	"gorm.io/gorm/clause"
)

// CountUserLogs 返回用户 userID 名下内容为 content 的操作日志条数。
func CountUserLogs(t testing.TB, userID int, content string) int64 {
	t.Helper()

	var count int64
	if err := dbstore.LOG_DB.Model(&logstore.Log{}).Where(clause.Eq{Column: clause.Column{Name: "user_id"}, Value: userID}, clause.Eq{Column: clause.Column{Name: "content"}, Value: content}).
		Count(&count).Error; err != nil {
		t.Fatalf("统计用户 %d 内容为 %q 的操作日志失败: %v", userID, content, err)
	}
	return count
}

// EnableAudit 打开审计日志，测试结束后复原。
func EnableAudit(t testing.TB) {
	t.Helper()

	setting := operation.GetAuditSetting()
	previous := setting.Enabled
	setting.Enabled = true
	t.Cleanup(func() { setting.Enabled = previous })
}

// CountAuditLogs 返回描述为 description 的审计日志条数。审计日志经后台任务异步写入，统计前先等后台任务结束。
func CountAuditLogs(t testing.TB, description string) int64 {
	t.Helper()

	runtime.WaitRelayTasks()
	var count int64
	if err := dbstore.DB.Model(&auditstore.AuditLog{}).Where(clause.Eq{Column: clause.Column{Name: "description"}, Value: description}).Count(&count).Error; err != nil {
		t.Fatalf("统计描述为 %q 的审计日志失败: %v", description, err)
	}
	return count
}
