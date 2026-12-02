package secureverificationcontroller_test

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	secureverificationcontroller "github.com/NookMux/NookMux/internal/httpapi/controller/secure_verification"
	"github.com/NookMux/NookMux/internal/httpapi/controller/testsupport"
	"github.com/NookMux/NookMux/internal/i18n"
	"github.com/NookMux/NookMux/internal/infra/security"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	passkeystore "github.com/NookMux/NookMux/internal/store/passkey"
	twofastore "github.com/NookMux/NookMux/internal/store/twofa"
	userstore "github.com/NookMux/NookMux/internal/store/user"
)

// openUniversalVerifyTestDB 用 SQLite 准备本文件断言用到的表。
func openUniversalVerifyTestDB(t *testing.T) {
	t.Helper()

	testsupport.OpenTestDB(t, &userstore.User{}, &passkeystore.PasskeyCredential{}, &twofastore.TwoFA{}, &twofastore.TwoFABackupCode{})
}

// universalVerifyBy2FA 以已登录用户 userID 的身份用 2FA 完成通用安全验证。
func universalVerifyBy2FA(userID int, code string) testsupport.Request {
	return testsupport.Request{
		Method: http.MethodPost,
		Target: "/api/verify",
		Body:   fmt.Sprintf("{%q:%q,%q:%q}", "method", "2fa", "code", code),
		Values: map[string]any{"id": userID},
	}
}

// assertUniversalVerifyReturnsDatabaseErrorWhenTwoFALookupFails 读取 2FA 设置失败时通用安全验证返回数据库错误
// 并留下系统错误日志，不按「未启用 2FA」回应；故障排除后照常进入验证码校验。
func assertUniversalVerifyReturnsDatabaseErrorWhenTwoFALookupFails(t *testing.T) {
	t.Helper()

	testsupport.InitTranslations(t)
	userID := testsupport.SeedUser(t, "verify-twofa-lookup", nil)
	testsupport.SeedTwoFA(t, userID, time.Time{})
	logs := testsupport.CaptureSysError(t)

	stop := testsupport.FailReads(t, testsupport.TableOf("two_fas"))
	failed := testsupport.Call(t, secureverificationcontroller.UniversalVerify, universalVerifyBy2FA(userID, testsupport.TwoFATestTOTPCode))
	stop()
	testsupport.AssertAPIFailure(t, failed, i18n.MsgDatabaseError)
	if !strings.Contains(logs.String(), "get twofa by user id failed") {
		t.Errorf("读取 2FA 设置失败后没有留下系统错误日志，日志：%s", logs.String())
	}

	testsupport.AssertAPIFailure(t, testsupport.Call(t, secureverificationcontroller.UniversalVerify, universalVerifyBy2FA(userID, testsupport.TwoFATestTOTPCode)), i18n.MsgSecureVerifyFailed)
}

// assertUniversalVerifyReportsLockedAccount 用 2FA 做通用安全验证时账户处于锁定期：提交的无论是 TOTP 还是
// 备用码，都回应锁定状态与剩余等待秒数，而不是笼统的「验证失败」；锁定解除后错误的验证码照常按验证失败回应。
func assertUniversalVerifyReportsLockedAccount(t *testing.T) {
	t.Helper()

	testsupport.InitTranslations(t)
	userID := testsupport.SeedUser(t, "verify-twofa-locked", nil)
	testsupport.SeedTwoFA(t, userID, time.Now().Add(5*time.Minute))

	for _, code := range []string{testsupport.TwoFATestTOTPCode, testsupport.TwoFATestBackupCode} {
		response := testsupport.Call(t, secureverificationcontroller.UniversalVerify, universalVerifyBy2FA(userID, code))
		if response.Success {
			t.Fatalf("锁定期内以 %q 通过了安全验证（响应 %s）", code, response.Body)
		}
		testsupport.AssertTwoFALockedMessage(t, response.Message, 1, security.LockoutDuration)
	}

	testsupport.ReleaseTwoFALock(t, userID)
	for _, code := range []string{testsupport.TwoFATestTOTPCode, testsupport.TwoFATestBackupCode} {
		testsupport.AssertAPIFailure(t, testsupport.Call(t, secureverificationcontroller.UniversalVerify, universalVerifyBy2FA(userID, code)), i18n.MsgSecureVerifyFailed)
	}
}

func TestUniversalVerifyReturnsDatabaseErrorWhenTwoFALookupFails(t *testing.T) {
	openUniversalVerifyTestDB(t)
	assertUniversalVerifyReturnsDatabaseErrorWhenTwoFALookupFails(t)
}

func TestUniversalVerifyReportsLockedAccount(t *testing.T) {
	openUniversalVerifyTestDB(t)
	assertUniversalVerifyReportsLockedAccount(t)
}

// assertLockedAccountIgnoresMalformedCodes 用 2FA 做通用安全验证时账户处于锁定期：提交空白、超长、
// 格式不符与全角数字的验证码都回应锁定状态，失败次数与锁定截止时间保持原样，锁定期内的尝试不延长锁定。
func assertLockedAccountIgnoresMalformedCodes(t *testing.T) {
	t.Helper()

	testsupport.InitTranslations(t)
	userID := testsupport.SeedUser(t, "verify-locked-malformed", nil)
	lockedUntil := time.Now().Add(5 * time.Minute).Truncate(time.Second)
	testsupport.SeedTwoFA(t, userID, lockedUntil)

	codes := []struct {
		name string
		code string
	}{
		{"空白", "   "},
		{"超长", strings.Repeat("1", 5000)},
		{"格式不符", "abc"},
		{"全角数字", "１２３４５６"},
	}
	for _, tc := range codes {
		response := testsupport.Call(t, secureverificationcontroller.UniversalVerify, universalVerifyBy2FA(userID, tc.code))
		if response.Success {
			t.Fatalf("锁定期内以%s验证码通过了安全验证（响应 %s）", tc.name, response.Body)
		}
		testsupport.AssertTwoFALockedMessage(t, response.Message, 1, security.LockoutDuration)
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
	openUniversalVerifyTestDB(t)
	assertLockedAccountIgnoresMalformedCodes(t)
}
