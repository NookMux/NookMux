package twofacontroller_test

import (
	"testing"
	"time"

	"github.com/NookMux/NookMux/internal/common/logtest"
	"github.com/NookMux/NookMux/internal/httpapi/controller/testsupport"
	twofacontroller "github.com/NookMux/NookMux/internal/httpapi/controller/twofa"
	"github.com/NookMux/NookMux/internal/i18n"
	"github.com/stretchr/testify/assert"
)

// assertAdminDisable2FASeparatesMissingUserFromDatabaseError 管理员强制禁用用户的 2FA：目标用户不存在时回应
// 用户不存在，不留系统错误日志与审计日志；读取目标用户被数据库拒绝时回应数据库错误并留下带原因的系统错误日志，
// 2FA 保持启用。排除之后禁用成功。
func assertAdminDisable2FASeparatesMissingUserFromDatabaseError(t *testing.T) {
	t.Helper()

	testsupport.InitTranslations(t)
	testsupport.EnableAudit(t)
	adminID := testsupport.SeedUser(t, "twofa-admin-target-admin", nil)
	logs := testsupport.CaptureSysError(t)

	missing := testsupport.Call(t, twofacontroller.AdminDisable2FA, adminDisable2FA(adminID, 999000))
	testsupport.AssertAPIFailure(t, missing, i18n.MsgUserNotExists)
	assert.Empty(t, logs.String(), "目标用户不存在是拒绝请求的原因，不是系统错误")
	assert.Zero(t, testsupport.CountAuditLogs(t, "禁用用户 2FA: "), "目标用户不存在时不留审计日志")

	userID := testsupport.SeedUser(t, "twofa-admin-target", nil)
	testsupport.SeedTwoFA(t, userID, time.Time{})
	stop := testsupport.FailReads(t, testsupport.TableOf(usersTable))
	failed := testsupport.Call(t, twofacontroller.AdminDisable2FA, adminDisable2FA(adminID, userID))
	stop()
	testsupport.AssertAPIFailure(t, failed, i18n.MsgDatabaseError)
	logtest.AssertSysErrorContains(t, logs, "get user by id failed")
	logtest.AssertSysErrorContains(t, logs, testsupport.FaultError.Error())
	assert.Equal(t, int64(1), testsupport.CountEnabledTwoFA(t, userID), "读取被拒绝后 2FA 保持启用")

	testsupport.AssertAPISuccess(t, testsupport.Call(t, twofacontroller.AdminDisable2FA, adminDisable2FA(adminID, userID)))
	assert.Zero(t, testsupport.CountEnabledTwoFA(t, userID), "禁用成功后 2FA 已禁用")
}

// 管理员强制禁用 2FA 把「目标用户不存在」与「读取用户被数据库拒绝」分开回应。
func TestAdminDisable2FASeparatesMissingUserFromDatabaseError(t *testing.T) {
	openTwoFAAuthVersionTestDB(t)
	assertAdminDisable2FASeparatesMissingUserFromDatabaseError(t)
}
