package passkeycontroller_test

import (
	"crypto/ecdsa"
	"net/http"
	"strconv"
	"testing"

	"github.com/NookMux/NookMux/internal/common"
	"github.com/NookMux/NookMux/internal/common/logtest"
	"github.com/NookMux/NookMux/internal/httpapi/controller/testsupport"
	"github.com/NookMux/NookMux/internal/i18n"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	passkeystore "github.com/NookMux/NookMux/internal/store/passkey"
	userstore "github.com/NookMux/NookMux/internal/store/user"
	"github.com/NookMux/NookMux/pkg/jsonx"
	"github.com/go-webauthn/webauthn/protocol"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm/clause"
)

// passkeyUsersTable 是用户表名，故障注入按它识别语句。
const passkeyUsersTable = "users"

// setUserStatus 写入用户 userID 的状态。
func setUserStatus(t *testing.T, userID, status int) {
	t.Helper()

	require.NoError(t, dbstore.DB.Model(&userstore.User{}).Where(clause.Eq{Column: clause.Column{Name: "id"}, Value: userID}).Update("status", status).Error, "写入用户状态")
}

// assertPasskeyNotLoggedIn 断言浏览器 b 的会话仍是未登录。refused 是刚被拒绝的那次登录收尾的响应，用在失败信息里。
func assertPasskeyNotLoggedIn(t *testing.T, b *passkeyBrowser, refused testsupport.APIResponse) {
	t.Helper()

	status := b.get(t, passkeyStatusPath)
	if status.Success || status.Status != http.StatusUnauthorized {
		t.Fatalf("登录被拒（响应 %s）后会话仍是登录态（状态码 %d，响应 %s）", refused.Body, status.Status, status.Body)
	}
}

// assertPasskeyUsageUnchanged 断言认证器 authenticator 登记的凭据没有记下任何使用：最后使用时间为空，签名计数为 0。
func assertPasskeyUsageUnchanged(t *testing.T, authenticator *softAuthenticator) {
	t.Helper()

	credential, err := passkeystore.GetPasskeyByCredentialID(authenticator.credentialID)
	require.NoError(t, err, "按凭证 ID 读回 Passkey 凭据")
	assert.Nil(t, credential.LastUsedAt, "登录被拒后最后使用时间不应更新")
	assert.Zero(t, credential.SignCount, "登录被拒后签名计数不应更新")
}

// assertionWithUserHandle 返回登录收尾的请求体：断言由 authenticator 针对 challenge 签名，签名计数照常加一，
// userHandle 取 handle。
func assertionWithUserHandle(t *testing.T, authenticator *softAuthenticator, challenge, handle string) []byte {
	t.Helper()

	var assertion protocol.CredentialAssertionResponse
	require.NoError(t, jsonx.Unmarshal(authenticator.assertion(t, challenge, 0), &assertion), "解析登录断言")
	assertion.AssertionResponse.UserHandle = protocol.URLEncodedBase64(handle)
	body, err := jsonx.Marshal(assertion)
	require.NoError(t, err, "编码登录断言")
	return body
}

// assertPasskeyLoginFinishRejectsDisabledUserAfterVerification 已被禁用的用户用自己的 Passkey 登录：断言通过签名校验之后
// 回应用户已被禁用，不记系统错误日志，登录不完成，凭据的使用记录不变；用户恢复启用后同一凭据照常登录。
func assertPasskeyLoginFinishRejectsDisabledUserAfterVerification(t *testing.T) {
	t.Helper()

	usePasskeySettings(t, 5)
	testsupport.InitTranslations(t)
	userID := testsupport.SeedUser(t, "passkey-login-disabled", nil)
	authenticator := newSoftAuthenticator(t)
	seedAuthenticatorPasskey(t, userID, authenticator)
	browser := newPasskeyBrowser(t)
	logs := testsupport.CaptureSysError(t)
	setUserStatus(t, userID, common.UserStatusDisabled)

	challenge := startPasskeyLogin(t, browser)
	refused := browser.post(t, passkeyLoginFinishPath, authenticator.assertion(t, challenge, userID))
	testsupport.AssertAPIFailure(t, refused, i18n.MsgPasskeyUserDisabled)
	assert.Empty(t, logs.String(), "用户已被禁用是拒绝登录的原因，不是系统错误")
	assertPasskeyNotLoggedIn(t, browser, refused)
	assertPasskeyUsageUnchanged(t, authenticator)

	setUserStatus(t, userID, common.UserStatusEnabled)
	challenge = startPasskeyLogin(t, browser)
	testsupport.AssertAPISuccess(t, browser.post(t, passkeyLoginFinishPath, authenticator.assertion(t, challenge, userID)))
	assertPasskeyStatusIsReadable(t, browser, 1)
}

// assertPasskeyLoginFinishRejectsMismatchingUserHandle 登录断言里的 userHandle 不是凭据所属用户的 ID：回应用户句柄与
// 凭证不匹配，不记系统错误日志，登录不完成，凭据的使用记录不变。
func assertPasskeyLoginFinishRejectsMismatchingUserHandle(t *testing.T) {
	t.Helper()

	usePasskeySettings(t, 5)
	testsupport.InitTranslations(t)
	userID := testsupport.SeedUser(t, "passkey-login-handle", nil)
	authenticator := newSoftAuthenticator(t)
	seedAuthenticatorPasskey(t, userID, authenticator)
	browser := newPasskeyBrowser(t)

	handles := map[string]string{
		"另一个用户的 ID":   strconv.Itoa(userID + 1000),
		"不是用户 ID 的文字": "not-a-user-id",
	}
	for name, handle := range handles {
		t.Run(name, func(t *testing.T) {
			logs := testsupport.CaptureSysError(t)
			challenge := startPasskeyLogin(t, browser)
			refused := browser.post(t, passkeyLoginFinishPath, assertionWithUserHandle(t, authenticator, challenge, handle))
			testsupport.AssertAPIFailure(t, refused, i18n.MsgPasskeyUserHandleMismatch)
			assert.Empty(t, logs.String(), "userHandle 与凭据所属用户不一致是拒绝登录的原因，不是系统错误")
			assertPasskeyNotLoggedIn(t, browser, refused)
			assertPasskeyUsageUnchanged(t, authenticator)
		})
	}
}

// assertPasskeyLoginFinishSeparatesUserLookupFailureFromSystemFailure 登录收尾按凭证 ID 找到凭据之后读取凭据所属的用户：
// 读取被数据库拒绝时回应数据库错误并留下带原因的系统错误日志，不回应用户信息获取失败或用户已被禁用，登录不完成，
// 凭据的使用记录不变；故障排除后同一凭据照常登录。
func assertPasskeyLoginFinishSeparatesUserLookupFailureFromSystemFailure(t *testing.T) {
	t.Helper()

	usePasskeySettings(t, 5)
	testsupport.InitTranslations(t)
	userID := testsupport.SeedUser(t, "passkey-login-user-info", nil)
	authenticator := newSoftAuthenticator(t)
	seedAuthenticatorPasskey(t, userID, authenticator)
	browser := newPasskeyBrowser(t)
	logs := testsupport.CaptureSysError(t)

	challenge := startPasskeyLogin(t, browser)
	stop := testsupport.FailReads(t, testsupport.TableOf(passkeyUsersTable))
	refused := browser.post(t, passkeyLoginFinishPath, authenticator.assertion(t, challenge, userID))
	stop()
	testsupport.AssertAPIFailure(t, refused, i18n.MsgDatabaseError)
	logtest.AssertSysErrorContains(t, logs, "finish passkey login failed")
	logtest.AssertSysErrorContains(t, logs, testsupport.FaultError.Error())
	assertPasskeyNotLoggedIn(t, browser, refused)
	assertPasskeyUsageUnchanged(t, authenticator)

	challenge = startPasskeyLogin(t, browser)
	testsupport.AssertAPISuccess(t, browser.post(t, passkeyLoginFinishPath, authenticator.assertion(t, challenge, userID)))
	assertPasskeyStatusIsReadable(t, browser, 1)
}

// assertPasskeyLoginFinishDoesNotDiscloseDisabledUserBeforeVerification 已被禁用的用户名下登记的凭据收到一把没有通过
// 签名校验的断言：登录被拒，回应用户可见的校验未通过提示，与启用中的用户收到同一把断言时相同，不说明该用户已被
// 禁用，也不按数据库错误回应。
func assertPasskeyLoginFinishDoesNotDiscloseDisabledUserBeforeVerification(t *testing.T) {
	t.Helper()

	usePasskeySettings(t, 5)
	testsupport.InitTranslations(t)
	disabledUserID := testsupport.SeedUser(t, "passkey-login-forged", nil)
	disabledAuthenticator := newSoftAuthenticator(t)
	seedAuthenticatorPasskey(t, disabledUserID, disabledAuthenticator)
	setUserStatus(t, disabledUserID, common.UserStatusDisabled)
	enabledUserID := testsupport.SeedUser(t, "passkey-login-forged-enabled", nil)
	enabledAuthenticator := newSoftAuthenticator(t)
	seedAuthenticatorPasskey(t, enabledUserID, enabledAuthenticator)
	browser := newPasskeyBrowser(t)

	// 每一把断言都报出登记在用户名下的凭证 ID，却由另一位用户的密钥签名，通不过签名校验
	owners := map[string]struct {
		userID        int
		authenticator *softAuthenticator
		otherKey      *ecdsa.PrivateKey
	}{
		"已被禁用的用户": {disabledUserID, disabledAuthenticator, enabledAuthenticator.key},
		"启用中的用户":  {enabledUserID, enabledAuthenticator, disabledAuthenticator.key},
	}
	responses := map[string]testsupport.APIResponse{}
	for name, owner := range owners {
		forged := &softAuthenticator{key: owner.otherKey, credentialID: owner.authenticator.credentialID}
		challenge := startPasskeyLogin(t, browser)
		responses[name] = browser.post(t, passkeyLoginFinishPath, forged.assertion(t, challenge, owner.userID))
	}

	for name, response := range responses {
		if response.Success {
			t.Fatalf("%s名下的凭据收到没有通过签名校验的断言却登录成功（响应 %s）", name, response.Body)
		}
		assert.NotContains(t, response.Message, "禁用", "%s名下的凭据被拒时的回应", name)
		testsupport.AssertAPIFailure(t, response, i18n.MsgPasskeyVerifyFailed)
	}
	assert.Equal(t, responses["启用中的用户"].Message, responses["已被禁用的用户"].Message, "没有通过签名校验的断言得到同一种回应")
	assertPasskeyNotLoggedIn(t, browser, responses["已被禁用的用户"])
}

// Passkey 登录收尾对已被禁用的用户在断言通过签名校验之后回应用户已被禁用，不记系统错误日志。
func TestPasskeyLoginFinishRejectsDisabledUserAfterVerification(t *testing.T) {
	openPasskeyTestDB(t)
	assertPasskeyLoginFinishRejectsDisabledUserAfterVerification(t)
}

// Passkey 登录收尾对 userHandle 与凭据所属用户不一致的断言回应用户句柄与凭证不匹配，不记系统错误日志。
func TestPasskeyLoginFinishRejectsMismatchingUserHandle(t *testing.T) {
	openPasskeyTestDB(t)
	assertPasskeyLoginFinishRejectsMismatchingUserHandle(t)
}

// Passkey 登录收尾读取凭据所属用户被数据库拒绝时回应数据库错误并留下带原因的系统错误日志。
func TestPasskeyLoginFinishSeparatesUserLookupFailureFromSystemFailure(t *testing.T) {
	openPasskeyTestDB(t)
	assertPasskeyLoginFinishSeparatesUserLookupFailureFromSystemFailure(t)
}

// Passkey 登录收尾不会在签名校验之前说明用户已被禁用。
func TestPasskeyLoginFinishDoesNotDiscloseDisabledUserBeforeVerification(t *testing.T) {
	openPasskeyTestDB(t)
	assertPasskeyLoginFinishDoesNotDiscloseDisabledUserBeforeVerification(t)
}
