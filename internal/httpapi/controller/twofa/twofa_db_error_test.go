package twofacontroller_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/NookMux/NookMux/internal/httpapi/controller/testsupport"
	twofacontroller "github.com/NookMux/NookMux/internal/httpapi/controller/twofa"
	"github.com/NookMux/NookMux/internal/i18n"
	"github.com/NookMux/NookMux/internal/infra/security"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	logstore "github.com/NookMux/NookMux/internal/store/log"
	twofastore "github.com/NookMux/NookMux/internal/store/twofa"
	userstore "github.com/NookMux/NookMux/internal/store/user"
	"github.com/gin-contrib/sessions"
	"github.com/gin-gonic/gin"
)

// openTwoFATestDB 用 SQLite 准备本文件断言用到的表。
func openTwoFATestDB(t *testing.T) {
	t.Helper()

	testsupport.OpenTestDB(t, &userstore.User{}, &twofastore.TwoFA{}, &twofastore.TwoFABackupCode{}, &logstore.Log{})
}

// callVerify2FALogin 以等待完成两步验证的登录会话提交 code。
func callVerify2FALogin(t *testing.T, userID int, code string) testsupport.APIResponse {
	t.Helper()

	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.Use(sessions.Sessions("session", testsupport.NewCookieSessionStore()))
	router.Use(func(c *gin.Context) {
		session := sessions.Default(c)
		session.Set("pending_user_id", userID)
		session.Set("pending_2fa_set_at", time.Now().Unix())
		_ = session.Save()
		c.Next()
	})
	router.POST("/api/user/login/2fa", twofacontroller.Verify2FALogin)

	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/api/user/login/2fa", strings.NewReader(codeBody(code))))
	return testsupport.DecodeResponse(t, recorder)
}

// codeBody 是只带验证码的请求体。
func codeBody(code string) string {
	return fmt.Sprintf("{%q:%q}", "code", code)
}

// disableTwoFA 以已登录用户 userID 的身份提交 code 禁用 2FA。
func disableTwoFA(userID int, code string) testsupport.Request {
	return testsupport.Request{
		Method: http.MethodPost,
		Target: "/api/user/self/2fa/disable",
		Body:   codeBody(code),
		Values: map[string]any{"id": userID},
	}
}

// regenerateBackupCodes 以已登录用户 userID 的身份提交 code 重新生成备用码。
func regenerateBackupCodes(userID int, code string) testsupport.Request {
	return testsupport.Request{
		Method: http.MethodPost,
		Target: "/api/user/self/2fa/backup_codes",
		Body:   codeBody(code),
		Values: map[string]any{"id": userID},
	}
}

// assertVerify2FALoginReportsLockedAccount 登录验证 2FA 时账户处于锁定期：提交的无论是 TOTP 还是备用码，
// 都回应锁定状态与剩余等待秒数，而不是「验证码错误」；锁定解除后错误的验证码照常按验证码错误回应。
func assertVerify2FALoginReportsLockedAccount(t *testing.T) {
	t.Helper()

	testsupport.InitTranslations(t)
	userID := testsupport.SeedUser(t, "twofa-locked-login", nil)
	testsupport.SeedTwoFA(t, userID, time.Now().Add(5*time.Minute))

	for _, code := range []string{testsupport.TwoFATestTOTPCode, testsupport.TwoFATestBackupCode} {
		response := callVerify2FALogin(t, userID, code)
		if response.Success {
			t.Fatalf("锁定期内以 %q 通过了登录验证（响应 %s）", code, response.Body)
		}
		testsupport.AssertTwoFALockedMessage(t, response.Message, 1, security.LockoutDuration)
	}

	testsupport.ReleaseTwoFALock(t, userID)
	for _, code := range []string{testsupport.TwoFATestTOTPCode, testsupport.TwoFATestBackupCode} {
		testsupport.AssertAPIFailure(t, callVerify2FALogin(t, userID, code), i18n.MsgTwoFACodeInvalid)
	}
}

// assertDisable2FAReportsLockedAccount 禁用 2FA 时账户处于锁定期：提交的无论是 TOTP 还是备用码，
// 都回应锁定状态与剩余等待秒数，2FA 保持启用；锁定解除后错误的验证码照常按验证码错误回应。
func assertDisable2FAReportsLockedAccount(t *testing.T) {
	t.Helper()

	testsupport.InitTranslations(t)
	userID := testsupport.SeedUser(t, "twofa-locked-disable", nil)
	testsupport.SeedTwoFA(t, userID, time.Now().Add(5*time.Minute))

	for _, code := range []string{testsupport.TwoFATestTOTPCode, testsupport.TwoFATestBackupCode} {
		response := testsupport.Call(t, twofacontroller.Disable2FA, disableTwoFA(userID, code))
		if response.Success {
			t.Fatalf("锁定期内以 %q 禁用了 2FA（响应 %s）", code, response.Body)
		}
		testsupport.AssertTwoFALockedMessage(t, response.Message, 1, security.LockoutDuration)
	}
	if got, want := testsupport.CountEnabledTwoFA(t, userID), int64(1); got != want {
		t.Fatalf("锁定期内的尝试之后仍启用的 2FA 设置 = %d 条, want %d 条", got, want)
	}

	testsupport.ReleaseTwoFALock(t, userID)
	for _, code := range []string{testsupport.TwoFATestTOTPCode, testsupport.TwoFATestBackupCode} {
		testsupport.AssertAPIFailure(t, testsupport.Call(t, twofacontroller.Disable2FA, disableTwoFA(userID, code)), i18n.MsgTwoFACodeInvalid)
	}
}

// assertRegenerateBackupCodesReportsLockedAccount 重新生成备用码时账户处于锁定期：回应锁定状态与剩余
// 等待秒数，而不是「验证码错误」；锁定解除后错误的验证码照常按验证码错误回应。
func assertRegenerateBackupCodesReportsLockedAccount(t *testing.T) {
	t.Helper()

	testsupport.InitTranslations(t)
	userID := testsupport.SeedUser(t, "twofa-locked-regenerate", nil)
	testsupport.SeedTwoFA(t, userID, time.Now().Add(5*time.Minute))

	response := testsupport.Call(t, twofacontroller.RegenerateBackupCodes, regenerateBackupCodes(userID, testsupport.TwoFATestTOTPCode))
	if response.Success {
		t.Fatalf("锁定期内重新生成了备用码（响应 %s）", response.Body)
	}
	testsupport.AssertTwoFALockedMessage(t, response.Message, 1, security.LockoutDuration)

	testsupport.ReleaseTwoFALock(t, userID)
	testsupport.AssertAPIFailure(t, testsupport.Call(t, twofacontroller.RegenerateBackupCodes, regenerateBackupCodes(userID, testsupport.TwoFATestTOTPCode)), i18n.MsgTwoFACodeInvalid)
}

func TestVerify2FALoginReportsLockedAccount(t *testing.T) {
	openTwoFATestDB(t)
	assertVerify2FALoginReportsLockedAccount(t)
}

func TestDisable2FAReportsLockedAccount(t *testing.T) {
	openTwoFATestDB(t)
	assertDisable2FAReportsLockedAccount(t)
}

func TestRegenerateBackupCodesReportsLockedAccount(t *testing.T) {
	openTwoFATestDB(t)
	assertRegenerateBackupCodesReportsLockedAccount(t)
}

// malformedTwoFACodes 是锁定期内不足以构成一次有效尝试的验证码：空白、超长、格式不符、全角数字。
var malformedTwoFACodes = []struct {
	name string
	code string
}{
	{"空白", "   "},
	{"超长", strings.Repeat("1", 5000)},
	{"格式不符", "abc"},
	{"全角数字", "１２３４５６"},
}

// assertLockedAccountIgnoresMalformedCodes 账户处于锁定期时提交空白、超长、格式不符与全角数字的验证码：
// 禁用 2FA 与登录验证都回应锁定状态，失败次数与锁定截止时间保持原样，锁定期内的尝试不延长锁定。
func assertLockedAccountIgnoresMalformedCodes(t *testing.T) {
	t.Helper()

	testsupport.InitTranslations(t)
	userID := testsupport.SeedUser(t, "twofa-locked-malformed", nil)
	lockedUntil := time.Now().Add(5 * time.Minute).Truncate(time.Second)
	testsupport.SeedTwoFA(t, userID, lockedUntil)

	for _, tc := range malformedTwoFACodes {
		disable := testsupport.Call(t, twofacontroller.Disable2FA, disableTwoFA(userID, tc.code))
		if disable.Success {
			t.Fatalf("锁定期内以%s验证码禁用了 2FA（响应 %s）", tc.name, disable.Body)
		}
		testsupport.AssertTwoFALockedMessage(t, disable.Message, 1, security.LockoutDuration)

		login := callVerify2FALogin(t, userID, tc.code)
		if login.Success {
			t.Fatalf("锁定期内以%s验证码通过了登录验证（响应 %s）", tc.name, login.Body)
		}
		testsupport.AssertTwoFALockedMessage(t, login.Message, 1, security.LockoutDuration)
	}

	var rows []twofastore.TwoFA
	if err := dbstore.DB.Where("user_id = ?", userID).Find(&rows).Error; err != nil || len(rows) != 1 {
		t.Fatalf("读回 2FA 设置: rows = %d, err = %v, want 恰好一条", len(rows), err)
	}
	if got, want := rows[0].FailedAttempts, security.MaxFailAttempts; got != want {
		t.Errorf("锁定期内的尝试之后 failed_attempts = %d, want %d", got, want)
	}
	if got := rows[0].LockedUntil; got == nil || got.Unix() != lockedUntil.Unix() {
		t.Errorf("锁定期内的尝试之后 locked_until = %v, want %v", got, lockedUntil)
	}
}

func TestLockedAccountIgnoresMalformedCodes(t *testing.T) {
	openTwoFATestDB(t)
	assertLockedAccountIgnoresMalformedCodes(t)
}
