package usercontroller_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/NookMux/NookMux/internal/common"
	"github.com/NookMux/NookMux/internal/common/logtest"
	"github.com/NookMux/NookMux/internal/domain/shared"
	"github.com/NookMux/NookMux/internal/httpapi/controller/testsupport"
	usercontroller "github.com/NookMux/NookMux/internal/httpapi/controller/user"
	"github.com/NookMux/NookMux/internal/i18n"
	"github.com/NookMux/NookMux/internal/infra/security"
	tokenstore "github.com/NookMux/NookMux/internal/store/token"
	"github.com/gin-contrib/sessions"
	"github.com/gin-gonic/gin"
)

// loginRouter 建一个带 cookie 会话的路由，POST /api/user/login 是登录接口。poison 挂在会话中间件之后，用来让
// 指定的请求保存不了会话。
func loginRouter(poison *testsupport.SessionPoison) *gin.Engine {
	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.Use(sessions.Sessions("session", testsupport.NewCookieSessionStore()))
	router.Use(poison.Middleware())
	router.POST("/api/user/login", usercontroller.Login)
	return router
}

// login 经 router 以 username、password 登录。
func login(t *testing.T, router *gin.Engine, username, password string) testsupport.APIResponse {
	t.Helper()

	testsupport.InitTranslations(t)
	body := fmt.Sprintf("{\"username\":%q,\"password\":%q}", username, password)
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/api/user/login", strings.NewReader(body)))
	return testsupport.DecodeResponse(t, recorder)
}

// seedLoginUser 写入一个口令为 password 的启用用户，返回主键。
func seedLoginUser(t *testing.T, username, password string) int {
	t.Helper()

	hash, err := security.Password2Hash(password)
	if err != nil {
		t.Fatalf("生成口令的哈希失败: %v", err)
	}
	return testsupport.SeedUser(t, username, map[string]any{"password": hash})
}

// 登录时保存不了会话：无论是不需要两步验证的账户还是已启用两步验证的账户，登录都回应会话保存失败并留下带原因的
// 系统错误日志；会话存储正常时照常登录。
func TestLoginLogsWhenSessionCannotBeSaved(t *testing.T) {
	openUserAuthVersionTestDB(t)
	const (
		password      = "password-123"
		plainUsername = "login-session"
		twoFAUsername = "login-session-2fa"
	)
	previousEnabled := common.PasswordLoginEnabled
	common.PasswordLoginEnabled = true
	t.Cleanup(func() { common.PasswordLoginEnabled = previousEnabled })
	seedLoginUser(t, plainUsername, password)
	twoFAID := seedLoginUser(t, twoFAUsername, password)
	testsupport.SeedTwoFA(t, twoFAID, time.Time{})
	poison := &testsupport.SessionPoison{}
	router := loginRouter(poison)
	logs := testsupport.CaptureSysError(t)

	poison.AtRequestStart()
	failed := login(t, router, plainUsername, password)
	testsupport.AssertAPIFailure(t, failed, i18n.MsgUserSessionSaveFailed)
	logtest.AssertSysErrorContains(t, logs, "failed to save login session")
	logtest.AssertSysErrorContains(t, logs, testsupport.SessionSaveFailure)

	logs.Reset()
	poison.AtRequestStart()
	failed = login(t, router, twoFAUsername, password)
	testsupport.AssertAPIFailure(t, failed, i18n.MsgUserSessionSaveFailed)
	logtest.AssertSysErrorContains(t, logs, "failed to save pending 2fa session")
	logtest.AssertSysErrorContains(t, logs, testsupport.SessionSaveFailure)

	logs.Reset()
	testsupport.AssertAPISuccess(t, login(t, router, plainUsername, password))
	if logs.String() != "" {
		t.Errorf("会话存储正常时登录不留系统错误日志，日志：%s", logs.String())
	}
}

// 登录时读取账户失败、或账户已启用两步验证而读取两步验证状态失败：登录回应登录服务暂时不可用，并留下带原因的
// 系统错误日志。
func TestLoginLogsDatabaseReadFailures(t *testing.T) {
	openUserAuthVersionTestDB(t)
	const (
		password = "password-123"
	)
	seedLoginUser(t, "login-read-failure", password)
	twoFAID := seedLoginUser(t, "login-2fa-read-failure", password)
	testsupport.SeedTwoFA(t, twoFAID, time.Time{})
	poison := &testsupport.SessionPoison{}
	router := loginRouter(poison)
	logs := testsupport.CaptureSysError(t)

	stop := testsupport.FailReads(t, testsupport.TableOf("users"))
	failed := login(t, router, "login-read-failure", password)
	stop()
	testsupport.AssertAPIFailure(t, failed, i18n.MsgUserLoginUnavailable)
	logtest.AssertSysErrorContains(t, logs, "Login database error for user login-read-failure")
	logtest.AssertSysErrorContains(t, logs, testsupport.FaultError.Error())

	logs.Reset()
	stop = testsupport.FailReads(t, testsupport.TableOf("two_fas"))
	failed = login(t, router, "login-2fa-read-failure", password)
	stop()
	testsupport.AssertAPIFailure(t, failed, i18n.MsgUserLoginUnavailable)
	logtest.AssertSysErrorContains(t, logs, "Login 2FA status error for user login-2fa-read-failure")
	logtest.AssertSysErrorContains(t, logs, testsupport.FaultError.Error())
}

// 注册后写入默认令牌失败：注册回应默认令牌生成失败，并留下带原因的系统错误日志。
func TestRegisterLogsWhenDefaultTokenCannotBeInserted(t *testing.T) {
	openUserAuthVersionTestDB(t, &tokenstore.Token{})
	previousDefaultToken := shared.GenerateDefaultToken
	shared.GenerateDefaultToken = true
	t.Cleanup(func() { shared.GenerateDefaultToken = previousDefaultToken })
	testsupport.EnableRegistration(t)
	logs := testsupport.CaptureSysError(t)
	request := testsupport.Request{
		Method: http.MethodPost,
		Target: "/api/user/register",
		Body:   "{\"username\":\"register-token\",\"password\":\"password-123\"}",
	}

	stop := testsupport.FailCreates(t, testsupport.TableOf("tokens"))
	failed := testsupport.Call(t, usercontroller.Register, request)
	stop()
	testsupport.AssertAPIFailure(t, failed, i18n.MsgUserDefaultTokenFailed)
	logtest.AssertSysErrorContains(t, logs, "failed to insert default token")
	logtest.AssertSysErrorContains(t, logs, testsupport.FaultError.Error())
	if count := testsupport.CountUsers(t, "username", "register-token"); count != 1 {
		t.Errorf("默认令牌写入失败后已注册的用户数为 %d, want 1", count)
	}
}
