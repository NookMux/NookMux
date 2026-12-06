package secureverificationcontroller_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/NookMux/NookMux/internal/common/logtest"
	secureverificationcontroller "github.com/NookMux/NookMux/internal/httpapi/controller/secure_verification"
	"github.com/NookMux/NookMux/internal/httpapi/controller/testsupport"
	"github.com/NookMux/NookMux/internal/i18n"
	"github.com/NookMux/NookMux/internal/infra/security"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	twofastore "github.com/NookMux/NookMux/internal/store/twofa"
	"github.com/pquerna/otp/totp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm/clause"
)

// twoFATable 是 2FA 设置表名，故障注入按它识别语句。
const twoFATable = "two_fas"

// twoFATestSecret 是 testsupport.SeedTwoFA 写入的 TOTP 密钥。
const twoFATestSecret = "JBSWY3DPEHPK3PXP"

// verifyTwoFACode 是通用安全验证以 2FA 方式接受的一种验证码：wrong 与 right 在用到时分别给出该种验证码
// 里一个不正确的与一个正确的。
type verifyTwoFACode struct {
	name  string
	tag   string
	wrong func(t *testing.T) string
	right func(t *testing.T) string
}

// verifyTwoFACodes 是两种验证码：TOTP 验证码与备用码。
var verifyTwoFACodes = []verifyTwoFACode{
	{name: "TOTP", tag: "totp", wrong: wrongTOTPCode, right: validTOTPCode},
	{name: "备用码", tag: "backup", wrong: func(*testing.T) string { return "ZZZZ9999" }, right: func(*testing.T) string { return testsupport.TwoFATestBackupCode }},
}

// verifyBy2FA 以已登录用户 userID 的身份用 2FA 方式提交验证码 code 做通用安全验证。
func verifyBy2FA(t *testing.T, userID int, code string) testsupport.APIResponse {
	t.Helper()

	return callWithSession(t, userID, http.MethodPost, "/verify", universalVerifyBody("2fa", code), secureverificationcontroller.UniversalVerify)
}

// validTOTPCode 返回测试密钥当前有效的 TOTP 验证码。
func validTOTPCode(t *testing.T) string {
	t.Helper()

	code, err := totp.GenerateCode(twoFATestSecret, time.Now())
	require.NoError(t, err, "生成 TOTP 验证码")
	return code
}

// wrongTOTPCode 返回一个一定不正确的 6 位数字验证码：避开测试密钥当前及前后一个周期内的有效验证码。
func wrongTOTPCode(t *testing.T) string {
	t.Helper()

	var valid []string
	for _, offset := range []time.Duration{-30 * time.Second, 0, 30 * time.Second} {
		code, err := totp.GenerateCode(twoFATestSecret, time.Now().Add(offset))
		require.NoError(t, err, "生成 TOTP 验证码")
		valid = append(valid, code)
	}
	for _, candidate := range []string{"000000", "111111", "222222", "333333", "444444"} {
		unused := true
		for _, code := range valid {
			if code == candidate {
				unused = false
			}
		}
		if unused {
			return candidate
		}
	}
	t.Fatal("没有找到一定不正确的 6 位数字验证码")
	return ""
}

// loadTwoFARecord 读回用户 userID 的 2FA 设置。
func loadTwoFARecord(t *testing.T, userID int) twofastore.TwoFA {
	t.Helper()

	var rows []twofastore.TwoFA
	require.NoError(t, dbstore.DB.Where(clause.Eq{Column: clause.Column{Name: "user_id"}, Value: userID}).Find(&rows).Error, "读回 2FA 设置")
	require.Len(t, rows, 1, "用户 %d 的 2FA 设置条数", userID)
	return rows[0]
}

// assertTwoFAFailureState 断言用户 userID 的 2FA 设置：失败次数为 attempts，locked 为 false 时没有锁定截止
// 时间，为 true 时锁定截止时间落在从 since 起 LockoutDuration 秒之后。
func assertTwoFAFailureState(t *testing.T, userID int, attempts int, locked bool, since time.Time) {
	t.Helper()

	record := loadTwoFARecord(t, userID)
	assert.Equal(t, attempts, record.FailedAttempts, "落库的失败次数")
	if !locked {
		assert.Nil(t, record.LockedUntil, "失败次数未达上限时不应有锁定截止时间")
		return
	}
	require.NotNil(t, record.LockedUntil, "失败次数达到上限时应落库锁定截止时间")
	lockDuration := time.Duration(security.LockoutDuration) * time.Second
	assert.False(t, record.LockedUntil.Before(since.Add(lockDuration)), "锁定截止时间 %v 早于 %v", record.LockedUntil, since.Add(lockDuration))
	assert.False(t, record.LockedUntil.After(time.Now().Add(lockDuration).Add(5*time.Second)), "锁定截止时间 %v 晚于 %v", record.LockedUntil, time.Now().Add(lockDuration).Add(5*time.Second))
}

// assertUniversalVerifyLocksOnTheLastAllowedFailure 用 2FA 做通用安全验证时连续提交 MaxFailAttempts 次失败的
// 验证码：前 MaxFailAttempts-1 次按验证失败回应，失败次数逐次加一、账户没有锁定；第 MaxFailAttempts 次
// 失败即回应锁定状态与剩余等待秒数，失败次数与锁定截止时间落库。
func assertUniversalVerifyLocksOnTheLastAllowedFailure(t *testing.T, code verifyTwoFACode) {
	t.Helper()

	testsupport.InitTranslations(t)
	userID := testsupport.SeedUser(t, "verify-lock-"+code.tag, nil)
	seedBackupCode(t, userID)
	wrong := code.wrong(t)
	before := time.Now()

	for attempt := 1; attempt < security.MaxFailAttempts; attempt++ {
		testsupport.AssertAPIFailure(t, verifyBy2FA(t, userID, wrong), i18n.MsgSecureVerifyFailed)
		assertTwoFAFailureState(t, userID, attempt, false, before)
	}

	response := verifyBy2FA(t, userID, wrong)
	if response.Success {
		t.Fatalf("第 %d 次失败的%s验证码通过了安全验证（响应 %s）", security.MaxFailAttempts, code.name, response.Body)
	}
	testsupport.AssertTwoFALockedMessage(t, response.Message, security.LockoutDuration-5, security.LockoutDuration)
	assertTwoFAFailureState(t, userID, security.MaxFailAttempts, true, before)
}

// assertUniversalVerifyReportsDatabaseErrorWhenFailureCountIsNotRecorded 用 2FA 做通用安全验证时提交了错误的
// 验证码而失败次数写不进库：回应数据库错误并留下系统错误日志，失败次数保持为 0，不按验证失败回应。
func assertUniversalVerifyReportsDatabaseErrorWhenFailureCountIsNotRecorded(t *testing.T, code verifyTwoFACode) {
	t.Helper()

	testsupport.InitTranslations(t)
	userID := testsupport.SeedUser(t, "verify-count-error-"+code.tag, nil)
	seedBackupCode(t, userID)
	logs := testsupport.CaptureSysError(t)

	stop := testsupport.FailUpdates(t, testsupport.TableOf(twoFATable))
	response := verifyBy2FA(t, userID, code.wrong(t))
	stop()
	testsupport.AssertAPIFailure(t, response, i18n.MsgDatabaseError)
	logtest.AssertSysErrorContains(t, logs, "validate 2fa code failed")
	assertTwoFAFailureState(t, userID, 0, false, time.Now())
}

// assertUniversalVerifyReportsDatabaseErrorWhenUsageIsNotRecorded 用 2FA 做通用安全验证时提交了正确的
// 验证码而使用记录写不进库：回应数据库错误并留下系统错误日志，安全验证不通过，备用码保持未使用。
// 故障排除后重试即通过：提交的是备用码时，重试用的还是同一枚。
func assertUniversalVerifyReportsDatabaseErrorWhenUsageIsNotRecorded(t *testing.T, code verifyTwoFACode) {
	t.Helper()

	testsupport.InitTranslations(t)
	userID := testsupport.SeedUser(t, "verify-usage-error-"+code.tag, nil)
	seedBackupCode(t, userID)
	logs := testsupport.CaptureSysError(t)

	stop := testsupport.FailUpdates(t, testsupport.TableOf(twoFATable))
	response := verifyBy2FA(t, userID, code.right(t))
	stop()
	testsupport.AssertAPIFailure(t, response, i18n.MsgDatabaseError)
	logtest.AssertSysErrorContains(t, logs, "validate 2fa code failed")
	assert.Equal(t, 1, unusedBackupCodes(t, userID), "未使用的备用码数量")

	testsupport.AssertAPISuccess(t, verifyBy2FA(t, userID, code.right(t)))
	want := 1
	if code.tag == "backup" {
		want = 0
	}
	assert.Equal(t, want, unusedBackupCodes(t, userID), "重试通过之后未使用的备用码数量")
}

// runVerifyTwoFACodeCases 对两种验证码各跑一遍 check。
func runVerifyTwoFACodeCases(t *testing.T, check func(t *testing.T, code verifyTwoFACode)) {
	t.Helper()

	for _, code := range verifyTwoFACodes {
		t.Run(code.name, func(t *testing.T) { check(t, code) })
	}
}

// 第 MaxFailAttempts 次失败即回应锁定状态，失败次数与锁定截止时间落库；两种验证码各一遍。
func TestUniversalVerifyLocksOnTheLastAllowedFailure(t *testing.T) {
	openUniversalVerifyTestDB(t)
	runVerifyTwoFACodeCases(t, assertUniversalVerifyLocksOnTheLastAllowedFailure)
}

// 验证码错误而失败次数写不进库时回应数据库错误；两种验证码各一遍。
func TestUniversalVerifyReportsDatabaseErrorWhenFailureCountIsNotRecorded(t *testing.T) {
	openUniversalVerifyTestDB(t)
	runVerifyTwoFACodeCases(t, assertUniversalVerifyReportsDatabaseErrorWhenFailureCountIsNotRecorded)
}

// 验证码正确而使用记录写不进库时回应数据库错误，安全验证不通过，备用码保持未使用；两种验证码各一遍。
func TestUniversalVerifyReportsDatabaseErrorWhenUsageIsNotRecorded(t *testing.T) {
	openUniversalVerifyAcceptTestDB(t)
	runVerifyTwoFACodeCases(t, assertUniversalVerifyReportsDatabaseErrorWhenUsageIsNotRecorded)
}
