package twofacontroller_test

import (
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/NookMux/NookMux/internal/common"
	"github.com/NookMux/NookMux/internal/common/logtest"
	"github.com/NookMux/NookMux/internal/httpapi/controller/testsupport"
	twofacontroller "github.com/NookMux/NookMux/internal/httpapi/controller/twofa"
	"github.com/NookMux/NookMux/internal/i18n"
	auditstore "github.com/NookMux/NookMux/internal/store/audit"
	logstore "github.com/NookMux/NookMux/internal/store/log"
	passkeystore "github.com/NookMux/NookMux/internal/store/passkey"
	twofastore "github.com/NookMux/NookMux/internal/store/twofa"
	userstore "github.com/NookMux/NookMux/internal/store/user"
	"github.com/stretchr/testify/assert"
)

// openTwoFAAuthVersionTestDB 用 SQLite 准备本文件断言用到的表，含审计日志表。
func openTwoFAAuthVersionTestDB(t *testing.T) {
	t.Helper()

	testsupport.OpenTestDB(t, &userstore.User{}, &twofastore.TwoFA{}, &twofastore.TwoFABackupCode{},
		&passkeystore.PasskeyCredential{}, &logstore.Log{}, &auditstore.AuditLog{})
}

// adminDisable2FA 以 root 管理员 adminID 的身份强制禁用用户 userID 的 2FA。
func adminDisable2FA(adminID, userID int) testsupport.Request {
	return testsupport.Request{
		Method:  http.MethodDelete,
		Pattern: "/api/user/:id/2fa",
		Target:  fmt.Sprintf("/api/user/%d/2fa", userID),
		Values:  map[string]any{"id": adminID, "role": common.RoleRootUser, "username": "twofa-session-admin"},
	}
}

// assertEntryReportsErrorWhenSessionsAreNotInvalidated 入口 call 为用户 userID 变更登录凭证，变更与失效既有会话在
// 同一个事务里完成。失效既有会话的那一步写不进库时整体回滚：回应数据库错误并留下带原因的系统错误日志，
// unchanged 断言登录凭证保持原样，凭证版本号不变，不回应成功，不留内容为 logContent 的操作日志。故障排除后
// 重试成功：凭证版本号加一，既有会话随之失效，留下操作日志。
func assertEntryReportsErrorWhenSessionsAreNotInvalidated(t *testing.T, tag, failureLog, logContent string,
	seed func(t *testing.T, userID int), call func(t *testing.T, userID int) testsupport.APIResponse,
	unchanged func(t *testing.T, userID int)) {
	t.Helper()

	testsupport.InitTranslations(t)
	userID := testsupport.SeedUser(t, "twofa-session-"+tag, nil)
	seed(t, userID)
	logs := testsupport.CaptureSysError(t)

	stop := testsupport.FailAuthVersionBump(t)
	failed := call(t, userID)
	stop()
	testsupport.AssertAPIFailure(t, failed, i18n.MsgDatabaseError)
	logtest.AssertSysErrorContains(t, logs, failureLog)
	logtest.AssertSysErrorContains(t, logs, testsupport.FaultError.Error())
	unchanged(t, userID)
	assert.Equal(t, 1, testsupport.LoadAuthVersion(t, userID), "既有会话没有被失效时凭证版本号不变")
	assert.Zero(t, testsupport.CountUserLogs(t, userID, logContent), "既有会话没有被失效时不留操作日志")

	// 故障排除后重试成功
	testsupport.AssertAPISuccess(t, call(t, userID))
	assert.Equal(t, 2, testsupport.LoadAuthVersion(t, userID), "凭证变更生效后凭证版本号加一，既有会话随之失效")
	assert.Equal(t, int64(1), testsupport.CountUserLogs(t, userID, logContent), "成功后留下操作日志")
}

// assertDisable2FAReportsErrorWhenSessionsAreNotInvalidated 用户提交正确的验证码禁用 2FA：失效既有会话的那一步写不进
// 库时整体回滚，2FA 保持启用，不回应成功，不留操作日志。
func assertDisable2FAReportsErrorWhenSessionsAreNotInvalidated(t *testing.T) {
	t.Helper()

	assertEntryReportsErrorWhenSessionsAreNotInvalidated(t, "disable", "failed to bump auth version after disabling 2fa", "禁用两步验证",
		func(t *testing.T, userID int) { seedBackupCode(t, userID) },
		func(t *testing.T, userID int) testsupport.APIResponse {
			return testsupport.Call(t, twofacontroller.Disable2FA, disableTwoFA(userID, validTOTPCode(t)))
		},
		func(t *testing.T, userID int) {
			assert.Equal(t, int64(1), testsupport.CountEnabledTwoFA(t, userID), "事务回滚后 2FA 保持启用")
		})
}

// assertRegenerateBackupCodesReportsErrorWhenSessionsAreNotInvalidated 用户提交正确的验证码重新生成备用码：失效既有
// 会话的那一步写不进库时整体回滚，原有的备用码保持可用，不回应成功，不留操作日志。
func assertRegenerateBackupCodesReportsErrorWhenSessionsAreNotInvalidated(t *testing.T) {
	t.Helper()

	assertEntryReportsErrorWhenSessionsAreNotInvalidated(t, "regenerate",
		"failed to bump auth version after regenerating backup codes", "重新生成两步验证备用码",
		func(t *testing.T, userID int) { seedBackupCode(t, userID) },
		func(t *testing.T, userID int) testsupport.APIResponse {
			return testsupport.Call(t, twofacontroller.RegenerateBackupCodes, regenerateBackupCodes(userID, validTOTPCode(t)))
		},
		func(t *testing.T, userID int) {
			assert.Equal(t, 1, countUnusedBackupCodes(t, userID), "事务回滚后原有的备用码保持可用")
		})
}

// 用户禁用 2FA 之后既有会话没有被失效时不回应成功，2FA 保持启用，不留操作日志。
func TestDisable2FAReportsErrorWhenSessionsAreNotInvalidated(t *testing.T) {
	openTwoFAAuthVersionTestDB(t)
	assertDisable2FAReportsErrorWhenSessionsAreNotInvalidated(t)
}

// 用户重新生成备用码之后既有会话没有被失效时不回应成功，原有备用码保持可用，不留操作日志。
func TestRegenerateBackupCodesReportsErrorWhenSessionsAreNotInvalidated(t *testing.T) {
	openTwoFAAuthVersionTestDB(t)
	assertRegenerateBackupCodesReportsErrorWhenSessionsAreNotInvalidated(t)
}

// assertAdminDisable2FAReportsErrorWhenSessionsAreNotInvalidated 管理员强制禁用用户的 2FA：禁用与失效该用户的既有
// 会话在同一个事务里完成。失效既有会话的那一步写不进库时整体回滚：回应数据库错误并留下带原因的系统错误日志，
// 2FA 保持启用，凭证版本号不变，不回应成功、不留管理操作日志与审计日志。故障排除后重试成功：凭证版本号加一，
// 留下管理操作日志与审计日志。
func assertAdminDisable2FAReportsErrorWhenSessionsAreNotInvalidated(t *testing.T) {
	t.Helper()

	testsupport.InitTranslations(t)
	testsupport.EnableAudit(t)
	const (
		adminUsername  = "twofa-session-admin"
		operationLog   = "管理员强制禁用了用户的两步验证"
		targetUsername = "twofa-admin-target"
	)
	adminID := testsupport.SeedUser(t, adminUsername, nil)
	userID := testsupport.SeedUser(t, targetUsername, nil)
	testsupport.SeedTwoFA(t, userID, time.Time{})
	logs := testsupport.CaptureSysError(t)
	auditDescription := "禁用用户 2FA: " + targetUsername

	stop := testsupport.FailAuthVersionBump(t)
	failed := testsupport.Call(t, twofacontroller.AdminDisable2FA, adminDisable2FA(adminID, userID))
	stop()
	testsupport.AssertAPIFailure(t, failed, i18n.MsgDatabaseError)
	logtest.AssertSysErrorContains(t, logs, "failed to bump auth version after admin disabling 2fa")
	logtest.AssertSysErrorContains(t, logs, testsupport.FaultError.Error())
	assert.Equal(t, int64(1), testsupport.CountEnabledTwoFA(t, userID), "事务回滚后 2FA 保持启用")
	assert.Equal(t, 1, testsupport.LoadAuthVersion(t, userID), "既有会话没有被失效时凭证版本号不变")
	assert.Zero(t, testsupport.CountUserLogs(t, userID, operationLog), "既有会话没有被失效时不留管理操作日志")
	assert.Zero(t, testsupport.CountAuditLogs(t, auditDescription), "既有会话没有被失效时不留审计日志")

	// 故障排除后重试成功
	testsupport.AssertAPISuccess(t, testsupport.Call(t, twofacontroller.AdminDisable2FA, adminDisable2FA(adminID, userID)))
	assert.Zero(t, testsupport.CountEnabledTwoFA(t, userID), "重试成功后 2FA 已禁用")
	assert.Equal(t, 2, testsupport.LoadAuthVersion(t, userID), "2FA 禁用后凭证版本号加一，既有会话随之失效")
	assert.Equal(t, int64(1), testsupport.CountUserLogs(t, userID, operationLog), "成功后留下管理操作日志")
	assert.Equal(t, int64(1), testsupport.CountAuditLogs(t, auditDescription), "成功后留下审计日志")
}

// assertAdminDisable2FAReportsErrorWhenUserCacheCannotBeInvalidated 管理员强制禁用用户的 2FA：事务提交之后失效用户
// 缓存的那一步出错。此时 2FA 已经禁用、凭证版本号已经加一，入口不回应成功：回应数据库错误并留下带原因的系统
// 错误日志；已经生效的禁用留下管理操作日志与审计日志。
func assertAdminDisable2FAReportsErrorWhenUserCacheCannotBeInvalidated(t *testing.T) {
	t.Helper()

	testsupport.InitTranslations(t)
	testsupport.EnableAudit(t)
	const (
		operationLog   = "管理员强制禁用了用户的两步验证"
		targetUsername = "twofa-admin-cache-target"
	)
	adminID := testsupport.SeedUser(t, "twofa-session-admin", nil)
	userID := testsupport.SeedUser(t, targetUsername, nil)
	testsupport.SeedTwoFA(t, userID, time.Time{})
	logs := testsupport.CaptureSysError(t)

	stop := testsupport.FailUserCacheInvalidation(t)
	failed := testsupport.Call(t, twofacontroller.AdminDisable2FA, adminDisable2FA(adminID, userID))
	stop()
	testsupport.AssertAPIFailure(t, failed, i18n.MsgDatabaseError)
	logtest.AssertSysErrorContains(t, logs, "failed to invalidate user cache after admin disabling 2fa")
	logtest.AssertSysErrorContains(t, logs, testsupport.ClosedRedisClientError)
	assert.Zero(t, testsupport.CountEnabledTwoFA(t, userID), "事务已经提交，2FA 已禁用")
	assert.Equal(t, 2, testsupport.LoadAuthVersion(t, userID), "事务已经提交，凭证版本号已加一")
	assert.Equal(t, int64(1), testsupport.CountUserLogs(t, userID, operationLog), "已经生效的禁用留下管理操作日志")
	assert.Equal(t, int64(1), testsupport.CountAuditLogs(t, "禁用用户 2FA: "+targetUsername), "已经生效的禁用留下审计日志")
}

// 管理员强制禁用 2FA 之后既有会话没有被失效时不回应成功，2FA 保持启用，不留管理操作日志与审计日志。
func TestAdminDisable2FAReportsErrorWhenSessionsAreNotInvalidated(t *testing.T) {
	openTwoFAAuthVersionTestDB(t)
	assertAdminDisable2FAReportsErrorWhenSessionsAreNotInvalidated(t)
}

// 管理员强制禁用 2FA 之后用户缓存没有被失效时不回应成功，已经生效的禁用留下管理操作日志与审计日志。
func TestAdminDisable2FAReportsErrorWhenUserCacheCannotBeInvalidated(t *testing.T) {
	openTwoFAAuthVersionTestDB(t)
	assertAdminDisable2FAReportsErrorWhenUserCacheCannotBeInvalidated(t)
}
