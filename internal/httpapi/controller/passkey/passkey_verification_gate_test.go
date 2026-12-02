package passkeycontroller_test

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/NookMux/NookMux/internal/config/system"
	"github.com/NookMux/NookMux/internal/httpapi/controller/testsupport"
	"github.com/NookMux/NookMux/internal/i18n"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	logstore "github.com/NookMux/NookMux/internal/store/log"
	passkeystore "github.com/NookMux/NookMux/internal/store/passkey"
	twofastore "github.com/NookMux/NookMux/internal/store/twofa"
	userstore "github.com/NookMux/NookMux/internal/store/user"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// openPasskeyTestDB 用 SQLite 准备本包断言用到的表。
func openPasskeyTestDB(t *testing.T) {
	t.Helper()

	testsupport.OpenTestDB(t, &userstore.User{}, &passkeystore.PasskeyCredential{}, &twofastore.TwoFA{}, &twofastore.TwoFABackupCode{}, &logstore.Log{})
}

// usePasskeySettings 打开 Passkey 功能，把依赖方的 ID 与来源固定为 passkeyRPID / passkeyOrigin，每个用户
// 可绑定的凭据上限取 maxPasskeys；测试结束后复原设置。
func usePasskeySettings(t *testing.T, maxPasskeys int) {
	t.Helper()

	settings := system.GetPasskeySettings()
	previous := *settings
	t.Cleanup(func() { *settings = previous })
	settings.Enabled = true
	settings.RPID = passkeyRPID
	settings.Origins = passkeyOrigin
	settings.MaxPasskeysPerUser = maxPasskeys
}

// seedPasskey 为用户 userID 绑定一条 Passkey 凭据。
func seedPasskey(t *testing.T, userID int) {
	t.Helper()

	err := dbstore.DB.Model(&passkeystore.PasskeyCredential{}).Create(map[string]any{
		"user_id":          userID,
		"credential_id":    base64.StdEncoding.EncodeToString([]byte(fmt.Sprintf("credential-%d", userID))),
		"public_key":       "cHVibGljLWtleQ==",
		"attestation_type": "none",
	}).Error
	require.NoError(t, err, "写入 Passkey 凭据")
}

// seedAuthenticatorPasskey 把认证器 authenticator 的凭据登记到用户 userID 名下：尚未使用过，登记时间
// 与登记凭据的流程一样写入，取一小时前；返回登记时间。
func seedAuthenticatorPasskey(t *testing.T, userID int, authenticator *softAuthenticator) time.Time {
	t.Helper()

	createdAt := time.Now().Add(-time.Hour).Truncate(time.Second)
	err := dbstore.DB.Model(&passkeystore.PasskeyCredential{}).Create(map[string]any{
		"user_id":          userID,
		"credential_id":    base64.StdEncoding.EncodeToString(authenticator.credentialID),
		"public_key":       base64.StdEncoding.EncodeToString(authenticator.cosePublicKey(t)),
		"device_name":      "测试设备",
		"attestation_type": "none",
		"user_present":     true,
		"user_verified":    true,
		"created_at":       createdAt,
		"updated_at":       createdAt,
	}).Error
	require.NoError(t, err, "登记认证器的 Passkey 凭据")
	return createdAt
}

// countPasskeys 返回用户 userID 绑定的 Passkey 凭据条数。
func countPasskeys(t *testing.T, userID int) int64 {
	t.Helper()

	count, err := passkeystore.CountPasskeysByUserID(userID)
	require.NoError(t, err, "统计 Passkey 凭据")
	return count
}

// assertSysErrorContains 断言 logs 里有 contain 所指的系统错误日志。
func assertSysErrorContains(t *testing.T, logs *bytes.Buffer, contain string) {
	t.Helper()

	if !strings.Contains(logs.String(), contain) {
		t.Errorf("没有留下含 %q 的系统错误日志，日志：%s", contain, logs.String())
	}
}

// assertPasskeyRegisterBeginDoesNotSkipVerificationWhenPasskeyLookupFails 仅绑定 Passkey 的用户（未启用 2FA）
// 发起 Passkey 注册：未经 Passkey 方式的安全验证时被拒；读取 Passkey 出错时返回数据库错误并留下系统错误
// 日志，不按「没有 Passkey」放行；故障排除后仍须先通过验证，通过后照常开始注册。
func assertPasskeyRegisterBeginDoesNotSkipVerificationWhenPasskeyLookupFails(t *testing.T) {
	t.Helper()

	usePasskeySettings(t, 5)
	testsupport.InitTranslations(t)
	userID := testsupport.SeedUser(t, "passkey-register-begin-gate", nil)
	seedPasskey(t, userID)
	browser := newPasskeyBrowser(t)
	browser.signIn(t, userID, false)
	logs := testsupport.CaptureSysError(t)

	testsupport.AssertAPIFailure(t, browser.post(t, passkeyRegisterBeginPath, nil), i18n.MsgPasskeySecureRequired)

	stop := testsupport.FailReads(t, testsupport.NthReadOf(passkeyTable, 1))
	failed := browser.post(t, passkeyRegisterBeginPath, nil)
	stop()
	testsupport.AssertAPIFailure(t, failed, i18n.MsgDatabaseError)
	assertSysErrorContains(t, logs, "get passkey by user id failed")

	testsupport.AssertAPIFailure(t, browser.post(t, passkeyRegisterBeginPath, nil), i18n.MsgPasskeySecureRequired)
	browser.signIn(t, userID, true)
	startRegistration(t, browser)
}

// assertPasskeyRegisterFinishDoesNotSkipVerificationWhenPasskeyLookupFails Passkey 注册收尾同样受验证门槛约束：
// 读取 Passkey 出错时返回数据库错误并留下系统错误日志，注册不生效；故障排除后同一用户的注册照常完成。
func assertPasskeyRegisterFinishDoesNotSkipVerificationWhenPasskeyLookupFails(t *testing.T) {
	t.Helper()

	usePasskeySettings(t, 5)
	testsupport.InitTranslations(t)
	userID := testsupport.SeedUser(t, "passkey-register-finish-gate", nil)
	seedPasskey(t, userID)
	browser := newPasskeyBrowser(t)
	browser.signIn(t, userID, true)
	logs := testsupport.CaptureSysError(t)
	authenticator := newSoftAuthenticator(t)

	challenge := startRegistration(t, browser)
	stop := testsupport.FailReads(t, testsupport.NthReadOf(passkeyTable, 1))
	failed := browser.post(t, passkeyRegisterFinishPath, authenticator.attestation(t, challenge))
	stop()
	testsupport.AssertAPIFailure(t, failed, i18n.MsgDatabaseError)
	assertSysErrorContains(t, logs, "get passkey by user id failed")
	assert.Equal(t, int64(1), countPasskeys(t, userID), "注册被拒后用户绑定的凭据条数")

	challenge = startRegistration(t, browser)
	testsupport.AssertAPISuccess(t, browser.post(t, passkeyRegisterFinishPath, authenticator.attestation(t, challenge)))
	assert.Equal(t, int64(2), countPasskeys(t, userID), "注册完成后用户绑定的凭据条数")
}

// 注册开始与注册收尾都受安全验证门槛约束：读取 Passkey 出错时不跳过验证。
func TestPasskeyRegistrationDoesNotSkipVerificationWhenPasskeyLookupFails(t *testing.T) {
	openPasskeyTestDB(t)
	t.Run("注册开始", assertPasskeyRegisterBeginDoesNotSkipVerificationWhenPasskeyLookupFails)
	t.Run("注册收尾", assertPasskeyRegisterFinishDoesNotSkipVerificationWhenPasskeyLookupFails)
}

// passkeyStatusData 是 Passkey 状态接口的 data。
type passkeyStatusData struct {
	Count int `json:"count"`
}

// assertPasskeyStatusIsReadable 断言浏览器的会话已经登录：Passkey 状态接口返回成功，用户绑定的凭据有
// count 条。
func assertPasskeyStatusIsReadable(t *testing.T, browser *passkeyBrowser, count int) {
	t.Helper()

	response := browser.get(t, passkeyStatusPath)
	testsupport.AssertAPISuccess(t, response)
	var status passkeyStatusData
	testsupport.DecodeData(t, response, &status)
	assert.Equal(t, count, status.Count, "用户绑定的凭据条数")
}

// assertPasskeyLoginFinishReportsDatabaseErrorWhenCredentialLookupFails Passkey 登录收尾在断言通过签名校验之后
// 按凭证 ID 读回凭据出错：返回数据库错误并留下系统错误日志，登录不完成，凭据的最后使用时间与签名计数
// 保持不变；故障排除后同一凭据照常登录，这次登录只改最后使用时间与签名计数，登记时间与设备名沿用
// 原记录。
func assertPasskeyLoginFinishReportsDatabaseErrorWhenCredentialLookupFails(t *testing.T) {
	t.Helper()

	usePasskeySettings(t, 5)
	testsupport.InitTranslations(t)
	userID := testsupport.SeedUser(t, "passkey-login-lookup", nil)
	authenticator := newSoftAuthenticator(t)
	createdAt := seedAuthenticatorPasskey(t, userID, authenticator)
	browser := newPasskeyBrowser(t)
	logs := testsupport.CaptureSysError(t)

	// 登录收尾读两次凭据：先按断言里的凭证 ID 找到凭据与用户，签名校验通过后再读一次以更新使用记录
	challenge := startPasskeyLogin(t, browser)
	stop := testsupport.FailReads(t, testsupport.NthReadOf(passkeyTable, 2))
	failed := browser.post(t, passkeyLoginFinishPath, authenticator.assertion(t, challenge, userID))
	stop()
	testsupport.AssertAPIFailure(t, failed, i18n.MsgDatabaseError)
	assertSysErrorContains(t, logs, "get passkey by credential id failed")

	status := browser.get(t, passkeyStatusPath)
	if status.Success || status.Status != http.StatusUnauthorized {
		t.Fatalf("登录被拒后会话仍是登录态（状态码 %d，响应 %s）", status.Status, status.Body)
	}
	credential, err := passkeystore.GetPasskeyByCredentialID(authenticator.credentialID)
	require.NoError(t, err, "按凭证 ID 读回 Passkey 凭据")
	assert.Nil(t, credential.LastUsedAt, "登录被拒后最后使用时间不应更新")
	assert.Zero(t, credential.SignCount, "登录被拒后签名计数不应更新")
	assert.Equal(t, "测试设备", credential.DeviceName, "登录被拒后凭据应保持原样")

	// 登录断言通过签名校验后登录完成：凭据记下这次断言的签名计数，登记时间沿用原记录
	challenge = startPasskeyLogin(t, browser)
	assertion := authenticator.assertion(t, challenge, userID)
	testsupport.AssertAPISuccess(t, browser.post(t, passkeyLoginFinishPath, assertion))
	assertPasskeyStatusIsReadable(t, browser, 1)
	credential, err = passkeystore.GetPasskeyByCredentialID(authenticator.credentialID)
	require.NoError(t, err, "按凭证 ID 读回 Passkey 凭据")
	assert.NotNil(t, credential.LastUsedAt, "登录成功后应更新最后使用时间")
	assert.Equal(t, authenticator.signCount, credential.SignCount, "登录成功后签名计数应更新为断言里的计数")
	assert.True(t, credential.CreatedAt.Equal(createdAt), "登录后登记时间应沿用原记录：got %v, want %v", credential.CreatedAt, createdAt)
	assert.Equal(t, "测试设备", credential.DeviceName, "登录后设备名应沿用原记录")
}

// Passkey 登录收尾读回凭据出错时返回数据库错误，登录不完成。
func TestPasskeyLoginFinishReportsDatabaseErrorWhenCredentialLookupFails(t *testing.T) {
	openPasskeyTestDB(t)
	assertPasskeyLoginFinishReportsDatabaseErrorWhenCredentialLookupFails(t)
}
