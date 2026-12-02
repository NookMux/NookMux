package secureverificationcontroller_test

import (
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

// verifyTwoFAHistory 是通用安全验证收到验证码之前账户 2FA 的状态。
type verifyTwoFAHistory struct {
	// name 用在用例名里，tag 用在用户名里。
	name string
	tag  string
	// seed 为用户 userID 启用 2FA、登记一枚未使用的备用码，并写入该状态下的失败次数与锁定截止时间。
	seed func(t *testing.T, userID int)
}

// verifyTwoFAHistories 是两种此前状态：失败次数差一次就到上限、锁定已到期（失败次数仍是上限，锁定截止
// 时间已过）。
var verifyTwoFAHistories = []verifyTwoFAHistory{
	{
		name: "失败次数差一次到上限",
		tag:  "almost",
		seed: func(t *testing.T, userID int) {
			seedBackupCode(t, userID)
			require.NoError(t, dbstore.DB.Model(&twofastore.TwoFA{}).Where("user_id = ?", userID).
				Updates(map[string]any{"failed_attempts": security.MaxFailAttempts - 1}).Error, "写入失败次数")
		},
	},
	{
		name: "锁定已到期",
		tag:  "expired",
		seed: func(t *testing.T, userID int) {
			testsupport.SeedTwoFA(t, userID, time.Now().Add(-time.Minute))
			require.NoError(t, twofastore.CreateBackupCodes(userID, []string{testsupport.TwoFATestBackupCode}), "登记备用码")
		},
	},
}

// openUniversalVerifyAcceptTestDB 用 SQLite 准备本文件断言用到的表。
func openUniversalVerifyAcceptTestDB(t *testing.T) {
	t.Helper()

	testsupport.OpenTestDB(t, &userstore.User{}, &passkeystore.PasskeyCredential{}, &twofastore.TwoFA{}, &twofastore.TwoFABackupCode{}, &logstore.Log{})
}

// verifiedState 是通用安全验证接口的 data。
type verifiedState struct {
	Verified  bool  `json:"verified"`
	ExpiresAt int64 `json:"expires_at"`
}

// verifyBy2FAWithSession 以已登录用户 userID 的身份用 2FA 方式提交 code 做通用安全验证，返回响应，
// 以及这次请求之后会话里是否留有该用户以 2FA 方式通过的安全验证。处理器可以多次保存会话，响应里
// 同名 cookie 以最后一个为准：带上它再读一次会话。
func verifyBy2FAWithSession(t *testing.T, userID int, code string) (testsupport.APIResponse, bool) {
	t.Helper()

	testsupport.InitTranslations(t)
	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.Use(sessions.Sessions("session", testsupport.NewCookieSessionStore()))
	router.Use(func(c *gin.Context) {
		c.Set("id", userID)
		c.Next()
	})
	router.POST("/verify", secureverificationcontroller.UniversalVerify)
	router.GET("/session", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{
			"success": true,
			"message": "",
			"data": gin.H{
				"by_2fa": secureverificationcontroller.HasSecureVerificationMethodForUser(c, userID, secureverificationcontroller.SecureVerificationMethod2FA),
			},
		})
	})

	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/verify", strings.NewReader(universalVerifyBody("2fa", code))))
	response := testsupport.DecodeResponse(t, recorder)

	latest := map[string]*http.Cookie{}
	for _, cookie := range recorder.Result().Cookies() {
		latest[cookie.Name] = cookie
	}
	probe := httptest.NewRequest(http.MethodGet, "/session", nil)
	for _, cookie := range latest {
		probe.AddCookie(cookie)
	}
	state := httptest.NewRecorder()
	router.ServeHTTP(state, probe)
	var current struct {
		By2FA bool `json:"by_2fa"`
	}
	testsupport.DecodeData(t, testsupport.DecodeResponse(t, state), &current)
	return response, current.By2FA
}

// assertTwoFARecordInUse 断言验证通过之后用户 userID 的 2FA 仍启用：失败次数清零、没有锁定截止时间，
// 记下了最后使用时间。
func assertTwoFARecordInUse(t *testing.T, userID int) {
	t.Helper()

	record := loadTwoFARecord(t, userID)
	assert.True(t, record.IsEnabled, "验证通过之后 2FA 应保持启用")
	assert.Zero(t, record.FailedAttempts, "验证通过之后失败次数应清零")
	assert.Nil(t, record.LockedUntil, "验证通过之后不应有锁定截止时间")
	require.NotNil(t, record.LastUsedAt, "验证通过之后应记下最后使用时间")
}

// assertUniversalVerifyAcceptsTheRightCode 用 2FA 做通用安全验证时提交正确的验证码：回应验证成功，有效期是
// 一个验证窗口，会话里留下 2FA 方式的安全验证；TOTP 不核销备用码，备用码核销后同一枚再次提交不通过。
func assertUniversalVerifyAcceptsTheRightCode(t *testing.T, history verifyTwoFAHistory, code verifyTwoFACode) {
	t.Helper()

	testsupport.InitTranslations(t)
	userID := testsupport.SeedUser(t, "verify-ok-"+history.tag+"-"+code.tag, nil)
	history.seed(t, userID)
	logs := testsupport.CaptureSysError(t)
	right := code.right(t)
	before := time.Now().Unix()

	response, by2FA := verifyBy2FAWithSession(t, userID, right)
	if !response.Success {
		t.Fatalf("以正确的%s验证码做通用安全验证失败（响应 %s）", code.name, response.Body)
	}
	assert.Equal(t, testsupport.MessageOf(t, i18n.MsgSecureVerifySuccess), response.Message, "验证成功的提示")
	var state verifiedState
	testsupport.DecodeData(t, response, &state)
	assert.True(t, state.Verified, "验证结果")
	timeout := int64(secureverificationcontroller.SecureVerificationTimeout)
	assert.GreaterOrEqual(t, state.ExpiresAt, before+timeout, "验证有效期不应早于发起时刻加一个窗口")
	assert.LessOrEqual(t, state.ExpiresAt, time.Now().Unix()+timeout, "验证有效期不应晚于回应时刻加一个窗口")
	assert.True(t, by2FA, "验证通过后会话应留有 2FA 方式的安全验证")
	assertTwoFARecordInUse(t, userID)

	if code.tag != "backup" {
		assert.Equal(t, 1, unusedBackupCodes(t, userID), "以 TOTP 验证不核销备用码")
		assert.Empty(t, logs.String(), "正确的验证码通过校验不应留下系统错误日志")
		return
	}
	assert.Zero(t, unusedBackupCodes(t, userID), "验证用掉的备用码应被核销")

	replay, replayBy2FA := verifyBy2FAWithSession(t, userID, right)
	testsupport.AssertAPIFailure(t, replay, i18n.MsgSecureVerifyFailed)
	assert.False(t, replayBy2FA, "已核销的备用码再次提交不应通过验证")
	assert.Empty(t, logs.String(), "正确的验证码通过校验不应留下系统错误日志")
}

// 正确的验证码通过通用安全验证并留下验证态；两种验证码、两种此前状态各一遍。
func TestUniversalVerifyAcceptsTheRightTwoFACode(t *testing.T) {
	openUniversalVerifyAcceptTestDB(t)
	for _, history := range verifyTwoFAHistories {
		for _, code := range verifyTwoFACodes {
			t.Run(history.name+"/"+code.name, func(t *testing.T) {
				assertUniversalVerifyAcceptsTheRightCode(t, history, code)
			})
		}
	}
}
