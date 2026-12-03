package passkeycontroller_test

import (
	"encoding/base64"
	"fmt"
	"net/http"
	"testing"

	"github.com/NookMux/NookMux/internal/common/logtest"
	"github.com/NookMux/NookMux/internal/httpapi/controller/testsupport"
	"github.com/NookMux/NookMux/internal/i18n"
	passkeystore "github.com/NookMux/NookMux/internal/store/passkey"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// assertPasskeyLoginFinishRejectsTheRemovedCredential Passkey 登录收尾期间凭据被删除（管理员重置、用户
// 解绑），删在登录收尾第 removedAfterRead 次读取凭据之后。无论删在两次读取之间，还是读回之后、写入之前，
// 登录都被拒绝并留下系统错误日志（只记凭证 ID 的长度），已删除的凭据不被重新登记，会话仍是未登录。
func assertPasskeyLoginFinishRejectsTheRemovedCredential(t *testing.T, removedAfterRead int) {
	t.Helper()

	usePasskeySettings(t, 5)
	testsupport.InitTranslations(t)
	userID := testsupport.SeedUser(t, fmt.Sprintf("passkey-login-removed-%d", removedAfterRead), nil)
	authenticator := newSoftAuthenticator(t)
	seedAuthenticatorPasskey(t, userID, authenticator)
	browser := newPasskeyBrowser(t)
	logs := testsupport.CaptureSysError(t)

	removed := make(chan error, 1)
	stop := testsupport.AfterRead(t, testsupport.NthReadOf(passkeyTable, removedAfterRead), func() {
		removed <- passkeystore.DeletePasskeyByUserID(userID)
	})
	challenge := startPasskeyLogin(t, browser)
	failed := browser.post(t, passkeyLoginFinishPath, authenticator.assertion(t, challenge, userID))
	stop()
	require.NoError(t, <-removed, "登录收尾期间删除凭据")

	testsupport.AssertAPIFailure(t, failed, i18n.MsgPasskeyCredentialNotFound)
	assert.Contains(t, logs.String(),
		fmt.Sprintf("finish passkey login failed: passkey not found for credential ID length %d", len(authenticator.credentialID)),
		"系统错误日志")
	assert.NotContains(t, logs.String(), base64.StdEncoding.EncodeToString(authenticator.credentialID), "系统错误日志不记凭证 ID 本身")
	assert.Zero(t, countPasskeys(t, userID), "已删除的凭据不应被重新登记")

	status := browser.get(t, passkeyStatusPath)
	if status.Success || status.Status != http.StatusUnauthorized {
		t.Fatalf("登录被拒后会话仍是登录态（状态码 %d，响应 %s）", status.Status, status.Body)
	}
}

// assertPasskeyLoginFinishSeparatesUnknownCredentialFromLookupFailure 登录收尾按断言里的凭证 ID 查凭据：
// 凭据未登记时回应未找到凭证；查找出错时回应数据库错误并留下带原因的系统错误日志，不记成未找到凭据。
func assertPasskeyLoginFinishSeparatesUnknownCredentialFromLookupFailure(t *testing.T) {
	t.Helper()

	usePasskeySettings(t, 5)
	testsupport.InitTranslations(t)
	userID := testsupport.SeedUser(t, "passkey-login-unknown", nil)
	authenticator := newSoftAuthenticator(t)
	browser := newPasskeyBrowser(t)
	logs := testsupport.CaptureSysError(t)

	challenge := startPasskeyLogin(t, browser)
	testsupport.AssertAPIFailure(t,
		browser.post(t, passkeyLoginFinishPath, authenticator.assertion(t, challenge, userID)), i18n.MsgPasskeyCredentialNotFound)

	seedAuthenticatorPasskey(t, userID, authenticator)
	logs.Reset()
	challenge = startPasskeyLogin(t, browser)
	stop := testsupport.FailReads(t, testsupport.NthReadOf(passkeyTable, 1))
	failed := browser.post(t, passkeyLoginFinishPath, authenticator.assertion(t, challenge, userID))
	stop()
	testsupport.AssertAPIFailure(t, failed, i18n.MsgDatabaseError)
	logtest.AssertSysErrorContains(t, logs, "finish passkey login failed")
	logtest.AssertSysErrorContains(t, logs, testsupport.FaultError.Error())
	assert.NotContains(t, logs.String(), testsupport.MessageOf(t, i18n.MsgPasskeyCredentialNotFound), "查找出错不应记成未找到凭据")
}

// Passkey 登录收尾期间凭据被删除时拒绝登录，已删除的凭据不被重新登记；删除的时刻覆盖两次读取之间与
// 读回之后、写入之前。
func TestPasskeyLoginFinishRejectsTheRemovedCredential(t *testing.T) {
	openPasskeyTestDB(t)
	t.Run("两次读取之间", func(t *testing.T) { assertPasskeyLoginFinishRejectsTheRemovedCredential(t, 1) })
	t.Run("读回之后写入之前", func(t *testing.T) { assertPasskeyLoginFinishRejectsTheRemovedCredential(t, 2) })
}

// Passkey 登录收尾把凭据未登记与查找凭据出错分开回应：前者回应未找到凭证，后者回应数据库错误。
func TestPasskeyLoginFinishSeparatesUnknownCredentialFromLookupFailure(t *testing.T) {
	openPasskeyTestDB(t)
	assertPasskeyLoginFinishSeparatesUnknownCredentialFromLookupFailure(t)
}
