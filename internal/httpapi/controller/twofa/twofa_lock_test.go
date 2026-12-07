package twofacontroller_test

import (
	"testing"
	"time"

	"github.com/NookMux/NookMux/internal/common/logtest"
	"github.com/NookMux/NookMux/internal/httpapi/controller/testsupport"
	twofacontroller "github.com/NookMux/NookMux/internal/httpapi/controller/twofa"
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

// twoFACode 是一种验证码：name 用在用例名里，tag 用在用户名里，make 在用到时给出验证码。
type twoFACode struct {
	name string
	tag  string
	make func(t *testing.T) string
}

// wrongTwoFACodes 是两种各不正确的验证码：格式正确的 6 位数字验证码（按 TOTP 校验）与格式正确但没有
// 登记的备用码。
var wrongTwoFACodes = []twoFACode{
	{name: "TOTP 错误", tag: "totp", make: wrongTOTPCode},
	{name: "备用码错误", tag: "backup", make: func(*testing.T) string { return "ZZZZ9999" }},
}

// rightTwoFACodes 是两种正确的验证码：测试密钥当前有效的 TOTP 验证码与 seedBackupCode 登记的备用码。
var rightTwoFACodes = []twoFACode{
	{name: "TOTP 正确", tag: "totp", make: validTOTPCode},
	{name: "备用码正确", tag: "backup", make: func(*testing.T) string { return testsupport.TwoFATestBackupCode }},
}

// twoFAEntry 是一个校验两步验证码的入口。
type twoFAEntry struct {
	// name 是入口名，用在用例名里。
	name string
	// tag 是用户名片段，各用例写入的用户互不重名。
	tag string
	// call 以用户 userID 的身份提交验证码 code。
	call func(t *testing.T, userID int, code string) testsupport.APIResponse
	// failureLog 是校验过程出数据库错误时系统错误日志的片段。
	failureLog string
	// backupCode 为 true 表示入口除 TOTP 外也接受备用码。
	backupCode bool
}

// twoFAEntries 列出校验两步验证码的三个入口：禁用 2FA、登录验证、重新生成备用码（只接受 TOTP）。
func twoFAEntries() []twoFAEntry {
	return []twoFAEntry{
		{
			name: "禁用 2FA",
			tag:  "disable",
			call: func(t *testing.T, userID int, code string) testsupport.APIResponse {
				return testsupport.Call(t, twofacontroller.Disable2FA, disableTwoFA(userID, code))
			},
			failureLog: "validate 2fa code failed",
			backupCode: true,
		},
		{
			name: "登录验证",
			tag:  "login",
			call: func(t *testing.T, userID int, code string) testsupport.APIResponse {
				return callVerify2FALogin(t, userID, code)
			},
			failureLog: "validate 2fa code failed",
			backupCode: true,
		},
		{
			name: "重新生成备用码",
			tag:  "regenerate",
			call: func(t *testing.T, userID int, code string) testsupport.APIResponse {
				return testsupport.Call(t, twofacontroller.RegenerateBackupCodes, regenerateBackupCodes(userID, code))
			},
			failureLog: "validate totp code failed",
		},
	}
}

// runTwoFAEntryCases 对每个入口、入口接受的每种验证码各跑一遍 check。
func runTwoFAEntryCases(t *testing.T, codes []twoFACode, check func(t *testing.T, entry twoFAEntry, code twoFACode)) {
	t.Helper()

	for _, entry := range twoFAEntries() {
		accepted := codes
		if !entry.backupCode {
			accepted = codes[:1]
		}
		for _, code := range accepted {
			t.Run(entry.name+"/"+code.name, func(t *testing.T) { check(t, entry, code) })
		}
	}
}

// totpCodesAroundNow 返回测试密钥在当前时刻及前后各一个周期内的有效验证码。
func totpCodesAroundNow(t *testing.T) []string {
	t.Helper()

	var codes []string
	for _, offset := range []time.Duration{-30 * time.Second, 0, 30 * time.Second} {
		code, err := totp.GenerateCode(twoFATestSecret, time.Now().Add(offset))
		require.NoError(t, err, "生成 TOTP 验证码")
		codes = append(codes, code)
	}
	return codes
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

	valid := totpCodesAroundNow(t)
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

// assertLocksOnTheLastAllowedFailure 入口 entry 连续收到 MaxFailAttempts 次失败的验证码：前 MaxFailAttempts-1 次
// 按验证码错误回应，失败次数逐次加一、账户没有锁定；第 MaxFailAttempts 次失败即回应锁定状态与剩余等待秒数，
// 失败次数与锁定截止时间落库，操作不生效。
func assertLocksOnTheLastAllowedFailure(t *testing.T, entry twoFAEntry, code twoFACode) {
	t.Helper()

	testsupport.InitTranslations(t)
	userID := testsupport.SeedUser(t, "twofa-lock-"+entry.tag+"-"+code.tag, nil)
	seedBackupCode(t, userID)
	wrong := code.make(t)
	before := time.Now()

	for attempt := 1; attempt < security.MaxFailAttempts; attempt++ {
		testsupport.AssertAPIFailure(t, entry.call(t, userID, wrong), i18n.MsgTwoFACodeInvalid)
		assertTwoFAFailureState(t, userID, attempt, false, before)
	}

	response := entry.call(t, userID, wrong)
	if response.Success {
		t.Fatalf("第 %d 次失败的%s通过了%s（响应 %s）", security.MaxFailAttempts, code.name, entry.name, response.Body)
	}
	testsupport.AssertTwoFALockedMessage(t, response.Message, security.LockoutDuration-5, security.LockoutDuration)
	assertTwoFAFailureState(t, userID, security.MaxFailAttempts, true, before)
	assert.Equal(t, int64(1), testsupport.CountEnabledTwoFA(t, userID), "达到失败次数上限之后 2FA 应保持启用")
}

// assertReportsDatabaseErrorWhenFailureCountIsNotRecorded 入口 entry 收到错误的验证码而失败次数写不进库：
// 回应数据库错误并留下系统错误日志，失败次数保持为 0，不按验证码错误回应。
func assertReportsDatabaseErrorWhenFailureCountIsNotRecorded(t *testing.T, entry twoFAEntry, code twoFACode) {
	t.Helper()

	testsupport.InitTranslations(t)
	userID := testsupport.SeedUser(t, "twofa-cnt-"+entry.tag+"-"+code.tag, nil)
	seedBackupCode(t, userID)
	logs := testsupport.CaptureSysError(t)

	stop := testsupport.FailUpdates(t, testsupport.TableOf(twoFATable))
	response := entry.call(t, userID, code.make(t))
	stop()
	testsupport.AssertAPIFailure(t, response, i18n.MsgDatabaseError)
	logtest.AssertSysErrorContains(t, logs, entry.failureLog)
	assertTwoFAFailureState(t, userID, 0, false, time.Now())
}

// assertReportsDatabaseErrorWhenUsageIsNotRecorded 入口 entry 收到正确的验证码而使用记录写不进库：
// 回应数据库错误并留下系统错误日志，操作不生效，2FA 保持启用，已有的备用码没有被替换、也没有被核销。
// 故障排除后重试即通过：提交的是备用码时，重试用的还是同一枚。
func assertReportsDatabaseErrorWhenUsageIsNotRecorded(t *testing.T, entry twoFAEntry, code twoFACode) {
	t.Helper()

	testsupport.InitTranslations(t)
	userID := testsupport.SeedUser(t, "twofa-use-"+entry.tag+"-"+code.tag, nil)
	seedBackupCode(t, userID)
	logs := testsupport.CaptureSysError(t)

	stop := testsupport.FailUpdates(t, testsupport.TableOf(twoFATable))
	response := entry.call(t, userID, code.make(t))
	stop()
	testsupport.AssertAPIFailure(t, response, i18n.MsgDatabaseError)
	logtest.AssertSysErrorContains(t, logs, entry.failureLog)
	assertBackupCodeStaysUnused(t, userID)

	// 故障排除后重试即通过
	testsupport.AssertAPISuccess(t, entry.call(t, userID, code.make(t)))
	switch entry.tag {
	case "disable":
		assert.Zero(t, countTwoFARows(t, userID), "重试后 2FA 设置已删除")
	case "login":
		assert.Equal(t, int64(1), testsupport.CountEnabledTwoFA(t, userID), "登录不改变 2FA 的启用状态")
		want := 1
		if code.tag == "backup" {
			want = 0
		}
		assert.Equal(t, want, countUnusedBackupCodes(t, userID), "重试登录之后未使用的备用码数量")
	case "regenerate":
		assert.Equal(t, security.BackupCodeCount, countUnusedBackupCodes(t, userID), "重试后未使用的备用码是新的一批")
	}
}

// 第 MaxFailAttempts 次失败即回应锁定状态，失败次数与锁定截止时间落库；三个入口与两种验证码各一遍。
func TestTwoFAEntriesLockOnTheLastAllowedFailure(t *testing.T) {
	openTwoFATestDB(t)
	runTwoFAEntryCases(t, wrongTwoFACodes, assertLocksOnTheLastAllowedFailure)
}

// 验证码错误而失败次数写不进库时回应数据库错误；三个入口与两种验证码各一遍。
func TestTwoFAEntriesReportDatabaseErrorWhenFailureCountIsNotRecorded(t *testing.T) {
	openTwoFATestDB(t)
	runTwoFAEntryCases(t, wrongTwoFACodes, assertReportsDatabaseErrorWhenFailureCountIsNotRecorded)
}

// 验证码正确而使用记录写不进库时回应数据库错误，操作不生效，备用码保持未使用，故障排除后重试即通过；
// 三个入口与两种验证码各一遍。
func TestTwoFAEntriesReportDatabaseErrorWhenUsageIsNotRecorded(t *testing.T) {
	openTwoFATestDB(t)
	runTwoFAEntryCases(t, rightTwoFACodes, assertReportsDatabaseErrorWhenUsageIsNotRecorded)
}
