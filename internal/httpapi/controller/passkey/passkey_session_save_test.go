package passkeycontroller_test

import (
	"net/http"
	"strconv"
	"testing"

	"github.com/NookMux/NookMux/internal/common/logtest"
	"github.com/NookMux/NookMux/internal/httpapi/controller/testsupport"
	"github.com/NookMux/NookMux/internal/i18n"
	passkeystore "github.com/NookMux/NookMux/internal/store/passkey"
	"github.com/NookMux/NookMux/pkg/jsonx"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// startNamedRegistration 以浏览器当前登录用户的身份开始 Passkey 注册，登记的设备名取 deviceName，返回
// 选项里的 challenge。
func startNamedRegistration(t *testing.T, browser *passkeyBrowser, deviceName string) string {
	t.Helper()

	body, err := jsonx.Marshal(map[string]string{"device_name": deviceName})
	require.NoError(t, err, "编码注册开始的请求体")
	return ceremonyChallengeOf(t, browser.post(t, passkeyRegisterBeginPath, body), "注册")
}

// assertPasskeyRegistrationFinishReturnsErrorWhenSessionCannotBeSaved Passkey 注册收尾保存不了会话：
// 取走仪式数据之后的那次保存失败，或者读完请求体之后清除设备名的那次保存失败，注册都以「无法创建 Passkey
// 凭证」回应并留下带原因的系统错误日志，凭据没有登记。会话存储恢复后重新开始注册即完成，登记的设备名
// 是注册开始时提交的。
func assertPasskeyRegistrationFinishReturnsErrorWhenSessionCannotBeSaved(t *testing.T, poisonOnBodyRead bool) {
	t.Helper()

	usePasskeySettings(t, 5)
	testsupport.InitTranslations(t)
	userID := testsupport.SeedUser(t, "passkey-register-session-"+strconv.FormatBool(poisonOnBodyRead), nil)
	browser := newPasskeyBrowser(t)
	browser.signIn(t, userID, false)
	logs := testsupport.CaptureSysError(t)
	authenticator := newSoftAuthenticator(t)
	const deviceName = "注册时登记的设备"

	challenge := startNamedRegistration(t, browser, deviceName)
	failureLog := "pop passkey registration session failed"
	if poisonOnBodyRead {
		browser.poison.OnBodyRead()
		failureLog = "clear passkey registration device name session failed"
	} else {
		browser.poison.AtRequestStart()
	}
	failed := browser.post(t, passkeyRegisterFinishPath, authenticator.attestation(t, challenge))
	testsupport.AssertAPIFailure(t, failed, i18n.MsgPasskeyCreateFailed)
	logtest.AssertSysErrorContains(t, logs, failureLog)
	logtest.AssertSysErrorContains(t, logs, testsupport.SessionSaveFailure)
	assert.Equal(t, int64(0), countPasskeys(t, userID), "保存不了会话时凭据不应登记")

	challenge = startNamedRegistration(t, browser, deviceName)
	testsupport.AssertAPISuccess(t, browser.post(t, passkeyRegisterFinishPath, authenticator.attestation(t, challenge)))
	credential, err := passkeystore.GetPasskeyByCredentialID(authenticator.credentialID)
	require.NoError(t, err, "读回登记的凭据")
	assert.Equal(t, deviceName, credential.DeviceName, "登记的设备名")
}

// assertPasskeyLoginFinishReturnsErrorWhenSessionCannotBeSaved Passkey 登录收尾取走仪式数据之后保存不了
// 会话：按登录状态异常回应并留下带原因的系统错误日志，不按数据库错误回应，登录不完成。会话存储恢复后照常登录。
func assertPasskeyLoginFinishReturnsErrorWhenSessionCannotBeSaved(t *testing.T) {
	t.Helper()

	usePasskeySettings(t, 5)
	testsupport.InitTranslations(t)
	userID := testsupport.SeedUser(t, "passkey-login-session", nil)
	authenticator := newSoftAuthenticator(t)
	seedAuthenticatorPasskey(t, userID, authenticator)
	browser := newPasskeyBrowser(t)
	logs := testsupport.CaptureSysError(t)

	challenge := startPasskeyLogin(t, browser)
	browser.poison.AtRequestStart()
	failed := browser.post(t, passkeyLoginFinishPath, authenticator.assertion(t, challenge, userID))
	testsupport.AssertAPIFailure(t, failed, i18n.MsgPasskeyStateInvalid)
	logtest.AssertSysErrorContains(t, logs, "pop passkey login session failed")
	logtest.AssertSysErrorContains(t, logs, testsupport.SessionSaveFailure)

	status := browser.get(t, passkeyStatusPath)
	if status.Success || status.Status != http.StatusUnauthorized {
		t.Fatalf("登录被拒后会话仍是登录态（状态码 %d，响应 %s）", status.Status, status.Body)
	}

	challenge = startPasskeyLogin(t, browser)
	testsupport.AssertAPISuccess(t, browser.post(t, passkeyLoginFinishPath, authenticator.assertion(t, challenge, userID)))
	assertPasskeyStatusIsReadable(t, browser, 1)
}

// assertPasskeyVerifyFinishReturnsErrorWhenSessionCannotBeSaved Passkey 安全验证收尾保存不了会话：取走仪式
// 数据之后的那次保存失败，或者校验通过后写入就绪标记的那次保存失败，验证都不以成功回应，分别按验证状态无效
// 与保存验证状态失败回应并留下带原因的系统错误日志。会话存储恢复后重新验证即通过。
func assertPasskeyVerifyFinishReturnsErrorWhenSessionCannotBeSaved(t *testing.T, poisonOnBodyRead bool) {
	t.Helper()

	usePasskeySettings(t, 5)
	testsupport.InitTranslations(t)
	userID := testsupport.SeedUser(t, "passkey-verify-session-"+strconv.FormatBool(poisonOnBodyRead), nil)
	authenticator := newSoftAuthenticator(t)
	seedAuthenticatorPasskey(t, userID, authenticator)
	browser := newPasskeyBrowser(t)
	browser.signIn(t, userID, false)
	logs := testsupport.CaptureSysError(t)

	failureLog, failureMessage := "pop passkey verify session failed", i18n.MsgSecureVerifyInvalidPasskeyState
	if poisonOnBodyRead {
		failureLog, failureMessage = "save passkey verify session failed", i18n.MsgPasskeySaveVerifyFailed
	}
	challenge := startPasskeyVerify(t, browser)
	if poisonOnBodyRead {
		browser.poison.OnBodyRead()
	} else {
		browser.poison.AtRequestStart()
	}
	failed := browser.post(t, passkeyVerifyFinishPath, authenticator.assertion(t, challenge, userID))
	testsupport.AssertAPIFailure(t, failed, failureMessage)
	logtest.AssertSysErrorContains(t, logs, failureLog)
	logtest.AssertSysErrorContains(t, logs, testsupport.SessionSaveFailure)

	challenge = startPasskeyVerify(t, browser)
	ok := browser.post(t, passkeyVerifyFinishPath, authenticator.assertion(t, challenge, userID))
	testsupport.AssertAPISuccess(t, ok)
	assert.Equal(t, testsupport.MessageOf(t, i18n.MsgPasskeyVerifyOK), ok.Message, "安全验证通过的提示")
}

// Passkey 注册收尾保存不了会话时不回应成功，凭据没有登记；失败的保存覆盖取走仪式数据与清除设备名两次。
func TestPasskeyRegistrationFinishReturnsErrorWhenSessionCannotBeSaved(t *testing.T) {
	openPasskeyTestDB(t)
	t.Run("取走仪式数据之后", func(t *testing.T) { assertPasskeyRegistrationFinishReturnsErrorWhenSessionCannotBeSaved(t, false) })
	t.Run("读取请求体之后", func(t *testing.T) { assertPasskeyRegistrationFinishReturnsErrorWhenSessionCannotBeSaved(t, true) })
}

// Passkey 登录收尾保存不了会话时不回应成功，登录不完成。
func TestPasskeyLoginFinishReturnsErrorWhenSessionCannotBeSaved(t *testing.T) {
	openPasskeyTestDB(t)
	assertPasskeyLoginFinishReturnsErrorWhenSessionCannotBeSaved(t)
}

// Passkey 安全验证收尾保存不了会话时不回应成功；失败的保存覆盖取走仪式数据与写入就绪标记两次。
func TestPasskeyVerifyFinishReturnsErrorWhenSessionCannotBeSaved(t *testing.T) {
	openPasskeyTestDB(t)
	t.Run("取走仪式数据之后", func(t *testing.T) { assertPasskeyVerifyFinishReturnsErrorWhenSessionCannotBeSaved(t, false) })
	t.Run("写入就绪标记", func(t *testing.T) { assertPasskeyVerifyFinishReturnsErrorWhenSessionCannotBeSaved(t, true) })
}
