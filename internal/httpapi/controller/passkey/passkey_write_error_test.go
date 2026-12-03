package passkeycontroller_test

import (
	"net/http"
	"testing"

	"github.com/NookMux/NookMux/internal/common/logtest"
	"github.com/NookMux/NookMux/internal/httpapi/controller/testsupport"
	"github.com/NookMux/NookMux/internal/i18n"
	passkeystore "github.com/NookMux/NookMux/internal/store/passkey"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// assertPasskeyRegisterFinishReportsTheWriteCause 注册收尾登记凭据时写入出错：回应数据库错误，系统错误
// 日志记着是哪一步并带上数据库的原因；凭据没有登记上。故障排除后照常完成注册。
func assertPasskeyRegisterFinishReportsTheWriteCause(t *testing.T) {
	t.Helper()

	usePasskeySettings(t, 5)
	testsupport.InitTranslations(t)
	userID := testsupport.SeedUser(t, "passkey-register-write", nil)
	browser := newPasskeyBrowser(t)
	browser.signIn(t, userID, true)
	logs := testsupport.CaptureSysError(t)
	authenticator := newSoftAuthenticator(t)

	challenge := startRegistration(t, browser)
	stop := testsupport.FailCreates(t, testsupport.TableOf(passkeyTable))
	failed := browser.post(t, passkeyRegisterFinishPath, authenticator.attestation(t, challenge))
	stop()
	testsupport.AssertAPIFailure(t, failed, i18n.MsgDatabaseError)
	logtest.AssertSysErrorContains(t, logs, "create passkey credential failed")
	logtest.AssertSysErrorContains(t, logs, "passkey credential")
	logtest.AssertSysErrorContains(t, logs, testsupport.FaultError.Error())
	assert.Equal(t, int64(0), countPasskeys(t, userID), "登记失败后用户绑定的凭据条数")

	challenge = startRegistration(t, browser)
	testsupport.AssertAPISuccess(t, browser.post(t, passkeyRegisterFinishPath, authenticator.attestation(t, challenge)))
	assert.Equal(t, int64(1), countPasskeys(t, userID), "故障排除后注册完成的凭据条数")
}

// assertPasskeyLoginFinishReportsTheWriteCause 登录收尾更新凭据的使用记录时写入出错：回应数据库错误，
// 系统错误日志带原因，登录不完成，凭据的最后使用时间保持不变。
func assertPasskeyLoginFinishReportsTheWriteCause(t *testing.T) {
	t.Helper()

	usePasskeySettings(t, 5)
	testsupport.InitTranslations(t)
	userID := testsupport.SeedUser(t, "passkey-login-write", nil)
	authenticator := newSoftAuthenticator(t)
	seedAuthenticatorPasskey(t, userID, authenticator)
	browser := newPasskeyBrowser(t)
	logs := testsupport.CaptureSysError(t)

	challenge := startPasskeyLogin(t, browser)
	stop := testsupport.FailUpdates(t, testsupport.TableOf(passkeyTable))
	failed := browser.post(t, passkeyLoginFinishPath, authenticator.assertion(t, challenge, userID))
	stop()
	testsupport.AssertAPIFailure(t, failed, i18n.MsgDatabaseError)
	logtest.AssertSysErrorContains(t, logs, "update passkey credential failed")
	logtest.AssertSysErrorContains(t, logs, testsupport.FaultError.Error())

	status := browser.get(t, passkeyStatusPath)
	if status.Success || status.Status != http.StatusUnauthorized {
		t.Fatalf("登录被拒后会话仍是登录态（状态码 %d，响应 %s）", status.Status, status.Body)
	}
	credential, err := passkeystore.GetPasskeyByCredentialID(authenticator.credentialID)
	require.NoError(t, err, "按凭证 ID 读回 Passkey 凭据")
	assert.Nil(t, credential.LastUsedAt, "登录被拒后最后使用时间不应更新")
}

// 写入 Passkey 凭据出错时入口回应数据库错误，系统错误日志带存储层返回的原因。
func TestPasskeyEntriesReportTheCauseWhenWritingCredentialsFails(t *testing.T) {
	openPasskeyTestDB(t)
	t.Run("注册收尾", assertPasskeyRegisterFinishReportsTheWriteCause)
	t.Run("登录收尾", assertPasskeyLoginFinishReportsTheWriteCause)
}
