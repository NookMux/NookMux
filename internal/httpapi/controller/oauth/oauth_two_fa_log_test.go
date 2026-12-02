package oauthcontroller_test

import (
	"bytes"
	"strings"
	"testing"
	"time"

	oauthcontroller "github.com/NookMux/NookMux/internal/httpapi/controller/oauth"
	"github.com/NookMux/NookMux/internal/httpapi/controller/testsupport"
	"github.com/NookMux/NookMux/internal/i18n"
	"github.com/NookMux/NookMux/internal/oauth"
	logstore "github.com/NookMux/NookMux/internal/store/log"
	twofastore "github.com/NookMux/NookMux/internal/store/twofa"
	userstore "github.com/NookMux/NookMux/internal/store/user"
	"github.com/gin-contrib/sessions"
	"github.com/gin-gonic/gin"
)

// assertOAuthSysErrorContains 断言系统错误日志 logs 里含有 contain。
func assertOAuthSysErrorContains(t *testing.T, logs *bytes.Buffer, contain string) {
	t.Helper()

	if !strings.Contains(logs.String(), contain) {
		t.Errorf("没有留下含 %q 的系统错误日志，日志：%s", contain, logs.String())
	}
}

// openOAuthTwoFALogTestDB 准备 OAuth 登录用到的表。
func openOAuthTwoFALogTestDB(t *testing.T) {
	t.Helper()

	gin.SetMode(gin.TestMode)
	testsupport.OpenTestDB(t, &userstore.User{}, &twofastore.TwoFA{}, &logstore.Log{})
}

// OAuth 登录找到已绑定第三方账号的用户之后，读取该用户的两步验证状态失败：登录回应登录服务暂时不可用，并留下
// 带原因的系统错误日志；读取正常时照常登录。
func TestOAuthLoginLogsWhenTwoFAStatusCannotBeRead(t *testing.T) {
	openOAuthTwoFALogTestDB(t)
	const providerUserID = "oauth-2fa-status-uid"
	userID := testsupport.SeedUser(t, "oauth-2fa-status", map[string]any{"github_id": providerUserID})
	oauth.Register("oauth-2fa-status", &mergeProvider{providerUserID: providerUserID})
	router := oauthLoginRouter()
	logs := testsupport.CaptureSysError(t)

	stop := testsupport.FailReads(t, testsupport.TableOf("two_fas"))
	failed := performOAuthLogin(t, router, "oauth-2fa-status")
	stop()
	testsupport.AssertAPIFailure(t, failed, i18n.MsgUserLoginUnavailable)
	assertOAuthSysErrorContains(t, logs, "OAuth login 2FA status error for user")
	assertOAuthSysErrorContains(t, logs, testsupport.FaultError.Error())

	logs.Reset()
	done := performOAuthLogin(t, router, "oauth-2fa-status")
	testsupport.AssertAPISuccess(t, done)
	var signedIn struct {
		ID int `json:"id"`
	}
	testsupport.DecodeData(t, done, &signedIn)
	if signedIn.ID != userID {
		t.Errorf("读取正常时登录的用户为 %d, want %d", signedIn.ID, userID)
	}
	if logs.String() != "" {
		t.Errorf("读取正常时登录不留系统错误日志，日志：%s", logs.String())
	}
}

// poisonedOAuthLoginRouter 与 oauthLoginRouter 相同，另外在写入 OAuth state 之后挂上 poison：poison 生效的请求
// 到了登录回调就保存不了会话。
func poisonedOAuthLoginRouter(poison *testsupport.SessionPoison) *gin.Engine {
	router := gin.New()
	router.Use(sessions.Sessions("session", testsupport.NewCookieSessionStore()))
	router.Use(func(c *gin.Context) {
		session := sessions.Default(c)
		session.Set("oauth_state", "state-123")
		if err := session.Save(); err != nil {
			_ = c.Error(err)
			c.Abort()
			return
		}
		c.Next()
	})
	router.Use(poison.Middleware())
	router.GET("/api/oauth/:provider", oauthcontroller.HandleOAuth)
	return router
}

// 已启用两步验证的账户经 OAuth 登录：保存待验证的会话失败时，登录回应会话保存失败并留下带原因的系统错误日志。
func TestOAuthLoginLogsWhenPendingSessionCannotBeSaved(t *testing.T) {
	openOAuthTwoFALogTestDB(t)
	const providerUserID = "oauth-2fa-pending-uid"
	userID := testsupport.SeedUser(t, "oauth-2fa-pending", map[string]any{"github_id": providerUserID})
	testsupport.SeedTwoFA(t, userID, time.Time{})
	oauth.Register("oauth-2fa-pending", &mergeProvider{providerUserID: providerUserID})
	poison := &testsupport.SessionPoison{}
	router := poisonedOAuthLoginRouter(poison)
	logs := testsupport.CaptureSysError(t)

	poison.AtRequestStart()
	failed := performOAuthLogin(t, router, "oauth-2fa-pending")
	testsupport.AssertAPIFailure(t, failed, i18n.MsgUserSessionSaveFailed)
	assertOAuthSysErrorContains(t, logs, "failed to save pending 2fa session")
	assertOAuthSysErrorContains(t, logs, testsupport.SessionSaveFailure)
}
