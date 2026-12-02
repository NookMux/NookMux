package oauthcontroller

import (
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/NookMux/NookMux/internal/common"
	secureverificationcontroller "github.com/NookMux/NookMux/internal/httpapi/controller/secure_verification"
	"github.com/NookMux/NookMux/internal/httpapi/controller/testsupport"
	"github.com/NookMux/NookMux/internal/i18n"
	"github.com/NookMux/NookMux/internal/oauth"
	"github.com/gin-contrib/sessions"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// oauthBindCallback 是已登录用户带着第三方授权回调和作用域为 oauth_bind 的安全验证访问绑定入口的请求。
const oauthBindCallback = "/api/oauth/oauth-bind-disabled?code=abc&state=state-123"

// newOAuthBindRouters 建一个把会话文件保存在 dir 下的路由。路由里 POST /sign-in 为用户 userID 建立带着
// OAuth 状态与 oauth_bind 作用域安全验证的登录会话，GET /api/oauth/:provider 是第三方授权回调；
// breakSaves 为 true 时路由在请求读取会话之后删除 dir，此后这次请求保存不了会话。
func newOAuthBindRouters(userID int, dir string, breakSaves bool) *gin.Engine {
	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.Use(sessions.Sessions("session", testsupport.NewFileSessionStore(dir)))
	if breakSaves {
		router.Use(testsupport.BreakSessionSaves(dir))
	}
	router.POST("/sign-in", func(c *gin.Context) {
		session := sessions.Default(c)
		session.Set("id", userID)
		session.Set("username", "oauth-bind-disabled")
		session.Set("oauth_state", "state-123")
		session.Set(secureverificationcontroller.SecureVerificationSessionKey, time.Now().Unix())
		session.Set(secureverificationcontroller.SecureVerificationUserIDSessionKey, userID)
		session.Set(secureverificationcontroller.SecureVerificationScopeSessionKey, secureverificationcontroller.ScopeOAuthBind)
		if err := session.Save(); err != nil {
			c.Status(http.StatusInternalServerError)
			return
		}
		c.Status(http.StatusNoContent)
	})
	router.GET("/api/oauth/:provider", HandleOAuth)
	return router
}

// signInForOAuthBind 经 router 建立登录会话，返回会话 cookie。
func signInForOAuthBind(t *testing.T, router *gin.Engine) []*http.Cookie {
	t.Helper()

	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/sign-in", nil))
	if recorder.Code != http.StatusNoContent {
		t.Fatalf("建立会话的状态码 = %d, want %d", recorder.Code, http.StatusNoContent)
	}
	return recorder.Result().Cookies()
}

// 绑定第三方账号时账户已被禁用，清除登录会话保存不了：仍按「账号已被禁用」拒绝绑定，第三方账号没有被绑定，
// 并留下带原因的系统错误日志；会话存储正常时同样拒绝，不留系统错误日志。
func TestOAuthBindLogsWhenDisabledUserSessionCannotBeCleared(t *testing.T) {
	testsupport.SetupSecureVerificationTestDB(t)
	testsupport.InitTranslations(t)
	oauth.Register("oauth-bind-disabled", &oauthBindTestProvider{})
	userID := testsupport.SeedUser(t, "oauth-bind-disabled", map[string]any{"status": common.UserStatusDisabled})
	dir := t.TempDir()
	logs := testsupport.CaptureSysError(t)

	callback := func(router *gin.Engine, cookies []*http.Cookie) testsupport.APIResponse {
		request := httptest.NewRequest(http.MethodGet, oauthBindCallback, nil)
		for _, cookie := range cookies {
			request.AddCookie(cookie)
		}
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, request)
		return testsupport.DecodeResponse(t, recorder)
	}

	rejected := callback(newOAuthBindRouters(userID, dir, true), signInForOAuthBind(t, newOAuthBindRouters(userID, dir, false)))
	testsupport.AssertAPIFailure(t, rejected, i18n.MsgOAuthUserBanned)
	if !strings.Contains(logs.String(), "clear session of disabled user during oauth bind failed") {
		t.Errorf("清除会话失败后没有留下系统错误日志，日志：%s", logs.String())
	}
	if !strings.Contains(logs.String(), testsupport.FileSessionStoreFailure) {
		t.Errorf("系统错误日志没有带着会话存储的原因，日志：%s", logs.String())
	}

	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("恢复会话目录失败: %v", err)
	}
	logs.Reset()
	cookies := signInForOAuthBind(t, newOAuthBindRouters(userID, dir, false))
	testsupport.AssertAPIFailure(t, callback(newOAuthBindRouters(userID, dir, false), cookies), i18n.MsgOAuthUserBanned)
	if logs.String() != "" {
		t.Errorf("会话存储正常时不留系统错误日志，日志：%s", logs.String())
	}
	user, found := testsupport.LoadUser(t, userID)
	require.True(t, found, "读回用户")
	assert.Empty(t, user.GitHubId, "被拒绝的绑定不应写入第三方账号")
}
