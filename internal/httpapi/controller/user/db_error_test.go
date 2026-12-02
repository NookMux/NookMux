package usercontroller_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/NookMux/NookMux/internal/common"
	"github.com/NookMux/NookMux/internal/httpapi/controller/testsupport"
	usercontroller "github.com/NookMux/NookMux/internal/httpapi/controller/user"
	"github.com/NookMux/NookMux/internal/i18n"
	"github.com/NookMux/NookMux/internal/infra/security"
	logstore "github.com/NookMux/NookMux/internal/store/log"
	passkeystore "github.com/NookMux/NookMux/internal/store/passkey"
	twofastore "github.com/NookMux/NookMux/internal/store/twofa"
	userstore "github.com/NookMux/NookMux/internal/store/user"
	"github.com/gin-contrib/sessions"
	"github.com/gin-gonic/gin"
)

// openUserDBErrorTestDB 用 SQLite 准备本文件断言用到的表。
func openUserDBErrorTestDB(t *testing.T) {
	t.Helper()

	testsupport.OpenTestDB(t, &userstore.User{}, &passkeystore.PasskeyCredential{}, &twofastore.TwoFA{}, &logstore.Log{})
}

// assertUserQuota 断言用户存在且额度等于 want。
func assertUserQuota(t *testing.T, id int, want int) {
	t.Helper()

	user, found := testsupport.LoadUser(t, id)
	if !found {
		t.Errorf("用户 %d 不存在或已被软删除", id)
		return
	}
	if user.Quota != want {
		t.Errorf("用户 %d 的额度 = %d, want %d", id, user.Quota, want)
	}
}

// manageQuota 以超级管理员身份请求调整 id 的额度，mode 的取值同接口。
func manageQuota(id int, mode string, value int) testsupport.Request {
	return testsupport.Request{
		Method: http.MethodPost,
		Target: "/api/user/manage",
		Body:   fmt.Sprintf(`{"id":%d,"action":"add_quota","mode":%q,"value":%d}`, id, mode, value),
		Values: map[string]any{"role": common.RoleRootUser},
	}
}

// assertDeleteSelfStopsOnReadFailure 读取当前用户失败时，注销接口返回数据库错误，
// 超级管理员不被删除；故障排除后超级管理员自删保护照常生效。
func assertDeleteSelfStopsOnReadFailure(t *testing.T) {
	t.Helper()

	rootID := testsupport.SeedUser(t, "self-delete-root", map[string]any{"role": common.RoleRootUser})
	request := testsupport.Request{
		Method: http.MethodDelete,
		Target: "/api/user/self",
		Values: map[string]any{"id": rootID},
	}

	stop := testsupport.FailReads(t, testsupport.NthReadOf("users", 1))
	failed := testsupport.Call(t, usercontroller.DeleteSelf, request)
	stop()
	testsupport.AssertAPIFailure(t, failed, i18n.MsgDatabaseError)
	if _, found := testsupport.LoadUser(t, rootID); !found {
		t.Errorf("读取失败后超级管理员 %d 仍被删除", rootID)
	}

	retried := testsupport.Call(t, usercontroller.DeleteSelf, request)
	testsupport.AssertAPIFailure(t, retried, i18n.MsgUserCannotDeleteRootUser)
	if _, found := testsupport.LoadUser(t, rootID); !found {
		t.Errorf("超级管理员 %d 不应被自己删除", rootID)
	}
}

// assertGenerateAccessTokenStopsOnConflictCheckFailure 撞号检查失败时，生成访问令牌
// 返回数据库错误且访问令牌保持原值；故障排除后照常签发并落库。
func assertGenerateAccessTokenStopsOnConflictCheckFailure(t *testing.T) {
	t.Helper()

	const original = "original-access-token-001"
	userID := testsupport.SeedUser(t, "access-token-owner", map[string]any{"access_token": original})
	request := testsupport.Request{
		Method: http.MethodGet,
		Target: "/api/user/token",
		Values: map[string]any{"id": userID},
	}

	stop := testsupport.FailReads(t, testsupport.NthReadOf("users", 1))
	failed := testsupport.Call(t, usercontroller.GenerateAccessToken, request)
	stop()
	testsupport.AssertAPIFailure(t, failed, i18n.MsgDatabaseError)
	if user, found := testsupport.LoadUser(t, userID); !found || strings.TrimSpace(user.GetAccessToken()) != original {
		t.Errorf("撞号检查失败后访问令牌被改写（用户存在 %v）", found)
	}

	done := testsupport.Call(t, usercontroller.GenerateAccessToken, request)
	testsupport.AssertAPISuccess(t, done)
	var issued string
	testsupport.DecodeData(t, done, &issued)
	if user, found := testsupport.LoadUser(t, userID); !found || strings.TrimSpace(user.GetAccessToken()) != issued {
		t.Errorf("签发的访问令牌未落库：响应 %q", issued)
	}
}

// assertManageUserStopsOnReadFailure 读取目标用户失败时，管理接口返回数据库错误，
// 目标用户的额度不变。
func assertManageUserStopsOnReadFailure(t *testing.T) {
	t.Helper()

	userID := testsupport.SeedUser(t, "managed-user", map[string]any{"quota": 100})

	stop := testsupport.FailReads(t, testsupport.NthReadOf("users", 1))
	failed := testsupport.Call(t, usercontroller.ManageUser, manageQuota(userID, "add", 50))
	stop()
	testsupport.AssertAPIFailure(t, failed, i18n.MsgDatabaseError)
	assertUserQuota(t, userID, 100)
}

// assertManageUserRejectsNonPositiveID 目标主键不是正整数时，管理接口按参数错误
// 拒绝，主键最小的用户与其余用户的额度都不变。
func assertManageUserRejectsNonPositiveID(t *testing.T) {
	t.Helper()

	firstID := testsupport.SeedUser(t, "first-user", map[string]any{"quota": 100})
	secondID := testsupport.SeedUser(t, "second-user", map[string]any{"quota": 100})

	for _, id := range []int{0, -1} {
		response := testsupport.Call(t, usercontroller.ManageUser, manageQuota(id, "add", 50))
		testsupport.AssertAPIFailure(t, response, i18n.MsgInvalidParams)
	}
	assertUserQuota(t, firstID, 100)
	assertUserQuota(t, secondID, 100)
}

// assertRegisterStopsOnInviterLookupFailure 邀请码归属查询失败时，注册返回数据库错误，
// 不留下缺少邀请人的账号；故障排除后凭同一邀请码注册成功并归属到邀请人。
func assertRegisterStopsOnInviterLookupFailure(t *testing.T) {
	t.Helper()

	inviterID := testsupport.SeedUser(t, "register-inviter", map[string]any{"aff_code": "REG1"})
	testsupport.EnableRegistration(t)
	register := func(username string) testsupport.Request {
		return testsupport.Request{
			Method: http.MethodPost,
			Target: "/api/user/register",
			Body:   fmt.Sprintf(`{"username":%q,"password":"password123","aff_code":"REG1"}`, username),
		}
	}

	// 用户名占用检查是注册对 users 表的第 1 次读取，邀请码归属查询是第 2 次。
	stop := testsupport.FailReads(t, testsupport.NthReadOf("users", 2))
	failed := testsupport.Call(t, usercontroller.Register, register("register-invitee"))
	stop()
	testsupport.AssertAPIFailure(t, failed, i18n.MsgDatabaseError)
	if count := testsupport.CountUsers(t, "username", "register-invitee"); count != 0 {
		t.Errorf("邀请码归属查询失败后仍注册出 %d 个用户，want 0 个", count)
	}

	done := testsupport.Call(t, usercontroller.Register, register("register-invitee-ok"))
	testsupport.AssertAPISuccess(t, done)
	user, found := testsupport.LoadUser(t, testsupport.UserIDByUsername(t, "register-invitee-ok"))
	if !found || user.InviterId != inviterID {
		t.Errorf("注册成功的用户未归属到邀请人 %d", inviterID)
	}
}

// assertManageUserReportsMissingUser 目标用户不存在时，管理接口按用户不存在返回，
// 不按数据库错误返回。
func assertManageUserReportsMissingUser(t *testing.T) {
	t.Helper()

	const missingID = 999999
	if count := testsupport.CountUsers(t, "id", missingID); count != 0 {
		t.Fatalf("主键 %d 已被占用，换一个不存在的主键", missingID)
	}
	response := testsupport.Call(t, usercontroller.ManageUser, manageQuota(missingID, "add", 50))
	testsupport.AssertAPIFailure(t, response, i18n.MsgUserNotExists)
}

// assertRegisterWithoutInviter 邀请码为空或未匹配到用户时按无邀请人注册。
func assertRegisterWithoutInviter(t *testing.T) {
	t.Helper()

	testsupport.EnableRegistration(t)
	for _, tc := range []struct{ name, username, affCode string }{
		{name: "空邀请码", username: "register-empty-aff", affCode: ""},
		{name: "未匹配到用户的邀请码", username: "register-unknown-aff", affCode: "AFF-UNKNOWN"},
	} {
		response := testsupport.Call(t, usercontroller.Register, testsupport.Request{
			Method: http.MethodPost,
			Target: "/api/user/register",
			Body:   fmt.Sprintf(`{"username":%q,"password":"password123","aff_code":%q}`, tc.username, tc.affCode),
		})
		if !response.Success {
			t.Errorf("%s：注册为失败（message = %q）", tc.name, response.Message)
			continue
		}
		user, found := testsupport.LoadUser(t, testsupport.UserIDByUsername(t, tc.username))
		if !found || user.InviterId != 0 {
			t.Errorf("%s：注册用户的邀请人 = %d, want 0（用户存在 %v）", tc.name, user.InviterId, found)
		}
	}
}

// emailBindRouter 的会话以 userID 的身份登录，邮箱绑定接口挂在真实的路径上。
func emailBindRouter(userID int) *gin.Engine {
	router := gin.New()
	router.Use(sessions.Sessions("session", testsupport.NewCookieSessionStore()))
	router.Use(func(c *gin.Context) {
		session := sessions.Default(c)
		session.Set("id", userID)
		_ = session.Save()
		c.Next()
	})
	router.POST("/api/oauth/email/bind", usercontroller.EmailBind)
	return router
}

// bindEmail 以 email 与已登记的验证码 123456 请求绑定邮箱。
func bindEmail(t *testing.T, router *gin.Engine, email string) testsupport.APIResponse {
	t.Helper()

	if err := i18n.Init(); err != nil {
		t.Fatalf("初始化 i18n 失败: %v", err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/oauth/email/bind", strings.NewReader(fmt.Sprintf(`{"email":%q,"code":"123456"}`, email)))
	req.Header.Set("Content-Type", "application/json")
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, req)
	return testsupport.DecodeResponse(t, recorder)
}

// assertEmailBindStopsOnOccupationCheckFailure 绑定邮箱前的占用复查出错时，接口返回数据库错误，
// 邮箱不绑定；故障排除后照常绑定。
func assertEmailBindStopsOnOccupationCheckFailure(t *testing.T) {
	t.Helper()

	const email = "email-bind-occupation@example.com"
	userID := testsupport.SeedUser(t, "email-bind-occupation", nil)
	security.RegisterVerificationCodeWithKey(email, "123456", security.EmailVerificationPurpose)
	router := emailBindRouter(userID)

	// 占用复查是对 users 表的第 1 次读取。
	stop := testsupport.FailReads(t, testsupport.NthReadOf("users", 1))
	failed := bindEmail(t, router, email)
	stop()
	testsupport.AssertAPIFailure(t, failed, i18n.MsgDatabaseError)
	if user, found := testsupport.LoadUser(t, userID); !found || user.Email != "" {
		t.Errorf("占用复查出错后邮箱仍被绑定为 %q（用户存在 %v）", user.Email, found)
	}

	testsupport.AssertAPISuccess(t, bindEmail(t, router, email))
	if user, found := testsupport.LoadUser(t, userID); !found || user.Email != email {
		t.Errorf("故障排除后未绑定邮箱（邮箱 %q，用户存在 %v）", user.Email, found)
	}
}

// assertUpdateSelfStopsOnLoadFailure 保存个人资料前读出当前行失败时，接口返回数据库错误，资料
// 保持原值；故障排除后照常保存。
func assertUpdateSelfStopsOnLoadFailure(t *testing.T) {
	t.Helper()

	const (
		username     = "self-update"
		originalName = "原显示名"
		proposedName = "新显示名"
	)
	userID := testsupport.SeedUser(t, username, map[string]any{"display_name": originalName})
	request := func(displayName string) testsupport.Request {
		return testsupport.Request{
			Method: http.MethodPut,
			Target: "/api/user/self",
			Body:   fmt.Sprintf(`{"username":%q,"display_name":%q}`, username, displayName),
			Values: map[string]any{"id": userID},
		}
	}
	assertDisplayName := func(want string) {
		t.Helper()

		if user, found := testsupport.LoadUser(t, userID); !found || user.DisplayName != want {
			t.Errorf("显示名 = %q（用户存在 %v）, want %q", user.DisplayName, found, want)
		}
	}

	// 核对当前口令、保存前读出当前行依次是对 users 表的第 1、2 次读取。
	stop := testsupport.FailReads(t, testsupport.NthReadOf("users", 2))
	failed := testsupport.Call(t, usercontroller.UpdateSelf, request(proposedName))
	stop()
	testsupport.AssertAPIFailure(t, failed, i18n.MsgDatabaseError)
	assertDisplayName(originalName)

	testsupport.AssertAPISuccess(t, testsupport.Call(t, usercontroller.UpdateSelf, request(proposedName)))
	assertDisplayName(proposedName)
}

func TestEmailBindStopsOnOccupationCheckFailure(t *testing.T) {
	openUserDBErrorTestDB(t)
	assertEmailBindStopsOnOccupationCheckFailure(t)
}

func TestUpdateSelfStopsOnLoadFailure(t *testing.T) {
	openUserDBErrorTestDB(t)
	assertUpdateSelfStopsOnLoadFailure(t)
}

func TestDeleteSelfStopsOnReadFailure(t *testing.T) {
	openUserDBErrorTestDB(t)
	assertDeleteSelfStopsOnReadFailure(t)
}

func TestGenerateAccessTokenStopsOnConflictCheckFailure(t *testing.T) {
	openUserDBErrorTestDB(t)
	assertGenerateAccessTokenStopsOnConflictCheckFailure(t)
}

func TestManageUserStopsOnReadFailure(t *testing.T) {
	openUserDBErrorTestDB(t)
	assertManageUserStopsOnReadFailure(t)
}

func TestManageUserRejectsNonPositiveID(t *testing.T) {
	openUserDBErrorTestDB(t)
	assertManageUserRejectsNonPositiveID(t)
}

func TestRegisterStopsOnInviterLookupFailure(t *testing.T) {
	openUserDBErrorTestDB(t)
	assertRegisterStopsOnInviterLookupFailure(t)
}

func TestManageUserReportsMissingUser(t *testing.T) {
	openUserDBErrorTestDB(t)
	assertManageUserReportsMissingUser(t)
}

func TestRegisterWithoutInviter(t *testing.T) {
	openUserDBErrorTestDB(t)
	assertRegisterWithoutInviter(t)
}
