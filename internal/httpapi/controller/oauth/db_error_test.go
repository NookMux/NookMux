package oauthcontroller_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/NookMux/NookMux/internal/common"
	oauthcontroller "github.com/NookMux/NookMux/internal/httpapi/controller/oauth"
	secureverificationcontroller "github.com/NookMux/NookMux/internal/httpapi/controller/secure_verification"
	"github.com/NookMux/NookMux/internal/httpapi/controller/testsupport"
	"github.com/NookMux/NookMux/internal/i18n"
	"github.com/NookMux/NookMux/internal/oauth"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	logstore "github.com/NookMux/NookMux/internal/store/log"
	twofastore "github.com/NookMux/NookMux/internal/store/twofa"
	userstore "github.com/NookMux/NookMux/internal/store/user"
	"github.com/gin-contrib/sessions"
	"github.com/gin-gonic/gin"
)

// mergeProvider 是按 GitHub 绑定列落库的测试服务商：返回的第三方账号尚未绑定，
// 邮箱已在系统里登记，回调因此走邮箱合并分支。
type mergeProvider struct {
	providerUserID string
	email          string
}

func (p *mergeProvider) GetName() string { return "EmailMergeTest" }

func (p *mergeProvider) IsEnabled() bool { return true }

func (p *mergeProvider) ExchangeToken(context.Context, string, *gin.Context) (*oauth.OAuthToken, error) {
	return &oauth.OAuthToken{AccessToken: "merge-token"}, nil
}

func (p *mergeProvider) GetUserInfo(context.Context, *oauth.OAuthToken) (*oauth.OAuthUser, error) {
	return &oauth.OAuthUser{ProviderUserID: p.providerUserID, Username: "merge-login", Email: p.email}, nil
}

func (p *mergeProvider) IsUserIDTaken(providerUserID string) (bool, error) {
	return userstore.IsGitHubIdAlreadyTaken(providerUserID)
}

func (p *mergeProvider) FillUserByProviderID(user *userstore.User, providerUserID string) error {
	user.GitHubId = providerUserID
	return user.FillUserByGitHubId()
}

func (p *mergeProvider) SetProviderUserID(user *userstore.User, providerUserID string) {
	user.GitHubId = providerUserID
}

func (p *mergeProvider) BindColumn() string { return "github_id" }

// oauthLoginRouter 的会话携带 OAuth state 与可选的邀请码 affCode，回调走登录路径而不是绑定路径。
func oauthLoginRouter(affCode ...string) *gin.Engine {
	router := gin.New()
	router.Use(sessions.Sessions("session", testsupport.NewCookieSessionStore()))
	router.Use(func(c *gin.Context) {
		session := sessions.Default(c)
		session.Set("oauth_state", "state-123")
		if len(affCode) > 0 && affCode[0] != "" {
			session.Set("aff", affCode[0])
		}
		if err := session.Save(); err != nil {
			_ = c.Error(err)
			c.Abort()
			return
		}
		c.Next()
	})
	router.GET("/api/oauth/:provider", oauthcontroller.HandleOAuth)
	return router
}

// oauthBindRouter 的会话以 userID 的身份登录，携带 OAuth state 与绑定作用域的安全验证态，
// 回调走绑定路径而不是登录路径。
func oauthBindRouter(userID int) *gin.Engine {
	router := gin.New()
	router.Use(sessions.Sessions("session", testsupport.NewCookieSessionStore()))
	router.Use(func(c *gin.Context) {
		session := sessions.Default(c)
		session.Set("id", userID)
		session.Set("username", fmt.Sprintf("bind-user-%d", userID))
		session.Set("oauth_state", "state-123")
		session.Set(secureverificationcontroller.SecureVerificationSessionKey, time.Now().Unix())
		session.Set(secureverificationcontroller.SecureVerificationUserIDSessionKey, userID)
		session.Set(secureverificationcontroller.SecureVerificationScopeSessionKey, secureverificationcontroller.ScopeOAuthBind)
		if err := session.Save(); err != nil {
			_ = c.Error(err)
			c.Abort()
			return
		}
		c.Next()
	})
	router.GET("/api/oauth/:provider", oauthcontroller.HandleOAuth)
	return router
}

// performOAuthLogin 经 name 对应的服务商完成一次 OAuth 回调。
func performOAuthLogin(t *testing.T, router *gin.Engine, name string) testsupport.APIResponse {
	t.Helper()

	if err := i18n.Init(); err != nil {
		t.Fatalf("初始化 i18n 失败: %v", err)
	}
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/api/oauth/"+name+"?code=abc&state=state-123", nil))
	return testsupport.DecodeResponse(t, recorder)
}

// assertOAuthEmailMergeStopsOnCountFailure 邮箱合并前的唯一性计数失败时，OAuth 登录
// 回应数据库错误：既有账号的绑定不变，也不新建重复邮箱的账号。
func assertOAuthEmailMergeStopsOnCountFailure(t *testing.T) {
	t.Helper()

	const email = "oauth-merge@example.com"
	ownerID := testsupport.SeedUser(t, "merge-owner", map[string]any{"email": email})
	testsupport.EnableRegistration(t)
	router := oauthLoginRouter()

	// 对照：读取正常时，未绑定的第三方账号凭邮箱合并到既有账号。
	oauth.Register("merge-control", &mergeProvider{providerUserID: "control-uid", email: email})
	merged := performOAuthLogin(t, router, "merge-control")
	testsupport.AssertAPISuccess(t, merged)
	if user, found := testsupport.LoadUser(t, ownerID); !found || user.GitHubId != "control-uid" {
		t.Errorf("读取正常时第三方账号未合并到既有账号（用户存在 %v）", found)
	}

	// 唯一性计数是对 users 表的 count(*) 读取。
	oauth.Register("merge-failing", &mergeProvider{providerUserID: "failing-uid", email: email})
	stop := testsupport.FailReads(t, testsupport.CountOf("users"))
	failed := performOAuthLogin(t, router, "merge-failing")
	stop()
	testsupport.AssertAPIFailure(t, failed, i18n.MsgDatabaseError)
	if user, found := testsupport.LoadUser(t, ownerID); !found || user.GitHubId != "control-uid" {
		t.Errorf("计数失败后既有账号的绑定被改写（用户存在 %v）", found)
	}
	if count := testsupport.CountUsers(t, "email", email); count != 1 {
		t.Errorf("计数失败后邮箱 %s 对应 %d 个用户，want 仅有既有账号", email, count)
	}
}

func TestOAuthEmailMergeStopsOnCountFailure(t *testing.T) {
	gin.SetMode(gin.TestMode)
	testsupport.OpenTestDB(t, &userstore.User{}, &twofastore.TwoFA{}, &logstore.Log{})
	assertOAuthEmailMergeStopsOnCountFailure(t)
}

// userIDByGitHubID 返回绑定了指定 GitHub 账号的未软删除用户的 id。
func userIDByGitHubID(t *testing.T, githubID string) int {
	t.Helper()

	var ids []int
	if err := dbstore.DB.Model(&userstore.User{}).Where("github_id = ?", githubID).Pluck("id", &ids).Error; err != nil {
		t.Fatalf("读回 GitHub 账号 %s 的用户主键失败: %v", githubID, err)
	}
	if len(ids) != 1 {
		t.Fatalf("GitHub 账号 %s 的用户主键 = %v, want 恰好一个", githubID, ids)
	}
	return ids[0]
}

// countUsersByGitHubID 统计绑定了指定 GitHub 账号的未软删除用户数。
func countUsersByGitHubID(t *testing.T, githubID string) int64 {
	t.Helper()

	var count int64
	if err := dbstore.DB.Model(&userstore.User{}).Where("github_id = ?", githubID).Count(&count).Error; err != nil {
		t.Fatalf("统计 GitHub 账号 %s 的用户失败: %v", githubID, err)
	}
	return count
}

// assertOAuthLoginStopsOnInviterLookupFailure OAuth 建号前的邀请码归属查询失败时，登录回应
// 数据库错误，不留下缺少邀请人的账号；邀请码未匹配到用户时按无邀请人建号，故障排除后凭同一
// 邀请码建号，邀请人的邀请计数加一。
func assertOAuthLoginStopsOnInviterLookupFailure(t *testing.T) {
	t.Helper()

	// 邀请奖励打开后，归属到邀请人的建号才会让邀请人的邀请计数加一。
	previousInviterQuota := common.QuotaForInviter
	common.QuotaForInviter = 100
	t.Cleanup(func() { common.QuotaForInviter = previousInviterQuota })
	inviterID := testsupport.SeedUser(t, "oauth-inviter", map[string]any{"aff_code": "OAF1"})
	assertInviterCount := func(want int) {
		t.Helper()
		if inviter, found := testsupport.LoadUser(t, inviterID); !found || inviter.AffCount != want {
			t.Errorf("邀请人的邀请计数 = %d, want %d（邀请人存在 %v）", inviter.AffCount, want, found)
		}
	}
	testsupport.EnableRegistration(t)

	// 邀请码未匹配到用户：按无邀请人建号，邀请人的计数不变。
	oauth.Register("inviter-unknown", &mergeProvider{providerUserID: "unknown-uid"})
	testsupport.AssertAPISuccess(t, performOAuthLogin(t, oauthLoginRouter("OAF-UNKNOWN"), "inviter-unknown"))
	userIDByGitHubID(t, "unknown-uid")
	assertInviterCount(0)

	// 第三方账号是否已绑定、邀请码归属是对 users 表的第 1、2 次读取。
	oauth.Register("inviter-failing", &mergeProvider{providerUserID: "inviter-failing-uid"})
	router := oauthLoginRouter("OAF1")
	stop := testsupport.FailReads(t, testsupport.NthReadOf("users", 2))
	failed := performOAuthLogin(t, router, "inviter-failing")
	stop()
	testsupport.AssertAPIFailure(t, failed, i18n.MsgDatabaseError)
	if count := countUsersByGitHubID(t, "inviter-failing-uid"); count != 0 {
		t.Errorf("邀请码归属查询失败后仍建出 %d 个账号，want 0 个", count)
	}
	assertInviterCount(0)

	testsupport.AssertAPISuccess(t, performOAuthLogin(t, router, "inviter-failing"))
	userIDByGitHubID(t, "inviter-failing-uid")
	assertInviterCount(1)
}

func TestOAuthLoginStopsOnInviterLookupFailure(t *testing.T) {
	gin.SetMode(gin.TestMode)
	testsupport.OpenTestDB(t, &userstore.User{}, &twofastore.TwoFA{}, &logstore.Log{})
	assertOAuthLoginStopsOnInviterLookupFailure(t)
}

// seedSoftDeletedUser 以 map 行写入一个已软删除的用户，overrides 覆盖同名列。
func seedSoftDeletedUser(t *testing.T, username string, overrides map[string]any) {
	t.Helper()

	row := map[string]any{
		"username":     username,
		"password":     "placeholder-password",
		"display_name": username,
		"role":         common.RoleCommonUser,
		"status":       common.UserStatusEnabled,
		"quota":        0,
		"group":        "default",
		"aff_code":     "aff-" + username,
		"created_at":   common.GetTimestamp(),
		"deleted_at":   time.Now().Add(-time.Minute),
	}
	for column, value := range overrides {
		row[column] = value
	}
	if err := dbstore.DB.Model(&userstore.User{}).Create(row).Error; err != nil {
		t.Fatalf("写入已软删除的用户 %s 失败: %v", username, err)
	}
}

// assertOAuthLoginStopsOnBindingCheckFailure 登录阶段「第三方账号是否已绑定」的查询失败时，OAuth
// 登录回应与密码登录的数据库错误一致（登录服务暂时不可用），不建号；故障排除后照常建号登录。
func assertOAuthLoginStopsOnBindingCheckFailure(t *testing.T) {
	t.Helper()

	testsupport.EnableRegistration(t)
	router := oauthLoginRouter()

	// 第三方账号是否已绑定是对 users 表的第 1 次读取。
	oauth.Register("binding-check-failing", &mergeProvider{providerUserID: "binding-check-failing-uid"})
	stop := testsupport.FailReads(t, testsupport.NthReadOf("users", 1))
	failed := performOAuthLogin(t, router, "binding-check-failing")
	stop()
	testsupport.AssertAPIFailure(t, failed, i18n.MsgUserLoginUnavailable)
	if count := countUsersByGitHubID(t, "binding-check-failing-uid"); count != 0 {
		t.Errorf("绑定查询失败后仍建出 %d 个账号，want 0 个", count)
	}

	testsupport.AssertAPISuccess(t, performOAuthLogin(t, router, "binding-check-failing"))
	userIDByGitHubID(t, "binding-check-failing-uid")
}

// assertOAuthLoginReportsBoundUserLoadFailure 加载已绑定的用户时查询出错，OAuth 登录回应与密码
// 登录的数据库错误一致（登录服务暂时不可用），不登录也不建号；故障排除后照常登录已绑定的账号。
func assertOAuthLoginReportsBoundUserLoadFailure(t *testing.T) {
	t.Helper()

	const githubID = "bound-load-failing-uid"
	ownerID := testsupport.SeedUser(t, "bound-load-owner", map[string]any{"github_id": githubID})
	router := oauthLoginRouter()
	oauth.Register("bound-load-failing", &mergeProvider{providerUserID: githubID})

	// 第三方账号是否已绑定、按第三方账号加载用户依次是对 users 表的第 1、2 次读取。
	stop := testsupport.FailReads(t, testsupport.NthReadOf("users", 2))
	failed := performOAuthLogin(t, router, "bound-load-failing")
	stop()
	testsupport.AssertAPIFailure(t, failed, i18n.MsgUserLoginUnavailable)

	done := performOAuthLogin(t, router, "bound-load-failing")
	testsupport.AssertAPISuccess(t, done)
	var session struct {
		Id int `json:"id"`
	}
	testsupport.DecodeData(t, done, &session)
	if session.Id != ownerID {
		t.Errorf("故障排除后登录到的用户 = %d, want 已绑定的用户 %d", session.Id, ownerID)
	}
}

// assertOAuthLoginReportsDeletedBoundUser 第三方账号绑定在已软删除的用户上时，OAuth 登录返回
// 账号已注销，不登录也不建号。
func assertOAuthLoginReportsDeletedBoundUser(t *testing.T) {
	t.Helper()

	const githubID = "deleted-bound-uid"
	seedSoftDeletedUser(t, "deleted-bound-owner", map[string]any{"github_id": githubID})
	router := oauthLoginRouter()
	oauth.Register("deleted-bound", &mergeProvider{providerUserID: githubID, email: "deleted-bound@example.com"})

	response := performOAuthLogin(t, router, "deleted-bound")
	testsupport.AssertAPIFailure(t, response, i18n.MsgOAuthUserDeleted)
	if count := countUsersByGitHubID(t, githubID); count != 0 {
		t.Errorf("账号已注销的登录之后出现 %d 个绑定该第三方账号的正常用户，want 0 个", count)
	}
}

// assertOAuthLoginStopsOnEmailOccupationCheckFailure 邮箱合并前的占用复查出错时，OAuth 登录回应
// 数据库错误：既不改写既有账号的绑定，也不新建同邮箱的账号；故障排除后照常合并到既有账号。
func assertOAuthLoginStopsOnEmailOccupationCheckFailure(t *testing.T) {
	t.Helper()

	const email = "oauth-occupation@example.com"
	ownerID := testsupport.SeedUser(t, "occupation-owner", map[string]any{"email": email})
	testsupport.EnableRegistration(t)
	router := oauthLoginRouter()

	// 第三方账号是否已绑定、邮箱是否已被占用依次是对 users 表的第 1、2 次读取。
	oauth.Register("occupation-failing", &mergeProvider{providerUserID: "occupation-failing-uid", email: email})
	stop := testsupport.FailReads(t, testsupport.NthReadOf("users", 2))
	failed := performOAuthLogin(t, router, "occupation-failing")
	stop()
	testsupport.AssertAPIFailure(t, failed, i18n.MsgDatabaseError)
	if user, found := testsupport.LoadUser(t, ownerID); !found || user.GitHubId != "" {
		t.Errorf("占用复查出错后既有账号的绑定被改写为 %q（用户存在 %v）", user.GitHubId, found)
	}
	if count := testsupport.CountUsers(t, "email", email); count != 1 {
		t.Errorf("占用复查出错后邮箱 %s 对应 %d 个用户，want 仅有既有账号", email, count)
	}

	testsupport.AssertAPISuccess(t, performOAuthLogin(t, router, "occupation-failing"))
	if user, found := testsupport.LoadUser(t, ownerID); !found || user.GitHubId != "occupation-failing-uid" {
		t.Errorf("故障排除后第三方账号未合并到既有账号（绑定 %q，用户存在 %v）", user.GitHubId, found)
	}
	if count := testsupport.CountUsers(t, "email", email); count != 1 {
		t.Errorf("故障排除后邮箱 %s 对应 %d 个用户，want 仅有既有账号", email, count)
	}
}

// assertOAuthLoginStopsOnEmailLoadFailure 合并前按邮箱加载既有账号出错时，OAuth 登录回应数据库
// 错误：不改写既有账号的绑定，也不新建同邮箱的账号；故障排除后照常合并到既有账号。
func assertOAuthLoginStopsOnEmailLoadFailure(t *testing.T) {
	t.Helper()

	const email = "oauth-load@example.com"
	ownerID := testsupport.SeedUser(t, "load-owner", map[string]any{"email": email})
	testsupport.EnableRegistration(t)
	router := oauthLoginRouter()

	// 第三方账号是否已绑定、邮箱是否已被占用、按邮箱加载用户依次是对 users 表的第 1–3 次读取。
	oauth.Register("email-load-failing", &mergeProvider{providerUserID: "email-load-failing-uid", email: email})
	stop := testsupport.FailReads(t, testsupport.NthReadOf("users", 3))
	failed := performOAuthLogin(t, router, "email-load-failing")
	stop()
	testsupport.AssertAPIFailure(t, failed, i18n.MsgDatabaseError)
	if user, found := testsupport.LoadUser(t, ownerID); !found || user.GitHubId != "" {
		t.Errorf("加载既有账号出错后其绑定被改写为 %q（用户存在 %v）", user.GitHubId, found)
	}
	if count := testsupport.CountUsers(t, "email", email); count != 1 {
		t.Errorf("加载既有账号出错后邮箱 %s 对应 %d 个用户，want 仅有既有账号", email, count)
	}

	testsupport.AssertAPISuccess(t, performOAuthLogin(t, router, "email-load-failing"))
	if user, found := testsupport.LoadUser(t, ownerID); !found || user.GitHubId != "email-load-failing-uid" {
		t.Errorf("故障排除后第三方账号未合并到既有账号（绑定 %q，用户存在 %v）", user.GitHubId, found)
	}
}

// assertOAuthMergeStopsOnSecondBindingCheckFailure 合并前的第二次绑定复查（第三方账号是否已绑到
// 别的用户）出错时，OAuth 登录回应数据库错误，既有账号的绑定不变，也不新建账号；故障排除后照常合并。
func assertOAuthMergeStopsOnSecondBindingCheckFailure(t *testing.T) {
	t.Helper()

	const email = "oauth-second-check@example.com"
	ownerID := testsupport.SeedUser(t, "second-check-owner", map[string]any{"email": email})
	testsupport.EnableRegistration(t)
	router := oauthLoginRouter()

	// 依次是：第三方账号是否已绑定、邮箱是否已被占用、按邮箱加载用户、邮箱唯一性计数、
	// 合并前的第二次绑定复查，最后一次是对 users 表的第 5 次读取。
	oauth.Register("second-check-failing", &mergeProvider{providerUserID: "second-check-failing-uid", email: email})
	stop := testsupport.FailReads(t, testsupport.NthReadOf("users", 5))
	failed := performOAuthLogin(t, router, "second-check-failing")
	stop()
	testsupport.AssertAPIFailure(t, failed, i18n.MsgDatabaseError)
	if user, found := testsupport.LoadUser(t, ownerID); !found || user.GitHubId != "" {
		t.Errorf("第二次绑定复查出错后既有账号的绑定被改写为 %q（用户存在 %v）", user.GitHubId, found)
	}
	if count := testsupport.CountUsers(t, "email", email); count != 1 {
		t.Errorf("第二次绑定复查出错后邮箱 %s 对应 %d 个用户，want 仅有既有账号", email, count)
	}

	testsupport.AssertAPISuccess(t, performOAuthLogin(t, router, "second-check-failing"))
	if user, found := testsupport.LoadUser(t, ownerID); !found || user.GitHubId != "second-check-failing-uid" {
		t.Errorf("故障排除后第三方账号未合并到既有账号（绑定 %q，用户存在 %v）", user.GitHubId, found)
	}
}

// assertOAuthBindStopsOnBindingCheckFailure 绑定前「第三方账号是否已被绑定」的查询失败时，绑定返回
// 数据库错误，当前用户的绑定列不变；故障排除后照常绑定。
func assertOAuthBindStopsOnBindingCheckFailure(t *testing.T) {
	t.Helper()

	const githubID = "bind-check-failing-uid"
	userID := testsupport.SeedUser(t, "bind-owner", nil)
	router := oauthBindRouter(userID)
	oauth.Register("bind-check-failing", &mergeProvider{providerUserID: githubID})

	// 第三方账号是否已被绑定是对 users 表的第 1 次读取。
	stop := testsupport.FailReads(t, testsupport.NthReadOf("users", 1))
	failed := performOAuthLogin(t, router, "bind-check-failing")
	stop()
	testsupport.AssertAPIFailure(t, failed, i18n.MsgDatabaseError)
	if user, found := testsupport.LoadUser(t, userID); !found || user.GitHubId != "" {
		t.Errorf("绑定查询失败后当前用户的 GitHub 绑定被改写为 %q（用户存在 %v）", user.GitHubId, found)
	}

	testsupport.AssertAPISuccess(t, performOAuthLogin(t, router, "bind-check-failing"))
	if user, found := testsupport.LoadUser(t, userID); !found || user.GitHubId != githubID {
		t.Errorf("故障排除后未完成绑定（绑定 %q，用户存在 %v）", user.GitHubId, found)
	}
}

func TestOAuthLoginStopsOnBindingCheckFailure(t *testing.T) {
	gin.SetMode(gin.TestMode)
	testsupport.OpenTestDB(t, &userstore.User{}, &twofastore.TwoFA{}, &logstore.Log{})
	assertOAuthLoginStopsOnBindingCheckFailure(t)
}

func TestOAuthLoginReportsBoundUserLoadFailure(t *testing.T) {
	gin.SetMode(gin.TestMode)
	testsupport.OpenTestDB(t, &userstore.User{}, &twofastore.TwoFA{}, &logstore.Log{})
	assertOAuthLoginReportsBoundUserLoadFailure(t)
}

func TestOAuthLoginReportsDeletedBoundUser(t *testing.T) {
	gin.SetMode(gin.TestMode)
	testsupport.OpenTestDB(t, &userstore.User{}, &twofastore.TwoFA{}, &logstore.Log{})
	assertOAuthLoginReportsDeletedBoundUser(t)
}

func TestOAuthLoginStopsOnEmailOccupationCheckFailure(t *testing.T) {
	gin.SetMode(gin.TestMode)
	testsupport.OpenTestDB(t, &userstore.User{}, &twofastore.TwoFA{}, &logstore.Log{})
	assertOAuthLoginStopsOnEmailOccupationCheckFailure(t)
}

func TestOAuthLoginStopsOnEmailLoadFailure(t *testing.T) {
	gin.SetMode(gin.TestMode)
	testsupport.OpenTestDB(t, &userstore.User{}, &twofastore.TwoFA{}, &logstore.Log{})
	assertOAuthLoginStopsOnEmailLoadFailure(t)
}

func TestOAuthMergeStopsOnSecondBindingCheckFailure(t *testing.T) {
	gin.SetMode(gin.TestMode)
	testsupport.OpenTestDB(t, &userstore.User{}, &twofastore.TwoFA{}, &logstore.Log{})
	assertOAuthMergeStopsOnSecondBindingCheckFailure(t)
}

func TestOAuthBindStopsOnBindingCheckFailure(t *testing.T) {
	gin.SetMode(gin.TestMode)
	testsupport.OpenTestDB(t, &userstore.User{}, &twofastore.TwoFA{}, &logstore.Log{})
	assertOAuthBindStopsOnBindingCheckFailure(t)
}
