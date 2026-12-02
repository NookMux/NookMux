package usercontroller

import (
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/NookMux/NookMux/internal/common"
	"github.com/NookMux/NookMux/internal/httpapi/controller/testsupport"
	"github.com/NookMux/NookMux/internal/i18n"
	"github.com/NookMux/NookMux/internal/infra/security"
	"github.com/gin-contrib/sessions"
	"github.com/gin-gonic/gin"
)

// newEmailBindRouters 建一个把会话文件保存在 dir 下的路由。路由里 POST /sign-in 为用户 userID 建立登录
// 会话，POST /api/oauth/email/bind 绑定邮箱；breakSaves 为 true 时路由在请求读取会话之后删除 dir，此后这次
// 请求保存不了会话。
func newEmailBindRouters(userID int, dir string, breakSaves bool) *gin.Engine {
	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.Use(sessions.Sessions("session", testsupport.NewFileSessionStore(dir)))
	if breakSaves {
		router.Use(testsupport.BreakSessionSaves(dir))
	}
	router.POST("/sign-in", func(c *gin.Context) {
		session := sessions.Default(c)
		session.Set("id", userID)
		if err := session.Save(); err != nil {
			c.Status(http.StatusInternalServerError)
			return
		}
		c.Status(http.StatusNoContent)
	})
	router.POST("/api/oauth/email/bind", EmailBind)
	return router
}

// signIn 经 router 建立登录会话，返回会话 cookie。
func signInForEmailBind(t *testing.T, router *gin.Engine) []*http.Cookie {
	t.Helper()

	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/sign-in", nil))
	if recorder.Code != http.StatusNoContent {
		t.Fatalf("建立会话的状态码 = %d, want %d", recorder.Code, http.StatusNoContent)
	}
	return recorder.Result().Cookies()
}

// 绑定邮箱时账户已被禁用，清除登录会话保存不了：仍按「用户已被禁用」拒绝绑定，并留下带原因的系统错误日志；
// 会话存储正常时同样拒绝，不留系统错误日志。
func TestEmailBindLogsWhenDisabledUserSessionCannotBeCleared(t *testing.T) {
	testsupport.SetupSecureVerificationTestDB(t)
	testsupport.InitTranslations(t)
	userID := testsupport.SeedUser(t, "email-bind-disabled", map[string]any{"status": common.UserStatusDisabled})
	const email = "email-bind-disabled@example.com"
	security.RegisterVerificationCodeWithKey(email, "123456", security.EmailVerificationPurpose)
	dir := t.TempDir()
	logs := testsupport.CaptureSysError(t)

	bind := func(router *gin.Engine, cookies []*http.Cookie) testsupport.APIResponse {
		request := httptest.NewRequest(http.MethodPost, "/api/oauth/email/bind",
			strings.NewReader(`{"email":"email-bind-disabled@example.com","code":"123456"}`))
		for _, cookie := range cookies {
			request.AddCookie(cookie)
		}
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, request)
		return testsupport.DecodeResponse(t, recorder)
	}

	cookies := signInForEmailBind(t, newEmailBindRouters(userID, dir, false))
	rejected := bind(newEmailBindRouters(userID, dir, true), cookies)
	testsupport.AssertAPIFailure(t, rejected, i18n.MsgUserBanned)
	if !strings.Contains(logs.String(), "clear session of disabled user during email bind failed") {
		t.Errorf("清除会话失败后没有留下系统错误日志，日志：%s", logs.String())
	}
	if !strings.Contains(logs.String(), testsupport.FileSessionStoreFailure) {
		t.Errorf("系统错误日志没有带着会话存储的原因，日志：%s", logs.String())
	}

	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("恢复会话目录失败: %v", err)
	}
	logs.Reset()
	cookies = signInForEmailBind(t, newEmailBindRouters(userID, dir, false))
	testsupport.AssertAPIFailure(t, bind(newEmailBindRouters(userID, dir, false), cookies), i18n.MsgUserBanned)
	if logs.String() != "" {
		t.Errorf("会话存储正常时不留系统错误日志，日志：%s", logs.String())
	}
}
