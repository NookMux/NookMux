package secureverificationcontroller_test

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	secureverificationcontroller "github.com/NookMux/NookMux/internal/httpapi/controller/secure_verification"
	"github.com/NookMux/NookMux/internal/httpapi/controller/testsupport"
	"github.com/NookMux/NookMux/internal/i18n"
	"github.com/NookMux/NookMux/internal/infra/security"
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

// openSecureVerifyFlowTestDB 用 SQLite 准备本文件断言用到的表。
func openSecureVerifyFlowTestDB(t *testing.T) {
	t.Helper()

	testsupport.OpenTestDB(t, &userstore.User{}, &passkeystore.PasskeyCredential{}, &twofastore.TwoFA{}, &twofastore.TwoFABackupCode{}, &logstore.Log{})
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

// unusedBackupCodes 返回用户 userID 未被核销的备用码数量。
func unusedBackupCodes(t *testing.T, userID int) int {
	t.Helper()

	count, err := twofastore.GetUnusedBackupCodeCount(userID)
	require.NoError(t, err, "统计未使用的备用码")
	return count
}

// callWithSession 以已登录用户 userID 的身份经带 cookie 会话存储的路由调用 handler。
// 验证通过时处理器要写会话，路由必须带会话存储。
func callWithSession(t *testing.T, userID int, method, target, body string, handler gin.HandlerFunc) testsupport.APIResponse {
	t.Helper()

	testsupport.InitTranslations(t)
	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.Use(sessions.Sessions("session", testsupport.NewCookieSessionStore()))
	router.Use(func(c *gin.Context) {
		c.Set("id", userID)
		c.Next()
	})
	router.Handle(method, target, handler)

	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, httptest.NewRequest(method, target, strings.NewReader(body)))
	return testsupport.DecodeResponse(t, recorder)
}

// universalVerifyBody 是通用安全验证接口的请求体：以 method 方式提交 code。
func universalVerifyBody(method, code string) string {
	return fmt.Sprintf("{%q:%q,%q:%q}", "method", method, "code", code)
}

// assertUniversalVerifyReturnsDatabaseErrorWhenPasskeyLookupFails 以 passkey 方式做通用安全验证时，
// 读取 Passkey 出错就返回数据库错误并留下系统错误日志，不按「未启用 Passkey」回应；故障排除后，
// 已绑定 Passkey 的账户走到后续的 WebAuthn 校验，没有绑定 Passkey 的账户按「未启用 Passkey」回应。
func assertUniversalVerifyReturnsDatabaseErrorWhenPasskeyLookupFails(t *testing.T) {
	t.Helper()

	testsupport.InitTranslations(t)
	passkeyUserID := testsupport.SeedUser(t, "verify-passkey-owner", nil)
	seedPasskey(t, passkeyUserID)
	logs := testsupport.CaptureSysError(t)

	stop := testsupport.FailReads(t, testsupport.TableOf(passkeyTable))
	failed := callWithSession(t, passkeyUserID, http.MethodPost, "/verify", universalVerifyBody("passkey", ""), secureverificationcontroller.UniversalVerify)
	stop()
	testsupport.AssertAPIFailure(t, failed, i18n.MsgDatabaseError)
	assertSysErrorContains(t, logs, "get passkey by user id failed")

	response := callWithSession(t, passkeyUserID, http.MethodPost, "/verify", universalVerifyBody("passkey", ""), secureverificationcontroller.UniversalVerify)
	testsupport.AssertAPIFailure(t, response, i18n.MsgSecureVerifyPasskeyRequired)

	plainUserID := testsupport.SeedUser(t, "verify-passkey-none", nil)
	response = callWithSession(t, plainUserID, http.MethodPost, "/verify", universalVerifyBody("passkey", ""), secureverificationcontroller.UniversalVerify)
	testsupport.AssertAPIFailure(t, response, i18n.MsgSecureVerifyPasskeyNotEnabled)
}

// assertUniversalVerifyPasswordIgnoresPasskeyTable 以口令方式做通用安全验证不读取 Passkey：
// Passkey 表上的读取故障不影响它通过。
func assertUniversalVerifyPasswordIgnoresPasskeyTable(t *testing.T) {
	t.Helper()

	testsupport.InitTranslations(t)
	const password = "verify-password"
	hash, err := security.Password2Hash(password)
	require.NoError(t, err, "生成口令哈希")
	userID := testsupport.SeedUser(t, "verify-password", map[string]any{"password": hash})

	stop := testsupport.FailReads(t, testsupport.TableOf(passkeyTable))
	defer stop()
	body := fmt.Sprintf("{%q:%q,%q:%q}", "method", "password", "password", password)
	testsupport.AssertAPISuccess(t, callWithSession(t, userID, http.MethodPost, "/verify", body, secureverificationcontroller.UniversalVerify))
}

// assertUniversalVerifyReturnsDatabaseErrorWhenBackupCodeLookupFails 以 2FA 方式做通用安全验证时，
// 读取或核销备用码出错都返回数据库错误并留下系统错误日志，验证不通过、备用码不被核销。
// 验证码错误（不是备用码格式的验证码、不匹配的备用码）仍按验证失败回应，不留系统错误日志。
func assertUniversalVerifyReturnsDatabaseErrorWhenBackupCodeLookupFails(t *testing.T) {
	t.Helper()

	testsupport.InitTranslations(t)
	userID := testsupport.SeedUser(t, "verify-backup", nil)
	seedBackupCode(t, userID)
	logs := testsupport.CaptureSysError(t)

	stop := testsupport.FailReads(t, testsupport.TableOf(backupCodeTable))
	failed := callWithSession(t, userID, http.MethodPost, "/verify", universalVerifyBody("2fa", testsupport.TwoFATestBackupCode), secureverificationcontroller.UniversalVerify)
	stop()
	testsupport.AssertAPIFailure(t, failed, i18n.MsgDatabaseError)
	assertSysErrorContains(t, logs, "validate 2fa code failed")
	assert.Equal(t, 1, unusedBackupCodes(t, userID), "未使用的备用码数量")

	stop = testsupport.FailUpdates(t, testsupport.TableOf(backupCodeTable))
	failed = callWithSession(t, userID, http.MethodPost, "/verify", universalVerifyBody("2fa", testsupport.TwoFATestBackupCode), secureverificationcontroller.UniversalVerify)
	stop()
	testsupport.AssertAPIFailure(t, failed, i18n.MsgDatabaseError)
	assert.Equal(t, 1, unusedBackupCodes(t, userID), "未使用的备用码数量")

	logs.Reset()
	for _, code := range []string{"000000", "ZZZZ9999"} {
		response := callWithSession(t, userID, http.MethodPost, "/verify", universalVerifyBody("2fa", code), secureverificationcontroller.UniversalVerify)
		testsupport.AssertAPIFailure(t, response, i18n.MsgSecureVerifyFailed)
	}
	assert.Empty(t, logs.String(), "验证码错误不应留下系统错误日志")
}

func TestUniversalVerifyReturnsDatabaseErrorWhenPasskeyLookupFails(t *testing.T) {
	openSecureVerifyFlowTestDB(t)
	assertUniversalVerifyReturnsDatabaseErrorWhenPasskeyLookupFails(t)
}

func TestUniversalVerifyPasswordIgnoresPasskeyTable(t *testing.T) {
	openSecureVerifyFlowTestDB(t)
	assertUniversalVerifyPasswordIgnoresPasskeyTable(t)
}

func TestUniversalVerifyReturnsDatabaseErrorWhenBackupCodeLookupFails(t *testing.T) {
	openSecureVerifyFlowTestDB(t)
	assertUniversalVerifyReturnsDatabaseErrorWhenBackupCodeLookupFails(t)
}
