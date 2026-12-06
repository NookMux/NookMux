package twofacontroller_test

import (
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
	twofastore "github.com/NookMux/NookMux/internal/store/twofa"
	"github.com/gin-contrib/sessions"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm/clause"
)

// twoFAHistory 是入口收到验证码之前账户 2FA 的状态。
type twoFAHistory struct {
	// name 用在用例名里，tag 用在用户名里。
	name string
	tag  string
	// seed 为用户 userID 启用 2FA、登记一枚未使用的备用码，并写入该状态下的失败次数与锁定截止时间。
	seed func(t *testing.T, userID int)
}

// twoFAHistories 是两种此前状态：失败次数差一次就到上限、锁定已到期（失败次数仍是上限，锁定截止时间已过）。
var twoFAHistories = []twoFAHistory{
	{
		name: "失败次数差一次到上限",
		tag:  "almost",
		seed: func(t *testing.T, userID int) {
			seedBackupCode(t, userID)
			require.NoError(t, dbstore.DB.Model(&twofastore.TwoFA{}).Where(clause.Eq{Column: clause.Column{Name: "user_id"}, Value: userID}).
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

// countTwoFARows 返回用户 userID 名下 2FA 设置的行数，已启用的与未启用的都算。
func countTwoFARows(t *testing.T, userID int) int64 {
	t.Helper()

	var count int64
	require.NoError(t, dbstore.DB.Model(&twofastore.TwoFA{}).Where(clause.Eq{Column: clause.Column{Name: "user_id"}, Value: userID}).Count(&count).Error, "统计 2FA 设置")
	return count
}

// countUnusedBackupCodes 返回用户 userID 未被核销的备用码数量。
func countUnusedBackupCodes(t *testing.T, userID int) int {
	t.Helper()

	count, err := twofastore.GetUnusedBackupCodeCount(userID)
	require.NoError(t, err, "统计未使用的备用码")
	return count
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

// loginSession 是登录验证前后 cookie 会话里与登录有关的字段，值为 nil 表示会话里没有这个字段。
type loginSession struct {
	ID            *int   `json:"id"`
	PendingUserID *int   `json:"pending_user_id"`
	PendingSetAt  *int64 `json:"pending_2fa_set_at"`
}

// sessionInt 返回会话字段 value 里的整数；字段不存在或不是整数时返回 nil。
func sessionInt(value any) *int {
	number, ok := value.(int)
	if !ok {
		return nil
	}
	return &number
}

// sessionInt64 返回会话字段 value 里的 64 位整数；字段不存在或类型不符时返回 nil。
func sessionInt64(value any) *int64 {
	number, ok := value.(int64)
	if !ok {
		return nil
	}
	return &number
}

// callVerify2FALoginWithSession 以等待完成两步验证的登录会话提交 code，返回响应与这次请求之后会话里的
// 登录字段。处理器可以多次保存会话，响应里同名 cookie 以最后一个为准：带上它再读一次会话。
func callVerify2FALoginWithSession(t *testing.T, userID int, code string) (testsupport.APIResponse, loginSession) {
	t.Helper()

	testsupport.InitTranslations(t)
	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.Use(sessions.Sessions("session", testsupport.NewCookieSessionStore()))
	router.Use(func(c *gin.Context) {
		if c.Request.URL.Path != "/api/user/login/2fa" {
			return
		}
		session := sessions.Default(c)
		session.Set("pending_user_id", userID)
		session.Set("pending_2fa_set_at", time.Now().Unix())
		if err := session.Save(); err != nil {
			t.Errorf("写入等待完成两步验证的会话失败: %v", err)
		}
	})
	router.POST("/api/user/login/2fa", twofacontroller.Verify2FALogin)
	router.GET("/session", func(c *gin.Context) {
		session := sessions.Default(c)
		c.JSON(http.StatusOK, gin.H{
			"success": true,
			"message": "",
			"data": loginSession{
				ID:            sessionInt(session.Get("id")),
				PendingUserID: sessionInt(session.Get("pending_user_id")),
				PendingSetAt:  sessionInt64(session.Get("pending_2fa_set_at")),
			},
		})
	})

	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/api/user/login/2fa", strings.NewReader(codeBody(code))))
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
	var current loginSession
	testsupport.DecodeData(t, testsupport.DecodeResponse(t, state), &current)
	return response, current
}

// assertDisable2FAAcceptsTheRightCode 以正确的验证码 code 禁用 2FA：回应禁用成功，2FA 设置与备用码一并删除；
// 已禁用的账户再次提交按未启用回应。
func assertDisable2FAAcceptsTheRightCode(t *testing.T, userID int, code string) {
	t.Helper()

	response := testsupport.Call(t, twofacontroller.Disable2FA, disableTwoFA(userID, code))
	if !response.Success {
		t.Fatalf("以正确的验证码禁用 2FA 失败（响应 %s）", response.Body)
	}
	assert.Equal(t, testsupport.MessageOf(t, i18n.MsgTwoFADisableSuccess), response.Message, "禁用 2FA 的提示")
	assert.Zero(t, countTwoFARows(t, userID), "禁用之后不应留有 2FA 设置")
	assert.Zero(t, countUnusedBackupCodes(t, userID), "禁用之后备用码一并删除")

	testsupport.AssertAPIFailure(t, testsupport.Call(t, twofacontroller.Disable2FA, disableTwoFA(userID, code)), i18n.MsgTwoFANotEnabled)
}

// assertVerify2FALoginAcceptsTheRightCode 登录验证提交正确的验证码 code：登录完成，会话换成登录态并清掉
// 等待两步验证的字段；用备用码登录时核销该备用码，同一枚备用码再次提交不通过。
func assertVerify2FALoginAcceptsTheRightCode(t *testing.T, userID int, code twoFACode) {
	t.Helper()

	right := code.make(t)
	response, state := callVerify2FALoginWithSession(t, userID, right)
	if !response.Success {
		t.Fatalf("以正确的验证码通过登录验证失败（响应 %s）", response.Body)
	}
	var identity struct {
		ID int `json:"id"`
	}
	testsupport.DecodeData(t, response, &identity)
	assert.Equal(t, userID, identity.ID, "登录的用户")
	require.NotNil(t, state.ID, "登录完成时会话应记下用户")
	assert.Equal(t, userID, *state.ID, "会话里的用户")
	assert.Nil(t, state.PendingUserID, "登录完成时会话不应留有等待两步验证的用户")
	assert.Nil(t, state.PendingSetAt, "登录完成时会话不应留有等待两步验证的时间")
	assertTwoFARecordInUse(t, userID)

	if code.tag != "backup" {
		assert.Equal(t, 1, countUnusedBackupCodes(t, userID), "以 TOTP 登录不核销备用码")
		return
	}
	assert.Zero(t, countUnusedBackupCodes(t, userID), "登录用掉的备用码应被核销")

	replay, replayState := callVerify2FALoginWithSession(t, userID, right)
	testsupport.AssertAPIFailure(t, replay, i18n.MsgTwoFACodeInvalid)
	assert.Nil(t, replayState.ID, "已核销的备用码再次提交不应登录")
}

// assertRegenerateBackupCodesAcceptsTheRightCode 重新生成备用码时提交正确的 TOTP 验证码 code：回应成功并
// 返回新的备用码，未使用的备用码都是新生成的；登记过的旧备用码作废，新备用码可以用来禁用 2FA。
func assertRegenerateBackupCodesAcceptsTheRightCode(t *testing.T, userID int, code string) {
	t.Helper()

	response := testsupport.Call(t, twofacontroller.RegenerateBackupCodes, regenerateBackupCodes(userID, code))
	if !response.Success {
		t.Fatalf("以正确的 TOTP 重新生成备用码失败（响应 %s）", response.Body)
	}
	assert.Equal(t, testsupport.MessageOf(t, i18n.MsgTwoFABackupRegenerateOK), response.Message, "重新生成备用码的提示")
	var generated struct {
		BackupCodes []string `json:"backup_codes"`
	}
	testsupport.DecodeData(t, response, &generated)
	require.NotEmpty(t, generated.BackupCodes, "重新生成的备用码")
	assert.Equal(t, len(generated.BackupCodes), countUnusedBackupCodes(t, userID), "未使用的备用码都应是新生成的")
	assertTwoFARecordInUse(t, userID)

	testsupport.AssertAPIFailure(t, testsupport.Call(t, twofacontroller.Disable2FA, disableTwoFA(userID, testsupport.TwoFATestBackupCode)), i18n.MsgTwoFACodeInvalid)
	disabled := testsupport.Call(t, twofacontroller.Disable2FA, disableTwoFA(userID, generated.BackupCodes[0]))
	if !disabled.Success {
		t.Fatalf("以新生成的备用码禁用 2FA 失败（响应 %s）", disabled.Body)
	}
	assert.Zero(t, countTwoFARows(t, userID), "禁用之后不应留有 2FA 设置")
}

// assertTwoFAEntryAcceptsTheRightCode 入口 entry 在此前状态 history 下收到正确的验证码 code：操作生效，
// 留下的 2FA 状态一致，全程没有系统错误日志。
func assertTwoFAEntryAcceptsTheRightCode(t *testing.T, history twoFAHistory, entry twoFAEntry, code twoFACode) {
	t.Helper()

	testsupport.InitTranslations(t)
	userID := testsupport.SeedUser(t, "ok-"+history.tag+"-"+entry.tag+"-"+code.tag, nil)
	history.seed(t, userID)
	logs := testsupport.CaptureSysError(t)
	right := code.make(t)

	switch entry.tag {
	case "disable":
		assertDisable2FAAcceptsTheRightCode(t, userID, right)
	case "login":
		assertVerify2FALoginAcceptsTheRightCode(t, userID, code)
	case "regenerate":
		assertRegenerateBackupCodesAcceptsTheRightCode(t, userID, right)
	default:
		t.Fatalf("没有覆盖的入口 %q", entry.name)
	}
	assert.Empty(t, logs.String(), "正确的验证码通过校验不应留下系统错误日志")
}

// runTwoFAHistoryCases 对两种此前状态、每个入口、入口接受的每种验证码各跑一遍 check。
func runTwoFAHistoryCases(t *testing.T, check func(t *testing.T, history twoFAHistory, entry twoFAEntry, code twoFACode)) {
	t.Helper()

	for _, history := range twoFAHistories {
		for _, entry := range twoFAEntries() {
			accepted := rightTwoFACodes
			if !entry.backupCode {
				accepted = rightTwoFACodes[:1]
			}
			for _, code := range accepted {
				t.Run(history.name+"/"+entry.name+"/"+code.name, func(t *testing.T) {
					check(t, history, entry, code)
				})
			}
		}
	}
}

// 正确的验证码通过校验并让操作生效；三个入口、入口接受的每种验证码、两种此前状态各一遍。
func TestTwoFAEntriesAcceptTheRightCode(t *testing.T) {
	openTwoFATestDB(t)
	runTwoFAHistoryCases(t, assertTwoFAEntryAcceptsTheRightCode)
}
