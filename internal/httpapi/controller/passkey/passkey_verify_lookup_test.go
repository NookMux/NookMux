package passkeycontroller_test

import (
	"testing"

	"github.com/NookMux/NookMux/internal/common/logtest"
	"github.com/NookMux/NookMux/internal/httpapi/controller/testsupport"
	"github.com/NookMux/NookMux/internal/i18n"
)

// assertPasskeyVerifyUsesTheCredentialListReadByTheController Passkey 安全验证以控制器读到的凭据列表为准：
// 读取凭据列表出错时，开始与收尾都返回数据库错误并留下系统错误日志，不按「没有凭据」或「找不到凭据」回应；
// 读取正常时验证照常通过。
func assertPasskeyVerifyUsesTheCredentialListReadByTheController(t *testing.T) {
	t.Helper()

	usePasskeySettings(t, 5)
	testsupport.InitTranslations(t)
	userID := testsupport.SeedUser(t, "passkey-verify-lookup", nil)
	authenticator := newSoftAuthenticator(t)
	seedAuthenticatorPasskey(t, userID, authenticator)
	browser := newPasskeyBrowser(t)
	browser.signIn(t, userID, false)
	logs := testsupport.CaptureSysError(t)

	stop := testsupport.FailReads(t, testsupport.TableOf(passkeyTable))
	failed := browser.post(t, passkeyVerifyBeginPath, nil)
	stop()
	testsupport.AssertAPIFailure(t, failed, i18n.MsgDatabaseError)
	logtest.AssertSysErrorContains(t, logs, "get passkeys failed")

	challenge := startPasskeyVerify(t, browser)
	stop = testsupport.FailReads(t, testsupport.TableOf(passkeyTable))
	failed = browser.post(t, passkeyVerifyFinishPath, authenticator.assertion(t, challenge, userID))
	stop()
	testsupport.AssertAPIFailure(t, failed, i18n.MsgDatabaseError)
	logtest.AssertSysErrorContains(t, logs, "get passkeys failed")

	// 读取正常：验证照常通过
	challenge = startPasskeyVerify(t, browser)
	testsupport.AssertAPISuccess(t, browser.post(t, passkeyVerifyFinishPath, authenticator.assertion(t, challenge, userID)))
}

// Passkey 安全验证读取凭据列表出错时返回数据库错误，读取正常时验证通过。
func TestPasskeyVerifyUsesTheCredentialListReadByTheController(t *testing.T) {
	openPasskeyTestDB(t)
	assertPasskeyVerifyUsesTheCredentialListReadByTheController(t)
}
