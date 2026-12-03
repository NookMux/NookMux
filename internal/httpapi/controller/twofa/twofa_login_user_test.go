package twofacontroller_test

import (
	"testing"

	"github.com/NookMux/NookMux/internal/common/logtest"
	"github.com/NookMux/NookMux/internal/httpapi/controller/testsupport"
	"github.com/NookMux/NookMux/internal/i18n"
)

// usersTable 是用户表名，故障注入按它识别语句。
const usersTable = "users"

// assertVerify2FALoginSeparatesMissingUserFromLookupFailure 登录验证读取用户出错时返回数据库错误并留下
// 系统错误日志，不按「用户不存在」回应；用户确实不存在时按「用户不存在」回应。
func assertVerify2FALoginSeparatesMissingUserFromLookupFailure(t *testing.T) {
	t.Helper()

	testsupport.InitTranslations(t)
	userID := testsupport.SeedUser(t, "twofa-login-user-lookup", nil)
	seedBackupCode(t, userID)
	logs := testsupport.CaptureSysError(t)

	stop := testsupport.FailReads(t, testsupport.TableOf(usersTable))
	failed := callVerify2FALogin(t, userID, testsupport.TwoFATestBackupCode)
	stop()
	testsupport.AssertAPIFailure(t, failed, i18n.MsgDatabaseError)
	logtest.AssertSysErrorContains(t, logs, "get user by id failed")

	testsupport.AssertAPIFailure(t, callVerify2FALogin(t, userID+100000, testsupport.TwoFATestBackupCode), i18n.MsgUserNotExists)
}

func TestVerify2FALoginSeparatesMissingUserFromLookupFailure(t *testing.T) {
	openTwoFATestDB(t)
	assertVerify2FALoginSeparatesMissingUserFromLookupFailure(t)
}
