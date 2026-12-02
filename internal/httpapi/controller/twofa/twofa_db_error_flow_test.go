package twofacontroller_test

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	secureverificationcontroller "github.com/NookMux/NookMux/internal/httpapi/controller/secure_verification"
	"github.com/NookMux/NookMux/internal/httpapi/controller/testsupport"
	twofacontroller "github.com/NookMux/NookMux/internal/httpapi/controller/twofa"
	"github.com/NookMux/NookMux/internal/i18n"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	logstore "github.com/NookMux/NookMux/internal/store/log"
	passkeystore "github.com/NookMux/NookMux/internal/store/passkey"
	twofastore "github.com/NookMux/NookMux/internal/store/twofa"
	userstore "github.com/NookMux/NookMux/internal/store/user"
	"github.com/gin-contrib/sessions"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// passkeyTable、backupCodeTable 是 Passkey 凭据表与两步验证备用码表名，故障注入按它们识别语句。
const (
	passkeyTable    = "passkey_credentials"
	backupCodeTable = "two_fa_backup_codes"
)

// openTwoFAFlowTestDB 用 SQLite 准备本文件断言用到的表。
func openTwoFAFlowTestDB(t *testing.T) {
	t.Helper()

	testsupport.OpenTestDB(t, &userstore.User{}, &twofastore.TwoFA{}, &twofastore.TwoFABackupCode{}, &passkeystore.PasskeyCredential{}, &logstore.Log{})
}

// seedPasskey 为用户 userID 绑定一条 Passkey 凭据。
func seedPasskey(t *testing.T, userID int) {
	t.Helper()

	err := dbstore.DB.Model(&passkeystore.PasskeyCredential{}).Create(map[string]any{
		"user_id":          userID,
		"credential_id":    "Y3JlZGVudGlhbA==",
		"public_key":       "cHVibGljLWtleQ==",
		"attestation_type": "none",
	}).Error
	require.NoError(t, err, "写入 Passkey 凭据")
}

// seedBackupCode 为已启用 2FA 的用户 userID 登记一枚未使用的备用码 TwoFATestBackupCode。
func seedBackupCode(t *testing.T, userID int) {
	t.Helper()

	testsupport.SeedTwoFA(t, userID, time.Time{})
	require.NoError(t, twofastore.CreateBackupCodes(userID, []string{testsupport.TwoFATestBackupCode}), "登记备用码")
}

// assertSysErrorContains 断言 logs 里有 contain 所指的系统错误日志。
func assertSysErrorContains(t *testing.T, logs *bytes.Buffer, contain string) {
	t.Helper()

	if !strings.Contains(logs.String(), contain) {
		t.Errorf("没有留下含 %q 的系统错误日志，日志：%s", contain, logs.String())
	}
}

// assertBackupCodeStaysUnused 断言数据库出错后 2FA 仍处于启用状态，备用码一枚都没有被核销。
func assertBackupCodeStaysUnused(t *testing.T, userID int) {
	t.Helper()

	if got, want := testsupport.CountEnabledTwoFA(t, userID), int64(1); got != want {
		t.Errorf("仍处于启用状态的 2FA 设置 = %d 条, want %d 条", got, want)
	}
	unused, err := twofastore.GetUnusedBackupCodeCount(userID)
	require.NoError(t, err, "统计未使用的备用码")
	assert.Equal(t, 1, unused, "未使用的备用码数量")
}

// callSetup2FA 以已登录用户 userID 的身份发起 2FA 设置。verified 是会话里已有的安全验证
// 字段，nil 表示用户此前没有通过安全验证。
func callSetup2FA(t *testing.T, userID int, verified map[string]any) testsupport.APIResponse {
	t.Helper()

	testsupport.InitTranslations(t)
	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.Use(sessions.Sessions("session", testsupport.NewCookieSessionStore()))
	router.Use(func(c *gin.Context) {
		session := sessions.Default(c)
		for key, value := range verified {
			session.Set(key, value)
		}
		_ = session.Save()
		c.Set("id", userID)
		c.Next()
	})
	router.POST("/api/user/self/2fa/setup", twofacontroller.Setup2FA)

	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/api/user/self/2fa/setup", nil))
	return testsupport.DecodeResponse(t, recorder)
}

// verifiedByPasskey 返回「用户 userID 刚以 Passkey 方式通过了 2FA 设置的安全验证」的会话字段。
func verifiedByPasskey(userID int) map[string]any {
	return map[string]any{
		secureverificationcontroller.SecureVerificationSessionKey:       time.Now().Unix(),
		secureverificationcontroller.SecureVerificationUserIDSessionKey: userID,
		secureverificationcontroller.SecureVerificationMethodSessionKey: secureverificationcontroller.SecureVerificationMethodPasskey,
		secureverificationcontroller.SecureVerificationScopeSessionKey:  secureverificationcontroller.Scope2FASetup,
	}
}

// twoFAStatusRequest 是已登录用户 userID 查询自己的 2FA 状态。
func twoFAStatusRequest(userID int) testsupport.Request {
	return testsupport.Request{
		Method: http.MethodGet,
		Target: "/api/user/self/2fa/status",
		Values: map[string]any{"id": userID},
	}
}

// twoFAStatus 是 2FA 状态接口的 data。
type twoFAStatus struct {
	Enabled              bool `json:"enabled"`
	Locked               bool `json:"locked"`
	BackupCodesRemaining *int `json:"backup_codes_remaining"`
}

// assertSetup2FAReportsDatabaseErrorWhenPasskeyLookupFails 发起 2FA 设置前按账户已有的认证因子
// 施加验证门槛。读取 Passkey 出错时返回数据库错误并留下系统错误日志，不按「没有 Passkey」
// 放行；故障排除后，没有任何因子的账户照常开始设置，已绑定 Passkey 的账户须以 Passkey
// 方式通过验证。
func assertSetup2FAReportsDatabaseErrorWhenPasskeyLookupFails(t *testing.T) {
	t.Helper()

	testsupport.InitTranslations(t)
	// 没有任何认证因子的账户：没有 2FA、Passkey 与口令。
	plainUserID := testsupport.SeedUser(t, "twofa-gate-plain", map[string]any{"password": ""})
	logs := testsupport.CaptureSysError(t)

	stop := testsupport.FailReads(t, testsupport.TableOf(passkeyTable))
	failed := callSetup2FA(t, plainUserID, nil)
	stop()
	testsupport.AssertAPIFailure(t, failed, i18n.MsgDatabaseError)
	assertSysErrorContains(t, logs, "get passkey by user id failed")

	testsupport.AssertAPISuccess(t, callSetup2FA(t, plainUserID, nil))

	passkeyUserID := testsupport.SeedUser(t, "twofa-gate-passkey", map[string]any{"password": ""})
	seedPasskey(t, passkeyUserID)
	testsupport.AssertAPIFailure(t, callSetup2FA(t, passkeyUserID, nil), i18n.MsgSecureVerifyRequired)
	testsupport.AssertAPISuccess(t, callSetup2FA(t, passkeyUserID, verifiedByPasskey(passkeyUserID)))
}

// assertDisable2FAReportsDatabaseErrorWhenBackupCodeLookupFails 以备用码禁用 2FA 时，读取或
// 核销备用码出错都返回数据库错误并留下系统错误日志，2FA 保持启用、备用码不被核销。
// 验证码错误（不是备用码格式的验证码、不匹配的备用码）仍按验证码错误回应，不留系统错误日志。
func assertDisable2FAReportsDatabaseErrorWhenBackupCodeLookupFails(t *testing.T) {
	t.Helper()

	testsupport.InitTranslations(t)
	userID := testsupport.SeedUser(t, "twofa-disable-backup", nil)
	seedBackupCode(t, userID)
	logs := testsupport.CaptureSysError(t)

	stop := testsupport.FailReads(t, testsupport.TableOf(backupCodeTable))
	failed := testsupport.Call(t, twofacontroller.Disable2FA, disableTwoFA(userID, testsupport.TwoFATestBackupCode))
	stop()
	testsupport.AssertAPIFailure(t, failed, i18n.MsgDatabaseError)
	assertSysErrorContains(t, logs, "validate 2fa code failed")
	assertBackupCodeStaysUnused(t, userID)

	stop = testsupport.FailUpdates(t, testsupport.TableOf(backupCodeTable))
	failed = testsupport.Call(t, twofacontroller.Disable2FA, disableTwoFA(userID, testsupport.TwoFATestBackupCode))
	stop()
	testsupport.AssertAPIFailure(t, failed, i18n.MsgDatabaseError)
	assertBackupCodeStaysUnused(t, userID)

	logs.Reset()
	for _, code := range []string{"000000", "ZZZZ9999"} {
		testsupport.AssertAPIFailure(t, testsupport.Call(t, twofacontroller.Disable2FA, disableTwoFA(userID, code)), i18n.MsgTwoFACodeInvalid)
	}
	assert.Empty(t, logs.String(), "验证码错误不应留下系统错误日志")
	assertBackupCodeStaysUnused(t, userID)
}

// assertVerify2FALoginReportsDatabaseErrorWhenBackupCodeLookupFails 登录时以备用码完成两步验证，
// 读取或核销备用码出错都返回数据库错误并留下系统错误日志，登录不完成、备用码不被核销。
// 验证码错误仍按验证码错误回应，不留系统错误日志。
func assertVerify2FALoginReportsDatabaseErrorWhenBackupCodeLookupFails(t *testing.T) {
	t.Helper()

	testsupport.InitTranslations(t)
	userID := testsupport.SeedUser(t, "twofa-login-backup", nil)
	seedBackupCode(t, userID)
	logs := testsupport.CaptureSysError(t)

	stop := testsupport.FailReads(t, testsupport.TableOf(backupCodeTable))
	failed := callVerify2FALogin(t, userID, testsupport.TwoFATestBackupCode)
	stop()
	testsupport.AssertAPIFailure(t, failed, i18n.MsgDatabaseError)
	assertSysErrorContains(t, logs, "validate 2fa code failed")
	assertBackupCodeStaysUnused(t, userID)

	stop = testsupport.FailUpdates(t, testsupport.TableOf(backupCodeTable))
	failed = callVerify2FALogin(t, userID, testsupport.TwoFATestBackupCode)
	stop()
	testsupport.AssertAPIFailure(t, failed, i18n.MsgDatabaseError)
	assertBackupCodeStaysUnused(t, userID)

	logs.Reset()
	for _, code := range []string{"000000", "ZZZZ9999"} {
		testsupport.AssertAPIFailure(t, callVerify2FALogin(t, userID, code), i18n.MsgTwoFACodeInvalid)
	}
	assert.Empty(t, logs.String(), "验证码错误不应留下系统错误日志")
	assertBackupCodeStaysUnused(t, userID)
}

// assertGet2FAStatusReportsDatabaseErrorWhenBackupCodeCountFails 已启用 2FA 的用户查询 2FA 状态时，
// 统计剩余备用码出错就返回数据库错误并留下系统错误日志，不返回缺少字段的成功响应；
// 故障排除后照常返回剩余备用码数量。
func assertGet2FAStatusReportsDatabaseErrorWhenBackupCodeCountFails(t *testing.T) {
	t.Helper()

	testsupport.InitTranslations(t)
	userID := testsupport.SeedUser(t, "twofa-status-backup", nil)
	seedBackupCode(t, userID)
	logs := testsupport.CaptureSysError(t)

	stop := testsupport.FailReads(t, testsupport.CountOf(backupCodeTable))
	failed := testsupport.Call(t, twofacontroller.Get2FAStatus, twoFAStatusRequest(userID))
	stop()
	testsupport.AssertAPIFailure(t, failed, i18n.MsgDatabaseError)
	assertSysErrorContains(t, logs, "get unused backup code count failed")

	ok := testsupport.Call(t, twofacontroller.Get2FAStatus, twoFAStatusRequest(userID))
	testsupport.AssertAPISuccess(t, ok)
	var status twoFAStatus
	testsupport.DecodeData(t, ok, &status)
	remaining := 1
	assert.Equal(t, twoFAStatus{Enabled: true, BackupCodesRemaining: &remaining}, status)
}

func TestSetup2FAReportsDatabaseErrorWhenPasskeyLookupFails(t *testing.T) {
	openTwoFAFlowTestDB(t)
	assertSetup2FAReportsDatabaseErrorWhenPasskeyLookupFails(t)
}

func TestDisable2FAReportsDatabaseErrorWhenBackupCodeLookupFails(t *testing.T) {
	openTwoFAFlowTestDB(t)
	assertDisable2FAReportsDatabaseErrorWhenBackupCodeLookupFails(t)
}

func TestVerify2FALoginReportsDatabaseErrorWhenBackupCodeLookupFails(t *testing.T) {
	openTwoFAFlowTestDB(t)
	assertVerify2FALoginReportsDatabaseErrorWhenBackupCodeLookupFails(t)
}

func TestGet2FAStatusReportsDatabaseErrorWhenBackupCodeCountFails(t *testing.T) {
	openTwoFAFlowTestDB(t)
	assertGet2FAStatusReportsDatabaseErrorWhenBackupCodeCountFails(t)
}
