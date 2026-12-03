package passkeycontroller_test

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/NookMux/NookMux/internal/common"
	"github.com/NookMux/NookMux/internal/common/logtest"
	passkeycontroller "github.com/NookMux/NookMux/internal/httpapi/controller/passkey"
	"github.com/NookMux/NookMux/internal/httpapi/controller/testsupport"
	"github.com/NookMux/NookMux/internal/i18n"
	auditstore "github.com/NookMux/NookMux/internal/store/audit"
	logstore "github.com/NookMux/NookMux/internal/store/log"
	passkeystore "github.com/NookMux/NookMux/internal/store/passkey"
	twofastore "github.com/NookMux/NookMux/internal/store/twofa"
	userstore "github.com/NookMux/NookMux/internal/store/user"
	"github.com/stretchr/testify/assert"
)

// openPasskeyAuthVersionTestDB 用 SQLite 准备本文件断言用到的表，含审计日志表。
func openPasskeyAuthVersionTestDB(t *testing.T) {
	t.Helper()

	testsupport.OpenTestDB(t, &userstore.User{}, &passkeystore.PasskeyCredential{}, &twofastore.TwoFA{}, &logstore.Log{}, &auditstore.AuditLog{})
}

// adminResetPasskey 以 root 管理员 adminID 的身份重置用户 userID 的 Passkey。
func adminResetPasskey(adminID, userID int) testsupport.Request {
	return testsupport.Request{
		Method:  http.MethodDelete,
		Pattern: "/api/user/:id/reset_passkey",
		Target:  fmt.Sprintf("/api/user/%d/reset_passkey", userID),
		Values:  map[string]any{"id": adminID, "role": common.RoleRootUser, "username": "passkey-session-admin"},
	}
}

// assertAdminResetPasskeyReportsErrorWhenSessionsAreNotInvalidated 管理员重置用户的 Passkey：删除凭据与失效该用户的
// 既有会话在同一个事务里完成。失效既有会话的那一步写不进库时整体回滚：回应数据库错误并留下带原因的系统错误
// 日志，凭据保持绑定，凭证版本号不变，不回应成功、不留审计日志。故障排除后重试成功：凭据被删除，凭证版本号
// 加一，留下审计日志。
func assertAdminResetPasskeyReportsErrorWhenSessionsAreNotInvalidated(t *testing.T) {
	t.Helper()

	testsupport.InitTranslations(t)
	testsupport.EnableAudit(t)
	const targetUsername = "passkey-session-target"
	adminID := testsupport.SeedUser(t, "passkey-session-admin", nil)
	userID := testsupport.SeedUser(t, targetUsername, nil)
	seedPasskey(t, userID)
	logs := testsupport.CaptureSysError(t)
	auditDescription := "重置用户 Passkey: " + targetUsername

	stop := testsupport.FailAuthVersionBump(t)
	failed := testsupport.Call(t, passkeycontroller.AdminResetPasskey, adminResetPasskey(adminID, userID))
	stop()
	testsupport.AssertAPIFailure(t, failed, i18n.MsgDatabaseError)
	logtest.AssertSysErrorContains(t, logs, "failed to bump auth version after admin resetting passkey")
	logtest.AssertSysErrorContains(t, logs, testsupport.FaultError.Error())
	assert.Equal(t, int64(1), countPasskeys(t, userID), "事务回滚后凭据保持绑定")
	assert.Equal(t, 1, testsupport.LoadAuthVersion(t, userID), "既有会话没有被失效时凭证版本号不变")
	assert.Zero(t, testsupport.CountAuditLogs(t, auditDescription), "既有会话没有被失效时不留审计日志")

	// 故障排除后重试成功
	testsupport.AssertAPISuccess(t, testsupport.Call(t, passkeycontroller.AdminResetPasskey, adminResetPasskey(adminID, userID)))
	assert.Zero(t, countPasskeys(t, userID), "重试成功后凭据被删除")
	assert.Equal(t, 2, testsupport.LoadAuthVersion(t, userID), "凭据删除后凭证版本号加一，既有会话随之失效")
	assert.Equal(t, int64(1), testsupport.CountAuditLogs(t, auditDescription), "成功后留下审计日志")
}

// assertAdminResetPasskeyReportsErrorWhenUserCacheCannotBeInvalidated 管理员重置用户的 Passkey：事务提交之后失效
// 用户缓存的那一步出错。此时凭据已经删除、凭证版本号已经加一，入口不回应成功：回应数据库错误并留下带原因的
// 系统错误日志；已经生效的重置留下审计日志。
func assertAdminResetPasskeyReportsErrorWhenUserCacheCannotBeInvalidated(t *testing.T) {
	t.Helper()

	testsupport.InitTranslations(t)
	testsupport.EnableAudit(t)
	const targetUsername = "passkey-cache-target"
	adminID := testsupport.SeedUser(t, "passkey-session-admin", nil)
	userID := testsupport.SeedUser(t, targetUsername, nil)
	seedPasskey(t, userID)
	logs := testsupport.CaptureSysError(t)

	stop := testsupport.FailUserCacheInvalidation(t)
	failed := testsupport.Call(t, passkeycontroller.AdminResetPasskey, adminResetPasskey(adminID, userID))
	stop()
	testsupport.AssertAPIFailure(t, failed, i18n.MsgDatabaseError)
	logtest.AssertSysErrorContains(t, logs, "failed to invalidate user cache after admin resetting passkey")
	logtest.AssertSysErrorContains(t, logs, testsupport.ClosedRedisClientError)
	assert.Zero(t, countPasskeys(t, userID), "事务已经提交，凭据已被删除")
	assert.Equal(t, 2, testsupport.LoadAuthVersion(t, userID), "事务已经提交，凭证版本号已加一")
	assert.Equal(t, int64(1), testsupport.CountAuditLogs(t, "重置用户 Passkey: "+targetUsername), "已经生效的重置留下审计日志")
}

// 管理员重置用户的 Passkey 之后既有会话没有被失效时不回应成功，凭据保持绑定，不留审计日志。
func TestAdminResetPasskeyReportsErrorWhenSessionsAreNotInvalidated(t *testing.T) {
	openPasskeyAuthVersionTestDB(t)
	assertAdminResetPasskeyReportsErrorWhenSessionsAreNotInvalidated(t)
}

// 管理员重置用户的 Passkey 之后用户缓存没有被失效时不回应成功，已经生效的重置留下审计日志。
func TestAdminResetPasskeyReportsErrorWhenUserCacheCannotBeInvalidated(t *testing.T) {
	openPasskeyAuthVersionTestDB(t)
	assertAdminResetPasskeyReportsErrorWhenUserCacheCannotBeInvalidated(t)
}
