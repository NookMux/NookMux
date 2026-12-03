package secureverificationcontroller_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/NookMux/NookMux/internal/common/logtest"
	secureverificationcontroller "github.com/NookMux/NookMux/internal/httpapi/controller/secure_verification"
	"github.com/NookMux/NookMux/internal/httpapi/controller/testsupport"
	"github.com/NookMux/NookMux/internal/i18n"
	"github.com/NookMux/NookMux/internal/infra/security"
	logstore "github.com/NookMux/NookMux/internal/store/log"
	passkeystore "github.com/NookMux/NookMux/internal/store/passkey"
	twofastore "github.com/NookMux/NookMux/internal/store/twofa"
	userstore "github.com/NookMux/NookMux/internal/store/user"
	"github.com/gin-contrib/sessions"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// openSessionSaveTestDB 用 SQLite 准备本文件断言用到的表。
func openSessionSaveTestDB(t *testing.T) {
	t.Helper()

	testsupport.OpenTestDB(t, &userstore.User{}, &passkeystore.PasskeyCredential{}, &twofastore.TwoFA{}, &twofastore.TwoFABackupCode{}, &logstore.Log{})
}

// verificationSession 是会话里与安全验证有关的字段，nil 表示会话里没有这个字段。
type verificationSession struct {
	VerifiedAt  *int64 `json:"secure_verified_at"`
	VerifiedFor *int   `json:"secure_verified_user_id"`
	ReadyAt     *int64 `json:"secure_passkey_ready_at"`
}

// sessionBrowser 以登录会话经带 cookie 会话存储的路由调用处理器。seed 是 signIn 待写进新会话的字段，
// 由路由里的建立会话入口取出。
type sessionBrowser struct {
	router  *gin.Engine
	poison  *testsupport.SessionPoison
	cookies []*http.Cookie
	seed    func(session sessions.Session)
}

// newSessionBrowser 起一个路由：POST /sign-in 为登录用户建立新的会话，并把浏览器上待写入的字段一并写进会话；
// 此后每个请求按会话里的用户设置上下文的 id；GET /session 返回会话里的安全验证字段；POST /verify 是通用
// 安全验证；POST /scope 是一个要求通过 test_scope 作用域安全验证的入口。
func newSessionBrowser() *sessionBrowser {
	gin.SetMode(gin.TestMode)
	poison := &testsupport.SessionPoison{}
	browser := &sessionBrowser{poison: poison}
	router := gin.New()
	router.Use(sessions.Sessions("session", testsupport.NewCookieSessionStore()))
	router.Use(poison.Middleware())
	router.Use(func(c *gin.Context) {
		if userID, ok := sessions.Default(c).Get("id").(int); ok {
			c.Set("id", userID)
		}
		c.Next()
	})
	router.POST("/sign-in", func(c *gin.Context) {
		session := sessions.Default(c)
		if browser.seed != nil {
			browser.seed(session)
			if err := session.Save(); err != nil {
				c.Status(http.StatusInternalServerError)
				return
			}
		}
		c.Status(http.StatusNoContent)
	})
	router.GET("/session", func(c *gin.Context) {
		session := sessions.Default(c)
		state := verificationSession{}
		if value, ok := session.Get(secureverificationcontroller.SecureVerificationSessionKey).(int64); ok {
			state.VerifiedAt = &value
		}
		if value, ok := sessionUserID(session.Get(secureverificationcontroller.SecureVerificationUserIDSessionKey)); ok {
			state.VerifiedFor = &value
		}
		if value, ok := session.Get(secureverificationcontroller.PasskeyReadySessionKey).(int64); ok {
			state.ReadyAt = &value
		}
		c.JSON(http.StatusOK, gin.H{"success": true, "data": state})
	})
	router.POST("/verify", secureverificationcontroller.UniversalVerify)
	router.POST("/scope", func(c *gin.Context) {
		if !secureverificationcontroller.RequireScopeVerification(c, "test_scope") {
			return
		}
		c.JSON(http.StatusOK, gin.H{"success": true, "message": ""})
	})
	browser.router = router
	return browser
}

// signIn 为用户 userID 建立新的登录会话；set 非 nil 时再往会话里写入更多的字段。
func (b *sessionBrowser) signIn(t *testing.T, userID int, set func(session sessions.Session)) {
	t.Helper()

	b.seed = func(session sessions.Session) {
		session.Set("id", userID)
		if set != nil {
			set(session)
		}
	}
	recorder := httptest.NewRecorder()
	b.router.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/sign-in", nil))
	require.Equal(t, http.StatusNoContent, recorder.Code, "建立会话的状态码")
	b.cookies = recorder.Result().Cookies()
	require.NotEmpty(t, b.cookies, "建立会话后的 cookie")
}

// request 发出 method target，返回统一响应与这次请求之后会话里的安全验证字段；poison 为 true 时这次请求
// 保存不了会话。
func (b *sessionBrowser) request(t *testing.T, method, target, body string, poison bool) (testsupport.APIResponse, verificationSession) {
	t.Helper()

	testsupport.InitTranslations(t)
	request := httptest.NewRequest(method, target, strings.NewReader(body))
	for _, cookie := range b.cookies {
		request.AddCookie(cookie)
	}
	if poison {
		b.poison.AtRequestStart()
	}
	recorder := httptest.NewRecorder()
	b.router.ServeHTTP(recorder, request)
	response := testsupport.DecodeResponse(t, recorder)
	// 处理器可以多次保存会话，同名 cookie 以最后一个为准
	if set := recorder.Result().Cookies(); len(set) > 0 {
		latest := map[string]*http.Cookie{}
		for _, cookie := range set {
			latest[cookie.Name] = cookie
		}
		b.cookies = b.cookies[:0]
		for _, cookie := range latest {
			b.cookies = append(b.cookies, cookie)
		}
	}

	probe := httptest.NewRequest(http.MethodGet, "/session", nil)
	for _, cookie := range b.cookies {
		probe.AddCookie(cookie)
	}
	stateRecorder := httptest.NewRecorder()
	b.router.ServeHTTP(stateRecorder, probe)
	var state verificationSession
	testsupport.DecodeData(t, testsupport.DecodeResponse(t, stateRecorder), &state)
	return response, state
}

// sessionUserID 返回会话字段 value 里的用户 ID；字段不存在或不是整数时 found 为 false。
func sessionUserID(value any) (int, bool) {
	switch number := value.(type) {
	case int:
		return number, true
	case int32:
		return int(number), true
	case int64:
		return int(number), true
	}
	return 0, false
}

// universalVerifyPasswordBody 是以口令 password 做通用安全验证的请求体。
func universalVerifyPasswordBody(password string) string {
	return fmt.Sprintf("{%q:%q,%q:%q}", "method", "password", "password", password)
}

// readySession 返回把「用户 ownerID 在 readyAt 完成了 Passkey 验证」写进会话的函数，供 signIn 使用。
func readySession(ownerID int, readyAt int64) func(session sessions.Session) {
	return func(session sessions.Session) {
		session.Set(secureverificationcontroller.PasskeyReadySessionKey, readyAt)
		session.Set(secureverificationcontroller.SecureVerificationUserIDSessionKey, ownerID)
	}
}

// assertUniversalVerifyReturnsErrorWhenSessionCannotBeSaved 通用安全验证通过之后保存不了会话：回应「保存验证
// 状态失败」并留下带原因的系统错误日志，会话里没有验证状态；会话存储恢复后重新验证即通过。
func assertUniversalVerifyReturnsErrorWhenSessionCannotBeSaved(t *testing.T) {
	t.Helper()

	const password = "verify-session-password"
	hash, err := security.Password2Hash(password)
	require.NoError(t, err, "生成口令哈希")
	userID := testsupport.SeedUser(t, "verify-session-password", map[string]any{"password": hash})
	browser := newSessionBrowser()
	browser.signIn(t, userID, nil)
	logs := testsupport.CaptureSysError(t)

	failed, state := browser.request(t, http.MethodPost, "/verify", universalVerifyPasswordBody(password), true)
	testsupport.AssertAPIFailure(t, failed, i18n.MsgPasskeySaveVerifyFailed)
	logtest.AssertSysErrorContains(t, logs, "save secure verification session failed")
	logtest.AssertSysErrorContains(t, logs, testsupport.SessionSaveFailure)
	assert.Nil(t, state.VerifiedAt, "保存不了会话时会话里不应留下验证状态")

	ok, state := browser.request(t, http.MethodPost, "/verify", universalVerifyPasswordBody(password), false)
	testsupport.AssertAPISuccess(t, ok)
	assert.Equal(t, testsupport.MessageOf(t, i18n.MsgSecureVerifySuccess), ok.Message, "验证通过的提示")
	require.NotNil(t, state.VerifiedAt, "验证通过后会话里应有验证状态")
	require.NotNil(t, state.VerifiedFor, "验证通过后会话里应记下验证所属的用户")
	assert.Equal(t, userID, *state.VerifiedFor, "验证状态所属的用户")
}

// assertUniversalVerifyPasskeyReturnsErrorWhenReadyMarkerCannotBeDiscarded 以 Passkey 方式做通用安全验证要取走
// 会话里的就绪标记：取走之后保存不了会话时回应验证状态无效并留下带原因的系统错误日志，不回应成功，会话里
// 不写入验证状态。就绪标记属于本人、属于别的用户、格式不对三种情况下相同。会话存储恢复后，本人的有效标记
// 照常通过，别的用户的标记按「需要先完成 Passkey 验证」回应。
func assertUniversalVerifyPasskeyReturnsErrorWhenReadyMarkerCannotBeDiscarded(t *testing.T) {
	t.Helper()

	userID := testsupport.SeedUser(t, "verify-session-passkey", nil)
	seedPasskey(t, userID)
	now := time.Now().Unix()
	browser := newSessionBrowser()
	logs := testsupport.CaptureSysError(t)
	const body = `{"method":"passkey"}`

	readyStates := []struct {
		name string
		set  func(session sessions.Session)
	}{
		{"本人的有效标记", readySession(userID, now)},
		{"别的用户的标记", readySession(userID+1000, now)},
		{"格式不对的标记", func(session sessions.Session) {
			session.Set(secureverificationcontroller.PasskeyReadySessionKey, "not-a-timestamp")
			session.Set(secureverificationcontroller.SecureVerificationUserIDSessionKey, userID)
		}},
	}
	for _, ready := range readyStates {
		browser.signIn(t, userID, ready.set)
		failed, state := browser.request(t, http.MethodPost, "/verify", body, true)
		testsupport.AssertAPIFailure(t, failed, i18n.MsgSecureVerifyInvalidPasskeyState)
		logtest.AssertSysErrorContains(t, logs, "delete passkey ready session failed")
		logtest.AssertSysErrorContains(t, logs, testsupport.SessionSaveFailure)
		assert.Nil(t, state.VerifiedAt, "%s：保存不了会话时会话里不应留下验证状态", ready.name)
	}

	browser.signIn(t, userID, readySession(userID+1000, now))
	rejected, _ := browser.request(t, http.MethodPost, "/verify", body, false)
	testsupport.AssertAPIFailure(t, rejected, i18n.MsgSecureVerifyPasskeyRequired)

	browser.signIn(t, userID, readySession(userID, now))
	ok, state := browser.request(t, http.MethodPost, "/verify", body, false)
	testsupport.AssertAPISuccess(t, ok)
	assert.Equal(t, testsupport.MessageOf(t, i18n.MsgSecureVerifySuccess), ok.Message, "验证通过的提示")
	require.NotNil(t, state.VerifiedAt, "验证通过后会话里应有验证状态")
	assert.Nil(t, state.ReadyAt, "就绪标记取走后会话里不再有它")
}

// assertScopeVerificationLogsWhenStaleStateCannotBeCleared 入口要求作用域安全验证，而会话里的验证状态属于别的
// 用户：清除这段失效状态时保存不了会话，请求照常被拒绝，并留下带原因的系统错误日志；会话存储正常时同样
// 被拒绝，不留系统错误日志，失效的验证状态从会话里清除。
func assertScopeVerificationLogsWhenStaleStateCannotBeCleared(t *testing.T) {
	t.Helper()

	const userID = 8601
	browser := newSessionBrowser()
	logs := testsupport.CaptureSysError(t)
	// 会话里的验证状态属于别的用户
	stale := func(session sessions.Session) {
		session.Set(secureverificationcontroller.SecureVerificationSessionKey, time.Now().Unix())
		session.Set(secureverificationcontroller.SecureVerificationUserIDSessionKey, userID+1000)
	}

	browser.signIn(t, userID, stale)
	rejected, state := browser.request(t, http.MethodPost, "/scope", "", true)
	if rejected.Status != http.StatusForbidden {
		t.Fatalf("保存不了会话时的状态码 = %d, want %d（响应 %s）", rejected.Status, http.StatusForbidden, rejected.Body)
	}
	testsupport.AssertAPIFailure(t, rejected, i18n.MsgSecureVerifyInvalid)
	logtest.AssertSysErrorContains(t, logs, "clear secure verification session failed")
	logtest.AssertSysErrorContains(t, logs, testsupport.SessionSaveFailure)
	require.NotNil(t, state.VerifiedAt, "清除没有保存时会话里仍留着失效的验证状态")

	logs.Reset()
	browser.signIn(t, userID, stale)
	rejected, state = browser.request(t, http.MethodPost, "/scope", "", false)
	if rejected.Status != http.StatusForbidden {
		t.Fatalf("会话存储正常时的状态码 = %d, want %d（响应 %s）", rejected.Status, http.StatusForbidden, rejected.Body)
	}
	testsupport.AssertAPIFailure(t, rejected, i18n.MsgSecureVerifyInvalid)
	assert.Empty(t, logs.String(), "清除成功时不留系统错误日志")
	assert.Nil(t, state.VerifiedAt, "清除成功后会话里不再有失效的验证状态")
}

// 通用安全验证通过之后保存不了会话时不回应成功，并留下带原因的系统错误日志。
func TestUniversalVerifyReturnsErrorWhenSessionCannotBeSaved(t *testing.T) {
	openSessionSaveTestDB(t)
	assertUniversalVerifyReturnsErrorWhenSessionCannotBeSaved(t)
}

// 以 Passkey 方式做通用安全验证时取走就绪标记后保存不了会话：不回应成功，并留下带原因的系统错误日志。
func TestUniversalVerifyPasskeyReturnsErrorWhenReadyMarkerCannotBeDiscarded(t *testing.T) {
	openSessionSaveTestDB(t)
	assertUniversalVerifyPasskeyReturnsErrorWhenReadyMarkerCannotBeDiscarded(t)
}

// 作用域安全验证清除失效的验证状态时保存不了会话：请求照常被拒绝，并留下带原因的系统错误日志。
func TestScopeVerificationLogsWhenStaleStateCannotBeCleared(t *testing.T) {
	assertScopeVerificationLogsWhenStaleStateCannotBeCleared(t)
}
