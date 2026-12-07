package middleware

import (
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/NookMux/NookMux/internal/common"
	"github.com/NookMux/NookMux/internal/httpapi/controller/testsupport"
	"github.com/NookMux/NookMux/internal/i18n"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	userstore "github.com/NookMux/NookMux/internal/store/user"
	"github.com/NookMux/NookMux/pkg/jsonx"
	"github.com/gin-contrib/sessions"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm/clause"
)

// authResponse 是携带登录态访问受保护入口得到的响应，以及这次请求之后会话里是否仍留有登录态。
type authResponse struct {
	Status   int
	Success  bool
	Message  string
	SignedIn bool
}

// authSessionGuard 是挂了文件会话与登录态认证的路由。POST /sign-in 按登录时写入的字段为用户 userID 建立会话，
// GET /protected 经登录态认证，reached 记录受保护的入口是否被调用。两个路由共用 dir 下的会话：router 的会话
// 存储照常；breakingRouter 在读出这次请求的会话之后删除 dir，这次请求里的每次会话保存都会失败。
type authSessionGuard struct {
	router         *gin.Engine
	breakingRouter *gin.Engine
	userID         int
	cookies        []*http.Cookie
	reached        bool
}

// newAuthSessionRouter 建一个路由：会话保存在 dir 下，breakSaves 为 true 时路由在读出会话之后删除 dir。
func newAuthSessionRouter(guard *authSessionGuard, auth gin.HandlerFunc, dir string, breakSaves bool) *gin.Engine {
	router := gin.New()
	router.Use(sessions.Sessions("session", testsupport.NewFileSessionStore(dir)))
	if breakSaves {
		router.Use(testsupport.BreakSessionSaves(dir))
	}
	router.POST("/sign-in", func(c *gin.Context) {
		session := sessions.Default(c)
		session.Set("id", guard.userID)
		session.Set("username", "session-user")
		session.Set("role", common.RoleCommonUser)
		session.Set("status", common.UserStatusEnabled)
		session.Set("group", "default")
		session.Set("auth_version", 1)
		if err := session.Save(); err != nil {
			c.Status(http.StatusInternalServerError)
			return
		}
		c.Status(http.StatusNoContent)
	})
	router.GET("/session", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"signed_in": sessions.Default(c).Get("id") != nil})
	})
	router.GET("/protected", auth, func(c *gin.Context) {
		guard.reached = true
		c.JSON(http.StatusOK, gin.H{"success": true})
	})
	return router
}

// newAuthSessionGuard 为用户 userID 建路由，受保护的入口经 auth 认证，会话保存在 dir 下。
func newAuthSessionGuard(userID int, auth gin.HandlerFunc, dir string) *authSessionGuard {
	gin.SetMode(gin.TestMode)
	guard := &authSessionGuard{userID: userID}
	guard.router = newAuthSessionRouter(guard, auth, dir, false)
	guard.breakingRouter = newAuthSessionRouter(guard, auth, dir, true)
	return guard
}

// signIn 为受保护入口的用户建立新的登录会话。
func (g *authSessionGuard) signIn(t *testing.T, dir string) {
	t.Helper()

	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("准备会话目录失败: %v", err)
	}
	g.reached = false
	recorder := httptest.NewRecorder()
	g.router.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/sign-in", nil))
	require.Equal(t, http.StatusNoContent, recorder.Code, "建立会话的状态码")
	g.cookies = recorder.Result().Cookies()
	require.NotEmpty(t, g.cookies, "建立会话后的 cookie")
}

// visit 携带会话访问受保护的入口，breakSaves 为 true 时这次请求保存不了会话。处理器可以多次保存会话，同名
// cookie 以最后一个为准。
func (g *authSessionGuard) visit(t *testing.T, breakSaves bool) authResponse {
	t.Helper()

	testsupport.InitTranslations(t)
	router := g.router
	if breakSaves {
		router = g.breakingRouter
	}
	request := httptest.NewRequest(http.MethodGet, "/protected", nil)
	request.Header.Set("New-Api-User", strconv.Itoa(g.userID))
	for _, cookie := range g.cookies {
		request.AddCookie(cookie)
	}
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, request)
	var response struct {
		Success bool
		Message string
	}
	require.NoError(t, jsonx.Unmarshal(recorder.Body.Bytes(), &response), "解析响应")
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
		SignedIn bool `json:"signed_in"`
	}
	require.NoError(t, jsonx.Unmarshal(stateRecorder.Body.Bytes(), &state), "解析会话状态")
	return authResponse{
		Status:   recorder.Code,
		Success:  response.Success,
		Message:  response.Message,
		SignedIn: state.SignedIn,
	}
}

// 用户已被禁用，登录态认证清除其会话时保存不了会话：请求仍按用户已被封禁拒绝，并留下带原因的系统错误日志，
// 受保护的入口不被调用；会话存储正常时同样拒绝，会话被清除，不留系统错误日志。
func TestSessionAuthLogsWhenClearedSessionCannotBeSaved(t *testing.T) {
	setupAuthAccessTokenTestDB(t)
	const userID = 49001
	createSessionUser(t, userID, "session-banned", common.RoleCommonUser, common.UserStatusEnabled)
	if err := dbstore.DB.Model(&userstore.User{}).Where(clause.Eq{Column: clause.Column{Name: "id"}, Value: userID}).
		Update("status", common.UserStatusDisabled).Error; err != nil {
		t.Fatalf("禁用用户: %v", err)
	}
	dir := t.TempDir()
	guard := newAuthSessionGuard(userID, UserAuth(), dir)
	guard.signIn(t, dir)
	logs := testsupport.CaptureSysError(t)

	rejected := guard.visit(t, true)
	assert.Equal(t, http.StatusOK, rejected.Status, "保存不了会话时的状态码")
	assert.False(t, rejected.Success, "保存不了会话时响应不应为成功")
	assert.Equal(t, testsupport.MessageOf(t, i18n.MsgAuthUserBanned), rejected.Message, "保存不了会话时的提示")
	assert.False(t, guard.reached, "保存不了会话时请求不应到达受保护的入口")
	assert.Contains(t, logs.String(), "failed to save cleared session", "系统错误日志应说明是保存清除后的会话失败")
	assert.Contains(t, logs.String(), testsupport.FileSessionStoreFailure, "系统错误日志应带着原因")

	logs.Reset()
	guard.signIn(t, dir)
	rejected = guard.visit(t, false)
	assert.Equal(t, testsupport.MessageOf(t, i18n.MsgAuthUserBanned), rejected.Message, "会话存储正常时的提示")
	assert.False(t, guard.reached, "会话存储正常时请求不应到达受保护的入口")
	assert.False(t, rejected.SignedIn, "清除成功后会话里不再有登录态")
	assert.Empty(t, logs.String(), "清除成功时不留系统错误日志")
}

// assertSessionAuthKeepsSessionWhenRevalidationReadFails 登录态认证重新校验时读取用户被数据库拒绝：请求回应数据库错误
// 并留下带原因的系统错误日志，受保护的入口不被调用，会话保持登录态；读取恢复后同一个会话照常通过，不留系统错误日志。
func assertSessionAuthKeepsSessionWhenRevalidationReadFails(t *testing.T, userID int) {
	t.Helper()

	dir := t.TempDir()
	guard := newAuthSessionGuard(userID, UserAuth(), dir)
	guard.signIn(t, dir)
	logs := testsupport.CaptureSysError(t)

	stop := testsupport.FailReads(t, testsupport.TableOf("users"))
	rejected := guard.visit(t, false)
	stop()
	assert.Equal(t, http.StatusInternalServerError, rejected.Status, "重新校验读取被拒绝时的状态码")
	assert.False(t, rejected.Success, "重新校验读取被拒绝时响应不应为成功")
	assert.Equal(t, testsupport.MessageOf(t, i18n.MsgDatabaseError), rejected.Message, "重新校验读取被拒绝时的提示")
	assert.False(t, guard.reached, "重新校验读取被拒绝时请求不应到达受保护的入口")
	assert.Contains(t, logs.String(), "authHelper session re-validation failed for user "+strconv.Itoa(userID),
		"系统错误日志应说明是哪个用户的会话重新校验失败")
	assert.Contains(t, logs.String(), testsupport.FaultError.Error(), "系统错误日志应带着原因")
	assert.True(t, rejected.SignedIn, "重新校验读取被拒绝时会话保持登录态")

	logs.Reset()
	allowed := guard.visit(t, false)
	assert.Equal(t, http.StatusOK, allowed.Status, "读取恢复后的状态码")
	assert.True(t, guard.reached, "读取恢复后同一个会话到达受保护的入口")
	assert.True(t, allowed.SignedIn, "读取恢复后会话仍是登录态")
	assert.Empty(t, logs.String(), "读取恢复后不留系统错误日志")
}

// assertSessionAuthClearsSessionWhenUserIsMissing 会话对应的用户已不存在：登录态认证清除会话并按会话过期拒绝，受保护的
// 入口不被调用；用户不存在是拒绝请求的原因，不留系统错误日志。
func assertSessionAuthClearsSessionWhenUserIsMissing(t *testing.T, userID int) {
	t.Helper()

	dir := t.TempDir()
	guard := newAuthSessionGuard(userID, UserAuth(), dir)
	guard.signIn(t, dir)
	logs := testsupport.CaptureSysError(t)

	rejected := guard.visit(t, false)
	assert.Equal(t, http.StatusUnauthorized, rejected.Status, "用户不存在时的状态码")
	assert.False(t, rejected.Success, "用户不存在时响应不应为成功")
	assert.Equal(t, testsupport.MessageOf(t, i18n.MsgAuthSessionExpired), rejected.Message, "用户不存在时的提示")
	assert.False(t, guard.reached, "用户不存在时请求不应到达受保护的入口")
	assert.False(t, rejected.SignedIn, "用户不存在时会话被清除")
	assert.Empty(t, logs.String(), "用户不存在是拒绝请求的原因，不是系统错误")
}

// assertUserAuthSeparatesAccessTokenDatabaseErrorFromInvalidToken 访问令牌认证读取账户被数据库拒绝：请求回应数据库错误
// 并留下带原因的系统错误日志，响应里不带数据库返回的原因；令牌确实无效时照常按访问令牌无效回应，不留系统错误日志。
func assertUserAuthSeparatesAccessTokenDatabaseErrorFromInvalidToken(t *testing.T, userID int, accessToken string) {
	t.Helper()

	router := gin.New()
	router.Use(sessions.Sessions("session", testsupport.NewCookieSessionStore()))
	router.GET("/protected", UserAuth(), func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"success": true})
	})
	logs := testsupport.CaptureSysError(t)
	visit := func(token string) testsupport.APIResponse {
		request := httptest.NewRequest(http.MethodGet, "/protected", nil)
		request.Header.Set("Authorization", "Bearer "+token)
		request.Header.Set("New-Api-User", strconv.Itoa(userID))
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, request)
		return testsupport.DecodeResponse(t, recorder)
	}

	stop := testsupport.FailReads(t, testsupport.TableOf("users"))
	failed := visit(accessToken)
	stop()
	assert.Equal(t, http.StatusInternalServerError, failed.Status, "读取账户被拒绝时的状态码")
	assert.Equal(t, testsupport.MessageOf(t, i18n.MsgDatabaseError), failed.Message, "读取账户被拒绝时的提示")
	assert.False(t, strings.Contains(failed.Body, testsupport.FaultError.Error()),
		"读取账户被拒绝时的响应不应带出数据库返回的原因：%s", failed.Body)
	assert.Contains(t, logs.String(), "ValidateAccessToken database error", "系统错误日志应说明是校验访问令牌时读取账户失败")
	assert.Contains(t, logs.String(), testsupport.FaultError.Error(), "系统错误日志应带着原因")

	logs.Reset()
	rejected := visit(accessToken + "-unknown")
	assert.Equal(t, http.StatusOK, rejected.Status, "令牌无效时的状态码")
	assert.Equal(t, testsupport.MessageOf(t, i18n.MsgAuthAccessTokenInvalid), rejected.Message, "令牌无效时的提示")
	assert.Empty(t, logs.String(), "令牌无效是拒绝请求的原因，不是系统错误")
}

// 登录态认证重新校验时读取用户被数据库拒绝：会话保持登录态，请求回应数据库错误并留下带原因的系统错误日志。
func TestSessionAuthLogsWhenRevalidationReadFails(t *testing.T) {
	setupAuthAccessTokenTestDB(t)
	const userID = 49002
	testsupport.SeedUser(t, "session-revalidate", map[string]any{"id": userID})
	assertSessionAuthKeepsSessionWhenRevalidationReadFails(t, userID)
}

// 登录态认证遇到已不存在的用户：清除会话并按会话过期拒绝，不留系统错误日志。
func TestSessionAuthClearsSessionWhenUserIsMissing(t *testing.T) {
	setupAuthAccessTokenTestDB(t)
	const userID = 49004
	testsupport.SeedUser(t, "session-missing", map[string]any{"id": userID})
	if err := dbstore.DB.Unscoped().Where(clause.Eq{Column: clause.Column{Name: "id"}, Value: userID}).Delete(&userstore.User{}).Error; err != nil {
		t.Fatalf("删除用户: %v", err)
	}
	assertSessionAuthClearsSessionWhenUserIsMissing(t, userID)
}

// 访问令牌认证读取账户被数据库拒绝时回应数据库错误；令牌无效时照常按访问令牌无效回应。
func TestUserAuthLogsAccessTokenDatabaseError(t *testing.T) {
	setupAuthAccessTokenTestDB(t)
	const accessToken = "auth-log-access-token"
	userID := testsupport.SeedUser(t, "token-owner", map[string]any{"role": common.RoleRootUser, "access_token": accessToken})
	assertUserAuthSeparatesAccessTokenDatabaseErrorFromInvalidToken(t, userID, accessToken)
}

// tokenAuthCase 是一种读取令牌所属用户的令牌认证中间件：auth 是中间件，logText 是读取用户被数据库拒绝时
// 系统错误日志里说明这一步的文字。
type tokenAuthCase struct {
	name    string
	auth    func() func(c *gin.Context)
	logText string
}

// tokenAuthCases 列出读取令牌所属用户的两种令牌认证中间件。
var tokenAuthCases = []tokenAuthCase{
	{name: "TokenAuth", auth: TokenAuth, logText: "TokenAuth user cache error"},
	{name: "TokenAuthReadOnly", auth: TokenAuthReadOnly, logText: "TokenAuthReadOnly user cache error"},
}

// tokenAuthReply 是被令牌认证拒绝后的响应：状态码与提示。中继接口的提示在 error.message，只读接口的提示在 message。
type tokenAuthReply struct {
	status  int
	message string
}

// decodeTokenAuthReply 解析令牌认证的响应。
func decodeTokenAuthReply(t *testing.T, recorder *httptest.ResponseRecorder) tokenAuthReply {
	t.Helper()

	var body struct {
		Success bool   `json:"success"`
		Message string `json:"message"`
		Error   struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	require.NoError(t, jsonx.Unmarshal(recorder.Body.Bytes(), &body), "解析响应")
	if body.Error.Message != "" {
		return tokenAuthReply{status: recorder.Code, message: body.Error.Message}
	}
	return tokenAuthReply{status: recorder.Code, message: body.Message}
}

// systemErrorLines 取出日志里的系统错误日志。中继接口拒绝请求时还会写一条请求错误日志，它与系统错误日志共用
// 输出端，但不是系统错误。
func systemErrorLines(logs string) []string {
	var lines []string
	for _, line := range strings.Split(logs, "\n") {
		if strings.HasPrefix(line, "[SYS]") {
			lines = append(lines, line)
		}
	}
	return lines
}

// assertTokenAuthSeparatesMissingUserFromDatabaseError 令牌认证中间件 tc 读取令牌所属的用户：用户已不存在时按无效令牌
// 回应，不留系统错误日志；读取用户被数据库拒绝时回应数据库错误并留下带原因的系统错误日志，响应里不带数据库返回的
// 原因；读取恢复后同一个令牌照常通过。ownedTokenKey 属于启用状态的用户，orphanTokenKey 的用户已不存在。
func assertTokenAuthSeparatesMissingUserFromDatabaseError(t *testing.T, tc tokenAuthCase, ownedTokenKey, orphanTokenKey string) {
	t.Helper()

	testsupport.InitTranslations(t)
	gin.SetMode(gin.TestMode)
	reached := false
	router := gin.New()
	router.GET("/protected", tc.auth(), func(c *gin.Context) {
		reached = true
		c.JSON(http.StatusOK, gin.H{"success": true})
	})
	logs := testsupport.CaptureSysError(t)
	visit := func(key string) tokenAuthReply {
		t.Helper()

		reached = false
		request := httptest.NewRequest(http.MethodGet, "/protected", nil)
		request.Header.Set("Authorization", "Bearer "+key)
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, request)
		return decodeTokenAuthReply(t, recorder)
	}

	missing := visit(orphanTokenKey)
	assert.Equal(t, http.StatusUnauthorized, missing.status, "用户不存在时的状态码")
	assert.Contains(t, missing.message, testsupport.MessageOf(t, i18n.MsgInvalidToken), "用户不存在时的提示")
	assert.False(t, reached, "用户不存在时请求不应到达受保护的入口")
	assert.Empty(t, systemErrorLines(logs.String()), "用户不存在是拒绝请求的原因，不是系统错误")

	stop := testsupport.FailReads(t, testsupport.TableOf("users"))
	failed := visit(ownedTokenKey)
	stop()
	assert.Equal(t, http.StatusInternalServerError, failed.status, "读取用户被拒绝时的状态码")
	assert.Contains(t, failed.message, testsupport.MessageOf(t, i18n.MsgDatabaseError), "读取用户被拒绝时的提示")
	assert.False(t, strings.Contains(failed.message, testsupport.FaultError.Error()),
		"读取用户被拒绝时的响应不应带出数据库返回的原因：%s", failed.message)
	assert.False(t, reached, "读取用户被拒绝时请求不应到达受保护的入口")
	assert.Contains(t, logs.String(), tc.logText, "系统错误日志应说明是读取用户失败")
	assert.Contains(t, logs.String(), testsupport.FaultError.Error(), "系统错误日志应带着原因")

	logs.Reset()
	allowed := visit(ownedTokenKey)
	assert.Equal(t, http.StatusOK, allowed.status, "读取恢复后的状态码")
	assert.True(t, reached, "读取恢复后请求到达受保护的入口")
	assert.Empty(t, systemErrorLines(logs.String()), "读取恢复后不留系统错误日志")
}

// 令牌认证与只读令牌认证遇到已不存在的用户（令牌在库里没有对应的用户行）时按无效令牌回应，不留系统错误日志；
// 读取用户被数据库拒绝时回应数据库错误并留下带原因的系统错误日志。
func TestTokenAuthSeparatesMissingUserFromDatabaseError(t *testing.T) {
	for _, tc := range tokenAuthCases {
		t.Run(tc.name, func(t *testing.T) {
			setupAuthAccessTokenTestDB(t)
			ownedTokenKey, orphanTokenKey := "auth-owner-"+tc.name, "auth-orphan-"+tc.name
			seedEnabledToken(t, testsupport.SeedUser(t, "auth-owner-"+tc.name, nil), ownedTokenKey)
			// 令牌属于库里不存在的用户。
			seedEnabledToken(t, 49099, orphanTokenKey)
			assertTokenAuthSeparatesMissingUserFromDatabaseError(t, tc, ownedTokenKey, orphanTokenKey)
		})
	}
}
