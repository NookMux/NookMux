package middleware

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/NookMux/NookMux/internal/httpapi/controller/testsupport"
	"github.com/NookMux/NookMux/internal/i18n"
	"github.com/NookMux/NookMux/pkg/jsonx"
	"github.com/gin-contrib/sessions"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// verificationResponse 是访问受保护入口得到的响应：被安全验证中间件拒绝时带 code，放行时正文是 guarded。
type verificationResponse struct {
	Status  int
	Success bool   `json:"success"`
	Message string `json:"message"`
	Code    string `json:"code"`
	Body    string
}

// verificationGuard 是挂了 cookie 会话中间件与某个安全验证中间件的路由，受保护的入口是 GET /guarded。
// seed 是建立会话时写进会话的字段；reached 记录受保护的入口是否被调用。
type verificationGuard struct {
	router  *gin.Engine
	poison  *testsupport.SessionPoison
	cookies []*http.Cookie
	seed    func(session sessions.Session)
	reached bool
}

// newVerificationGuard 以 verification 为安全验证中间件建路由；访问受保护入口的请求按已登录用户 userID 处理。
func newVerificationGuard(userID int, verification gin.HandlerFunc) *verificationGuard {
	gin.SetMode(gin.TestMode)
	poison := &testsupport.SessionPoison{}
	guard := &verificationGuard{poison: poison}
	router := gin.New()
	router.Use(sessions.Sessions("session", testsupport.NewCookieSessionStore()))
	router.Use(poison.Middleware())
	router.POST("/sign-in", func(c *gin.Context) {
		session := sessions.Default(c)
		if guard.seed != nil {
			guard.seed(session)
			if err := session.Save(); err != nil {
				c.Status(http.StatusInternalServerError)
				return
			}
		}
		c.Status(http.StatusNoContent)
	})
	router.Use(func(c *gin.Context) {
		if c.Request.URL.Path == "/guarded" {
			c.Set("id", userID)
		}
		c.Next()
	})
	router.GET("/session", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"verified": sessions.Default(c).Get(SecureVerificationSessionKey) != nil})
	})
	router.GET("/guarded", verification, func(c *gin.Context) {
		guard.reached = true
		c.String(http.StatusOK, "guarded")
	})
	guard.router = router
	return guard
}

// signIn 建立新的会话，set 写进会话的字段。
func (g *verificationGuard) signIn(t *testing.T, set func(session sessions.Session)) {
	t.Helper()

	g.seed = set
	recorder := httptest.NewRecorder()
	g.router.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/sign-in", nil))
	require.Equal(t, http.StatusNoContent, recorder.Code, "建立会话的状态码")
	g.cookies = recorder.Result().Cookies()
	require.NotEmpty(t, g.cookies, "建立会话后的 cookie")
}

// visit 携带会话访问受保护的入口，poison 为 true 时这次请求保存不了会话。返回响应，以及这次请求之后会话里
// 是否还留有安全验证状态。
func (g *verificationGuard) visit(t *testing.T, poison bool) (verificationResponse, bool) {
	t.Helper()

	testsupport.InitTranslations(t)
	request := httptest.NewRequest(http.MethodGet, "/guarded", nil)
	for _, cookie := range g.cookies {
		request.AddCookie(cookie)
	}
	if poison {
		g.poison.AtRequestStart()
	}
	recorder := httptest.NewRecorder()
	g.router.ServeHTTP(recorder, request)
	response := verificationResponse{Status: recorder.Code, Body: recorder.Body.String()}
	if recorder.Code == http.StatusForbidden {
		require.NoError(t, jsonx.Unmarshal(recorder.Body.Bytes(), &response), "解析拒绝响应")
	}
	// 处理器可以多次保存会话，同名 cookie 以最后一个为准
	latest := map[string]*http.Cookie{}
	for _, cookie := range recorder.Result().Cookies() {
		latest[cookie.Name] = cookie
	}
	if len(latest) > 0 {
		g.cookies = g.cookies[:0]
		for _, cookie := range latest {
			g.cookies = append(g.cookies, cookie)
		}
	}

	probe := httptest.NewRequest(http.MethodGet, "/session", nil)
	for _, cookie := range g.cookies {
		probe.AddCookie(cookie)
	}
	stateRecorder := httptest.NewRecorder()
	g.router.ServeHTTP(stateRecorder, probe)
	var state struct {
		Verified bool `json:"verified"`
	}
	require.NoError(t, jsonx.Unmarshal(stateRecorder.Body.Bytes(), &state), "解析会话状态")
	return response, state.Verified
}

// staleVerification 是一种已经失效的安全验证状态。
type staleVerification struct {
	// name 用在断言信息里。
	name string
	// set 把这种失效的验证状态写进会话。
	set func(session sessions.Session)
	// message 是中间件拒绝请求时回应的消息 key。
	message string
	// code 是中间件拒绝请求时回应的 code。
	code string
}

// staleVerifications 列出三种已经失效的安全验证状态：属于别的用户、已经过期、时间戳的格式不对。
var staleVerifications = []staleVerification{
	{
		name: "属于别的用户",
		set: func(session sessions.Session) {
			session.Set(SecureVerificationSessionKey, time.Now().Unix())
			session.Set(SecureVerificationUserIDSessionKey, 48002)
		},
		message: i18n.MsgSecureVerifyInvalid,
		code:    "VERIFICATION_INVALID",
	},
	{
		name: "已经过期",
		set: func(session sessions.Session) {
			session.Set(SecureVerificationSessionKey, time.Now().Unix()-SecureVerificationTimeout-1)
			session.Set(SecureVerificationUserIDSessionKey, 48001)
		},
		message: i18n.MsgSecureVerifyExpired,
		code:    "VERIFICATION_EXPIRED",
	},
	{
		name: "时间戳格式不对",
		set: func(session sessions.Session) {
			session.Set(SecureVerificationSessionKey, "not-a-timestamp")
			session.Set(SecureVerificationUserIDSessionKey, 48001)
		},
		message: i18n.MsgSecureVerifyInvalid,
		code:    "VERIFICATION_INVALID",
	},
}

// assertVerificationMiddlewareLogsWhenStaleStateCannotBeCleared 安全验证中间件遇到会话里已经失效的验证状态：
// 清除它的时候保存不了会话，请求照常被拒绝，并留下带原因的系统错误日志，失效的状态仍留在会话里；会话存储
// 正常时同样被拒绝，不留系统错误日志，失效的状态从会话里清除。
func assertVerificationMiddlewareLogsWhenStaleStateCannotBeCleared(t *testing.T, verification gin.HandlerFunc) {
	t.Helper()

	for _, stale := range staleVerifications {
		guard := newVerificationGuard(48001, verification)
		guard.signIn(t, stale.set)
		logs := testsupport.CaptureSysError(t)

		rejected, stillVerified := guard.visit(t, true)
		if rejected.Status != http.StatusForbidden {
			t.Fatalf("%s：保存不了会话时的状态码 = %d, want %d（响应 %s）", stale.name, rejected.Status, http.StatusForbidden, rejected.Body)
		}
		assert.False(t, rejected.Success, "%s：响应不应为成功", stale.name)
		assert.Equal(t, testsupport.MessageOf(t, stale.message), rejected.Message, "%s：拒绝的提示", stale.name)
		assert.Equal(t, stale.code, rejected.Code, "%s：拒绝的 code", stale.name)
		assert.Contains(t, logs.String(), "clear secure verification session failed", "%s：系统错误日志应说明是清除安全验证状态失败", stale.name)
		assert.Contains(t, logs.String(), testsupport.SessionSaveFailure, "%s：系统错误日志应带着原因", stale.name)
		assert.True(t, stillVerified, "%s：清除没有保存时失效的验证状态仍留在会话里", stale.name)
		assert.False(t, guard.reached, "%s：请求不应到达受保护的入口", stale.name)

		logs.Reset()
		rejected, stillVerified = guard.visit(t, false)
		if rejected.Status != http.StatusForbidden {
			t.Fatalf("%s：会话存储正常时的状态码 = %d, want %d（响应 %s）", stale.name, rejected.Status, http.StatusForbidden, rejected.Body)
		}
		assert.Equal(t, stale.code, rejected.Code, "%s：会话存储正常时拒绝的 code", stale.name)
		assert.Empty(t, logs.String(), "%s：清除成功时不留系统错误日志", stale.name)
		assert.False(t, stillVerified, "%s：清除成功后失效的验证状态从会话里清除", stale.name)
	}
}

// 必须通过安全验证的中间件清除失效的验证状态时保存不了会话：请求照常被拒绝，并留下带原因的系统错误日志。
func TestSecureVerificationRequiredLogsWhenStaleStateCannotBeCleared(t *testing.T) {
	assertVerificationMiddlewareLogsWhenStaleStateCannotBeCleared(t, SecureVerificationRequiredScope("test_scope"))
}
