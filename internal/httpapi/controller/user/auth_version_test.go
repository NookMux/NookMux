package usercontroller_test

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/NookMux/NookMux/internal/common"
	secureverificationcontroller "github.com/NookMux/NookMux/internal/httpapi/controller/secure_verification"
	"github.com/NookMux/NookMux/internal/httpapi/controller/testsupport"
	usercontroller "github.com/NookMux/NookMux/internal/httpapi/controller/user"
	"github.com/NookMux/NookMux/internal/i18n"
	infralog "github.com/NookMux/NookMux/internal/infra/log"
	"github.com/NookMux/NookMux/internal/infra/security"
	auditstore "github.com/NookMux/NookMux/internal/store/audit"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	logstore "github.com/NookMux/NookMux/internal/store/log"
	passkeystore "github.com/NookMux/NookMux/internal/store/passkey"
	tokenstore "github.com/NookMux/NookMux/internal/store/token"
	twofastore "github.com/NookMux/NookMux/internal/store/twofa"
	userstore "github.com/NookMux/NookMux/internal/store/user"
	"github.com/gin-contrib/sessions"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"gorm.io/gorm"
)

// openUserAuthVersionTestDB 用 SQLite 准备用户、令牌、两步验证、Passkey、操作日志与审计日志各表，models
// 是另外要准备的表。
func openUserAuthVersionTestDB(t *testing.T, models ...any) {
	t.Helper()

	testsupport.OpenTestDB(t, append([]any{&userstore.User{}, &tokenstore.Token{}, &twofastore.TwoFA{}, &passkeystore.PasskeyCredential{}, &logstore.Log{}, &auditstore.AuditLog{}}, models...)...)
}

// authVersionWrite 判定一条语句是否为写入 users 表凭证版本号的更新。变更登录凭证时，新的登录凭证与
// 凭证版本号是同表的两条语句，故障可以只落在其中一步上。
func authVersionWrite(tx *gorm.DB) bool {
	if tx.Statement.Table != "users" {
		return false
	}
	values, ok := tx.Statement.Dest.(map[string]interface{})
	if !ok {
		return false
	}
	_, ok = values["auth_version"]
	return ok
}

// credentialWrite 判定一条语句是否为写入 users 表登录凭证的更新：除去写入凭证版本号的更新，写入用户行的
// 更新都算。
func credentialWrite(tx *gorm.DB) bool {
	return tx.Statement.Table == "users" && !authVersionWrite(tx)
}

// failAuthVersionWrites 让递增凭证版本号的更新语句失败，其余语句不受影响。返回的函数撤销故障。
func failAuthVersionWrites(t *testing.T) (stop func()) {
	t.Helper()

	return testsupport.FailUpdates(t, authVersionWrite)
}

// failCredentialWrites 让写入登录凭证的语句失败，递增凭证版本号的语句不受影响：资料与口令的更新，以及
// 软删除用户发出的删除语句。返回的函数撤销故障。
func failCredentialWrites(t *testing.T) (stop func()) {
	t.Helper()

	stopUpdates := testsupport.FailUpdates(t, credentialWrite)
	stopDeletes := testsupport.FailDeletes(t, testsupport.TableOf("users"))
	return func() {
		stopUpdates()
		stopDeletes()
	}
}

// assertSysErrorContains 断言系统错误日志 logs 里含有 contain。
func assertSysErrorContains(t *testing.T, logs *bytes.Buffer, contain string) {
	t.Helper()

	if !strings.Contains(logs.String(), contain) {
		t.Errorf("没有留下含 %q 的系统错误日志，日志：%s", contain, logs.String())
	}
}

// assertPassword 断言用户 userID 仍在库里且口令与 password 相符。
func assertPassword(t *testing.T, userID int, password string) {
	t.Helper()

	user, found := testsupport.LoadUser(t, userID)
	if !found {
		t.Fatalf("用户 %d 不在库里", userID)
	}
	if !security.ValidatePasswordAndHash(password, user.Password) {
		t.Errorf("用户 %d 的口令与 %q 不符", userID, password)
	}
}

// assertQuota 断言用户 userID 仍在库里且额度等于 want。
func assertQuota(t *testing.T, userID int, want int) {
	t.Helper()

	user, found := testsupport.LoadUser(t, userID)
	if !found || user.Quota != want {
		t.Errorf("用户 %d 的额度 = %d（用户存在 %v）, want %d", userID, user.Quota, found, want)
	}
}

// authVersionIncludingDeleted 返回用户 userID 的凭证版本号，已软删除的用户同样读得到。
func authVersionIncludingDeleted(t *testing.T, userID int) int {
	t.Helper()

	var versions []int
	if err := dbstore.DB.Unscoped().Model(&userstore.User{}).Where("id = ?", userID).Pluck("auth_version", &versions).Error; err != nil {
		t.Fatalf("读回用户 %d 的凭证版本号失败: %v", userID, err)
	}
	if len(versions) != 1 {
		t.Fatalf("用户 %d 的凭证版本号 = %v, want 恰好一个", userID, versions)
	}
	return versions[0]
}

// seedPasswordUser 写入一个口令为 password 的启用用户，返回主键。
func seedPasswordUser(t *testing.T, username string, overrides map[string]any, password string) int {
	t.Helper()

	hash, err := security.Password2Hash(password)
	if err != nil {
		t.Fatalf("生成 %s 的口令哈希失败: %v", username, err)
	}
	row := map[string]any{"password": hash}
	for column, value := range overrides {
		row[column] = value
	}
	return testsupport.SeedUser(t, username, row)
}

// adminResetPassword 以超级管理员 adminID 的身份把用户 userID 的口令改成 password，同时把额度改成 200。
func adminResetPassword(adminID, userID int, username, password string) testsupport.Request {
	return testsupport.Request{
		Method: http.MethodPut,
		Target: "/api/user/",
		Body: fmt.Sprintf("{\"id\":%d,\"username\":%q,\"password\":%q,\"display_name\":\"edited\",\"role\":%d,\"quota\":200,\"group\":\"default\"}",
			userID, username, password, common.RoleCommonUser),
		Values: map[string]any{"id": adminID, "role": common.RoleRootUser, "username": "auth-version-admin"},
	}
}

// assertAdminPasswordResetRollsBackWhenSessionsCannotBeInvalidated 管理员重置用户口令并调整额度：资料与口令的写入、
// 凭证版本号的递增在同一个事务里完成。递增凭证版本号写不进库时整体回滚：回应数据库错误并留下带原因的系统
// 错误日志，口令与额度保持原值，凭证版本号不变，不留操作日志与审计日志。资料与口令写入失败时同样回滚。
// 故障排除后重试成功：口令与额度更新，凭证版本号加一，既有会话随之失效，留下操作日志与审计日志。
func assertAdminPasswordResetRollsBackWhenSessionsCannotBeInvalidated(t *testing.T) {
	t.Helper()

	testsupport.InitTranslations(t)
	testsupport.EnableAudit(t)
	const (
		adminUsername    = "auth-version-admin"
		targetUsername   = "auth-version-target"
		originalPassword = "original-password"
		newPassword      = "new-password-123"
	)
	adminID := testsupport.SeedUser(t, adminUsername, map[string]any{"role": common.RoleRootUser})
	userID := seedPasswordUser(t, targetUsername, map[string]any{"quota": 100}, originalPassword)
	auditDescription := "修改用户: " + targetUsername
	quotaLog := fmt.Sprintf("管理员将用户额度从 %s修改为 %s", infralog.LogQuota(100), infralog.LogQuota(200))
	logs := testsupport.CaptureSysError(t)
	request := adminResetPassword(adminID, userID, targetUsername, newPassword)
	assertRolledBack := func(failureLog string) {
		t.Helper()

		assertSysErrorContains(t, logs, failureLog)
		assertSysErrorContains(t, logs, testsupport.FaultError.Error())
		assertPassword(t, userID, originalPassword)
		assertQuota(t, userID, 100)
		assert.Equal(t, 1, testsupport.LoadAuthVersion(t, userID), "事务回滚后凭证版本号不变")
		assert.Zero(t, testsupport.CountAuditLogs(t, auditDescription), "事务回滚后不留审计日志")
		assert.Zero(t, testsupport.CountUserLogs(t, userID, quotaLog), "事务回滚后不留操作日志")
	}

	stop := failAuthVersionWrites(t)
	failed := testsupport.Call(t, usercontroller.UpdateUser, request)
	stop()
	testsupport.AssertAPIFailure(t, failed, i18n.MsgDatabaseError)
	assertRolledBack("failed to bump auth version after admin password reset")

	logs.Reset()
	stop = failCredentialWrites(t)
	failed = testsupport.Call(t, usercontroller.UpdateUser, request)
	stop()
	testsupport.AssertAPIFailure(t, failed, i18n.MsgDatabaseError)
	assertRolledBack("failed to edit user: edit user failed")

	// 故障排除后重试成功
	testsupport.AssertAPISuccess(t, testsupport.Call(t, usercontroller.UpdateUser, request))
	assertPassword(t, userID, newPassword)
	assertQuota(t, userID, 200)
	assert.Equal(t, 2, testsupport.LoadAuthVersion(t, userID), "凭证版本号加一，既有会话随之失效")
	assert.Equal(t, int64(1), testsupport.CountAuditLogs(t, auditDescription), "成功后留下审计日志")
	assert.Equal(t, int64(1), testsupport.CountUserLogs(t, userID, quotaLog), "成功后留下操作日志")
}

// selfPasswordChange 用户 userID 提交修改自己的密码：原口令 original，新口令 password。
func selfPasswordChange(userID int, username, original, password string) testsupport.Request {
	return testsupport.Request{
		Method: http.MethodPut,
		Target: "/api/user/self",
		Body:   fmt.Sprintf("{\"username\":%q,\"original_password\":%q,\"password\":%q}", username, original, password),
		Values: map[string]any{"id": userID},
	}
}

// assertSelfPasswordChangeRollsBackWhenSessionsCannotBeInvalidated 用户修改自己的密码：资料与口令的写入、凭证版本号
// 的递增在同一个事务里完成。递增凭证版本号写不进库时整体回滚：回应数据库错误并留下带原因的系统错误日志，
// 口令保持原值，凭证版本号不变。口令写入失败时同样回滚。故障排除后凭原口令重试成功：凭证版本号加一，
// 既有会话随之失效。
func assertSelfPasswordChangeRollsBackWhenSessionsCannotBeInvalidated(t *testing.T) {
	t.Helper()

	testsupport.InitTranslations(t)
	const (
		username         = "self-password"
		originalPassword = "original-password"
		newPassword      = "new-password-123"
	)
	userID := seedPasswordUser(t, username, nil, originalPassword)
	logs := testsupport.CaptureSysError(t)
	request := selfPasswordChange(userID, username, originalPassword, newPassword)

	stop := failAuthVersionWrites(t)
	failed := testsupport.Call(t, usercontroller.UpdateSelf, request)
	stop()
	testsupport.AssertAPIFailure(t, failed, i18n.MsgDatabaseError)
	assertSysErrorContains(t, logs, "failed to bump auth version after self password change")
	assertSysErrorContains(t, logs, testsupport.FaultError.Error())
	assertPassword(t, userID, originalPassword)
	assert.Equal(t, 1, testsupport.LoadAuthVersion(t, userID), "事务回滚后凭证版本号不变")

	logs.Reset()
	stop = failCredentialWrites(t)
	failed = testsupport.Call(t, usercontroller.UpdateSelf, request)
	stop()
	testsupport.AssertAPIFailure(t, failed, i18n.MsgDatabaseError)
	assertSysErrorContains(t, logs, "failed to update user: update user failed")
	assertSysErrorContains(t, logs, testsupport.FaultError.Error())
	assertPassword(t, userID, originalPassword)
	assert.Equal(t, 1, testsupport.LoadAuthVersion(t, userID), "事务回滚后凭证版本号不变")

	// 故障排除后重试成功：上一次的修改没有生效，仍凭原口令修改
	testsupport.AssertAPISuccess(t, testsupport.Call(t, usercontroller.UpdateSelf, request))
	assertPassword(t, userID, newPassword)
	assert.Equal(t, 2, testsupport.LoadAuthVersion(t, userID), "凭证版本号加一，既有会话随之失效")
}

// manageUserRouter 建一个带 cookie 会话的路由：管理员的身份与 admin_user_manage 作用域的安全验证写进上下文与
// 会话，POST /api/user/manage 是管理接口。
func manageUserRouter(adminID int) *gin.Engine {
	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.Use(sessions.Sessions("session", testsupport.NewCookieSessionStore()))
	router.Use(func(c *gin.Context) {
		c.Set("id", adminID)
		c.Set("role", common.RoleRootUser)
		c.Set("username", "auth-version-admin")
		session := sessions.Default(c)
		session.Set(secureverificationcontroller.SecureVerificationSessionKey, time.Now().Unix())
		session.Set(secureverificationcontroller.SecureVerificationUserIDSessionKey, adminID)
		session.Set(secureverificationcontroller.SecureVerificationScopeSessionKey, secureverificationcontroller.ScopeAdminUserManage)
		if err := session.Save(); err != nil {
			c.Status(http.StatusInternalServerError)
			c.Abort()
			return
		}
		c.Next()
	})
	router.POST("/api/user/manage", usercontroller.ManageUser)
	return router
}

// manageUserDelete 经 router 请求删除用户 userID。
func manageUserDelete(t *testing.T, router *gin.Engine, userID int) testsupport.APIResponse {
	t.Helper()

	testsupport.InitTranslations(t)
	body := fmt.Sprintf("{\"id\":%d,\"action\":\"delete\"}", userID)
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/api/user/manage", strings.NewReader(body)))
	return testsupport.DecodeResponse(t, recorder)
}

// assertManageUserDeleteRollsBackWhenSessionsCannotBeInvalidated 管理员经管理接口删除用户：递增凭证版本号与软删除
// 在同一个事务里完成。递增凭证版本号写不进库时整体回滚：回应数据库错误并留下带原因的系统错误日志，用户
// 没有被删除，凭证版本号不变，不留审计日志。软删除写不进库时同样回滚。故障排除后重试成功：用户被软删除，
// 留下审计日志。
func assertManageUserDeleteRollsBackWhenSessionsCannotBeInvalidated(t *testing.T) {
	t.Helper()

	testsupport.EnableAudit(t)
	const auditDescription = "管理用户: delete"
	adminID := testsupport.SeedUser(t, "auth-version-admin", nil)
	targetID := testsupport.SeedUser(t, "auth-version-target", nil)
	router := manageUserRouter(adminID)
	logs := testsupport.CaptureSysError(t)
	assertRolledBack := func(failureLog string) {
		t.Helper()

		assertSysErrorContains(t, logs, failureLog)
		assertSysErrorContains(t, logs, testsupport.FaultError.Error())
		if _, found := testsupport.LoadUser(t, targetID); !found {
			t.Errorf("事务回滚后用户 %d 不应被软删除", targetID)
		}
		assert.Equal(t, 1, testsupport.LoadAuthVersion(t, targetID), "事务回滚后凭证版本号不变")
		assert.Zero(t, testsupport.CountAuditLogs(t, auditDescription), "事务回滚后不留审计日志")
	}

	stop := failAuthVersionWrites(t)
	failed := manageUserDelete(t, router, targetID)
	stop()
	testsupport.AssertAPIFailure(t, failed, i18n.MsgDatabaseError)
	assertRolledBack("failed to bump auth version for user deletion")

	logs.Reset()
	stop = failCredentialWrites(t)
	failed = manageUserDelete(t, router, targetID)
	stop()
	testsupport.AssertAPIFailure(t, failed, i18n.MsgDatabaseError)
	assertRolledBack("failed to delete user: delete user failed")

	// 故障排除后重试成功
	done := manageUserDelete(t, router, targetID)
	testsupport.AssertAPISuccess(t, done)
	if _, found := testsupport.LoadUser(t, targetID); found {
		t.Errorf("删除成功后用户 %d 仍在库里", targetID)
	}
	assert.Equal(t, 2, authVersionIncludingDeleted(t, targetID), "删除生效后这一行的凭证版本号已加一")
	assert.Equal(t, int64(1), testsupport.CountAuditLogs(t, auditDescription), "删除成功后留下审计日志")
}

// 管理员重置用户口令之后既有会话没有被失效时不回应成功：资料与口令的修改一并回滚，不留操作日志与审计日志。
func TestAdminPasswordResetRollsBackWhenSessionsCannotBeInvalidated(t *testing.T) {
	openUserAuthVersionTestDB(t)
	assertAdminPasswordResetRollsBackWhenSessionsCannotBeInvalidated(t)
}

// 用户修改自己的密码之后既有会话没有被失效时不回应成功：口令修改一并回滚。
func TestSelfPasswordChangeRollsBackWhenSessionsCannotBeInvalidated(t *testing.T) {
	openUserAuthVersionTestDB(t)
	assertSelfPasswordChangeRollsBackWhenSessionsCannotBeInvalidated(t)
}

// 管理员经管理接口删除用户之后既有会话没有被失效时不回应成功：删除一并回滚，不留审计日志。
func TestManageUserDeleteRollsBackWhenSessionsCannotBeInvalidated(t *testing.T) {
	openUserAuthVersionTestDB(t)
	assertManageUserDeleteRollsBackWhenSessionsCannotBeInvalidated(t)
}
