package oauthcontroller_test

import (
	"testing"

	"github.com/NookMux/NookMux/internal/common"
	"github.com/NookMux/NookMux/internal/httpapi/controller/testsupport"
	"github.com/NookMux/NookMux/internal/i18n"
	"github.com/NookMux/NookMux/internal/oauth"
	logstore "github.com/NookMux/NookMux/internal/store/log"
	twofastore "github.com/NookMux/NookMux/internal/store/twofa"
	userstore "github.com/NookMux/NookMux/internal/store/user"
	"github.com/gin-gonic/gin"
)

// openOAuthStageFailureTestDB 准备 OAuth 登录用到的表。
func openOAuthStageFailureTestDB(t *testing.T) {
	t.Helper()

	gin.SetMode(gin.TestMode)
	testsupport.OpenTestDB(t, &userstore.User{}, &twofastore.TwoFA{}, &logstore.Log{})
}

// assertOAuthLoginRespondsLoginUnavailableWhenBoundUserReadFails 老用户登录时加载已绑定账号的读取
// 失败：回应与密码登录遇到数据库错误时一致（登录服务暂时不可用），系统错误日志带原因；不登录，
// 也不建号。故障排除后照常登录到已绑定的账号。
func assertOAuthLoginRespondsLoginUnavailableWhenBoundUserReadFails(t *testing.T) {
	t.Helper()

	const githubID = "stage-bound-read-uid"
	ownerID := testsupport.SeedUser(t, "stage-bound-read", map[string]any{"github_id": githubID})
	oauth.Register("stage-bound-read", &mergeProvider{providerUserID: githubID})
	router := oauthLoginRouter()
	logs := testsupport.CaptureSysError(t)

	// 按第三方账号查找绑定、加载已绑定的用户依次是对 users 表的第 1、2 次读取。
	stop := testsupport.FailReads(t, testsupport.NthReadOf("users", 2))
	failed := performOAuthLogin(t, router, "stage-bound-read")
	stop()

	testsupport.AssertAPIFailure(t, failed, i18n.MsgUserLoginUnavailable)
	assertOAuthSysErrorContains(t, logs, "failed to load bound oauth user: "+testsupport.FaultError.Error())
	if count := countUsersByGitHubID(t, githubID); count != 1 {
		t.Errorf("读取失败后绑定该第三方账号的用户有 %d 个, want 仅有已绑定的用户", count)
	}

	done := performOAuthLogin(t, router, "stage-bound-read")
	testsupport.AssertAPISuccess(t, done)
	var signedIn struct {
		ID int `json:"id"`
	}
	testsupport.DecodeData(t, done, &signedIn)
	if signedIn.ID != ownerID {
		t.Errorf("故障排除后登录到的用户 = %d, want 已绑定的用户 %d", signedIn.ID, ownerID)
	}
}

// assertOAuthLoginRespondsDatabaseErrorWhenAccountCreationWriteFails 新用户建号时写入用户失败：
// 回应数据库错误，系统错误日志带原因，不留下账号；故障排除后照常建号并登录。
func assertOAuthLoginRespondsDatabaseErrorWhenAccountCreationWriteFails(t *testing.T) {
	t.Helper()

	const githubID = "stage-create-write-uid"
	testsupport.EnableRegistration(t)
	oauth.Register("stage-create-write", &mergeProvider{providerUserID: githubID})
	router := oauthLoginRouter()
	logs := testsupport.CaptureSysError(t)

	stop := testsupport.FailCreates(t, testsupport.TableOf("users"))
	failed := performOAuthLogin(t, router, "stage-create-write")
	stop()

	testsupport.AssertAPIFailure(t, failed, i18n.MsgDatabaseError)
	assertOAuthSysErrorContains(t, logs, "failed to create or merge oauth user: "+testsupport.FaultError.Error())
	if count := countUsersByGitHubID(t, githubID); count != 0 {
		t.Errorf("建号写入失败后仍建出 %d 个账号, want 0 个", count)
	}

	testsupport.AssertAPISuccess(t, performOAuthLogin(t, router, "stage-create-write"))
	userIDByGitHubID(t, githubID)
}

// assertOAuthMergeRespondsDatabaseErrorWhenBindingWriteFails 按邮箱合并到既有账号时写入绑定失败：
// 回应数据库错误，系统错误日志带原因，既有账号的绑定不变，也不新建账号；故障排除后照常合并。
func assertOAuthMergeRespondsDatabaseErrorWhenBindingWriteFails(t *testing.T) {
	t.Helper()

	const (
		email    = "stage-merge-write@example.com"
		githubID = "stage-merge-write-uid"
	)
	ownerID := testsupport.SeedUser(t, "stage-merge-write", map[string]any{"email": email})
	testsupport.EnableRegistration(t)
	oauth.Register("stage-merge-write", &mergeProvider{providerUserID: githubID, email: email})
	router := oauthLoginRouter()
	logs := testsupport.CaptureSysError(t)

	// 合并写入的是既有账号的 github_id 列。
	stop := testsupport.FailUpdates(t, updatingColumn("users", "github_id"))
	failed := performOAuthLogin(t, router, "stage-merge-write")
	stop()

	testsupport.AssertAPIFailure(t, failed, i18n.MsgDatabaseError)
	assertOAuthSysErrorContains(t, logs, "failed to create or merge oauth user: "+testsupport.FaultError.Error())
	if user, found := testsupport.LoadUser(t, ownerID); !found || user.GitHubId != "" {
		t.Errorf("写入绑定失败后既有账号的绑定被改写为 %q（用户存在 %v）", user.GitHubId, found)
	}
	if count := testsupport.CountUsers(t, "email", email); count != 1 {
		t.Errorf("写入绑定失败后邮箱 %s 对应 %d 个用户, want 仅有既有账号", email, count)
	}

	testsupport.AssertAPISuccess(t, performOAuthLogin(t, router, "stage-merge-write"))
	if user, found := testsupport.LoadUser(t, ownerID); !found || user.GitHubId != githubID {
		t.Errorf("故障排除后第三方账号未合并到既有账号（绑定 %q，用户存在 %v）", user.GitHubId, found)
	}
}

// assertOAuthLoginKeepsRegistrationDisabledResponse 第三方账号尚未绑定而注册开关关闭时，OAuth 登录
// 回应管理员关闭了新用户注册，不建号。
func assertOAuthLoginKeepsRegistrationDisabledResponse(t *testing.T) {
	t.Helper()

	previousRegister := common.RegisterEnabled
	common.RegisterEnabled = false
	t.Cleanup(func() { common.RegisterEnabled = previousRegister })
	oauth.Register("stage-register-disabled", &mergeProvider{providerUserID: "stage-register-disabled-uid"})
	router := oauthLoginRouter()

	testsupport.AssertAPIFailure(t, performOAuthLogin(t, router, "stage-register-disabled"), i18n.MsgUserRegisterDisabled)
	if count := countUsersByGitHubID(t, "stage-register-disabled-uid"); count != 0 {
		t.Errorf("注册关闭的登录之后出现 %d 个绑定该第三方账号的用户, want 0 个", count)
	}
}

func TestOAuthLoginRespondsLoginUnavailableWhenBoundUserReadFails(t *testing.T) {
	openOAuthStageFailureTestDB(t)
	assertOAuthLoginRespondsLoginUnavailableWhenBoundUserReadFails(t)
}

func TestOAuthLoginKeepsRegistrationDisabledResponse(t *testing.T) {
	openOAuthStageFailureTestDB(t)
	assertOAuthLoginKeepsRegistrationDisabledResponse(t)
}

func TestOAuthLoginRespondsDatabaseErrorWhenAccountCreationWriteFails(t *testing.T) {
	openOAuthStageFailureTestDB(t)
	assertOAuthLoginRespondsDatabaseErrorWhenAccountCreationWriteFails(t)
}

func TestOAuthMergeRespondsDatabaseErrorWhenBindingWriteFails(t *testing.T) {
	openOAuthStageFailureTestDB(t)
	assertOAuthMergeRespondsDatabaseErrorWhenBindingWriteFails(t)
}
