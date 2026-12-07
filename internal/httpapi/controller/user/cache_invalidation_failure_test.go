package usercontroller_test

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/NookMux/NookMux/internal/common"
	"github.com/NookMux/NookMux/internal/common/logtest"
	"github.com/NookMux/NookMux/internal/domain/shared"
	"github.com/NookMux/NookMux/internal/httpapi/controller/testsupport"
	usercontroller "github.com/NookMux/NookMux/internal/httpapi/controller/user"
	"github.com/NookMux/NookMux/internal/i18n"
	infralog "github.com/NookMux/NookMux/internal/infra/log"
	"github.com/NookMux/NookMux/internal/infra/redis"
	"github.com/NookMux/NookMux/internal/infra/runtime"
	"github.com/NookMux/NookMux/internal/infra/security"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	twofastore "github.com/NookMux/NookMux/internal/store/twofa"
	userstore "github.com/NookMux/NookMux/internal/store/user"
	"github.com/NookMux/NookMux/pkg/jsonx"
	"github.com/alicebob/miniredis/v2"
	"github.com/gin-gonic/gin"
	goredis "github.com/go-redis/redis/v8"
	"github.com/stretchr/testify/assert"
	"gorm.io/gorm/clause"
)

// cacheInvalidationSite 是入口里失效用户缓存与令牌缓存的一处调用点。
type cacheInvalidationSite struct {
	name string
	// failure 是系统错误日志里说明失效缓存这一步的文字。
	failure string
	// arrange 准备这一处需要的数据并返回走到失效缓存这一步的一次请求；每次调用都准备一份新的数据。
	arrange func(t *testing.T) cacheInvalidationAttempt
}

// cacheInvalidationAttempt 是走到失效缓存这一步的一次请求，以及失效缓存之前已经生效的变更。
type cacheInvalidationAttempt struct {
	// request 发起这一次请求。
	request func(t *testing.T) testsupport.APIResponse
	// userID 是被变更的用户。
	userID int
	// audit、operationLog 是失效缓存之前写下的审计日志的描述与操作日志的内容，没有为空。
	audit        string
	operationLog string
	// applied 断言已经写入数据库的变更仍然生效。
	applied func(t *testing.T)
}

// cacheInvalidationSites 列出用户控制器的每一个入口里失效用户缓存与令牌缓存的调用点。
func cacheInvalidationSites() []cacheInvalidationSite {
	sites := []cacheInvalidationSite{
		{
			name:    "管理员修改用户",
			failure: "failed to invalidate user caches after admin updating user",
			arrange: func(t *testing.T) cacheInvalidationAttempt {
				const (
					username    = "cache-update-target"
					newPassword = "new-password-123"
				)
				adminID := testsupport.SeedUser(t, "cache-update-admin", map[string]any{"role": common.RoleRootUser})
				userID := seedPasswordUser(t, username, map[string]any{"quota": 100}, "original-password")
				return cacheInvalidationAttempt{
					request: func(t *testing.T) testsupport.APIResponse {
						return testsupport.Call(t, usercontroller.UpdateUser, adminResetPassword(adminID, userID, username, newPassword))
					},
					userID:       userID,
					audit:        "修改用户: " + username,
					operationLog: fmt.Sprintf("管理员将用户额度从 %s修改为 %s", infralog.LogQuota(100), infralog.LogQuota(200)),
					applied: func(t *testing.T) {
						assertPassword(t, userID, newPassword)
						assertQuota(t, userID, 200)
						assert.Equal(t, 2, testsupport.LoadAuthVersion(t, userID), "变更已经生效，凭证版本号已加一")
					},
				}
			},
		},
		{
			name:    "用户修改自己的密码",
			failure: "failed to invalidate user caches after self update",
			arrange: func(t *testing.T) cacheInvalidationAttempt {
				const (
					username         = "cache-self-update"
					originalPassword = "original-password"
					newPassword      = "new-password-123"
				)
				userID := seedPasswordUser(t, username, nil, originalPassword)
				return cacheInvalidationAttempt{
					request: func(t *testing.T) testsupport.APIResponse {
						return testsupport.Call(t, usercontroller.UpdateSelf, selfPasswordChange(userID, username, originalPassword, newPassword))
					},
					userID: userID,
					applied: func(t *testing.T) {
						assertPassword(t, userID, newPassword)
						assert.Equal(t, 2, testsupport.LoadAuthVersion(t, userID), "变更已经生效，凭证版本号已加一")
					},
				}
			},
		},
		{
			name:    "管理员删除用户",
			failure: "failed to invalidate user caches after admin deleting user",
			arrange: func(t *testing.T) cacheInvalidationAttempt {
				const username = "cache-delete-target"
				adminID := testsupport.SeedUser(t, "cache-delete-admin", map[string]any{"role": common.RoleRootUser})
				userID := testsupport.SeedUser(t, username, nil)
				request := testsupport.Request{
					Method:  http.MethodDelete,
					Pattern: "/api/user/:id",
					Target:  fmt.Sprintf("/api/user/%d", userID),
					Values:  map[string]any{"id": adminID, "role": common.RoleRootUser},
				}
				return cacheInvalidationAttempt{
					request: func(t *testing.T) testsupport.APIResponse {
						return testsupport.Call(t, usercontroller.DeleteUser, request)
					},
					userID: userID,
					audit:  "删除用户: " + username,
					applied: func(t *testing.T) {
						assertUserRowCount(t, userID, 0, "删除已经生效，用户行已不在库里")
					},
				}
			},
		},
		{
			name:    "用户注销自己的账户",
			failure: "failed to invalidate user caches after self deletion",
			arrange: func(t *testing.T) cacheInvalidationAttempt {
				userID := testsupport.SeedUser(t, "cache-self-delete", nil)
				request := testsupport.Request{
					Method: http.MethodDelete,
					Target: "/api/user/self",
					Values: map[string]any{"id": userID},
				}
				return cacheInvalidationAttempt{
					request: func(t *testing.T) testsupport.APIResponse {
						return testsupport.Call(t, usercontroller.DeleteSelf, request)
					},
					userID: userID,
					applied: func(t *testing.T) {
						if _, found := testsupport.LoadUser(t, userID); found {
							t.Errorf("注销已经生效，用户 %d 不应仍在库里", userID)
						}
					},
				}
			},
		},
		{
			name:    "管理接口删除用户",
			failure: "failed to invalidate user caches after user deletion",
			arrange: func(t *testing.T) cacheInvalidationAttempt {
				adminID := testsupport.SeedUser(t, "cache-manage-delete-admin", nil)
				userID := testsupport.SeedUser(t, "cache-manage-delete-target", nil)
				router := manageUserRouter(adminID)
				return cacheInvalidationAttempt{
					request: func(t *testing.T) testsupport.APIResponse {
						return manageUserDelete(t, router, userID)
					},
					userID: userID,
					audit:  "管理用户: delete",
					applied: func(t *testing.T) {
						if _, found := testsupport.LoadUser(t, userID); found {
							t.Errorf("删除已经生效，用户 %d 不应仍在库里", userID)
						}
						assert.Equal(t, 2, authVersionIncludingDeleted(t, userID), "删除已经生效，这一行的凭证版本号已加一")
					},
				}
			},
		},
		{
			name:    "管理接口调整用户额度",
			failure: "failed to invalidate user caches after admin adjusting user quota",
			arrange: func(t *testing.T) cacheInvalidationAttempt {
				adminID := testsupport.SeedUser(t, "cache-quota-admin", nil)
				userID := testsupport.SeedUser(t, "cache-quota-target", map[string]any{"quota": 100})
				router := manageUserRouter(adminID)
				body := fmt.Sprintf(`{"id":%d,"action":"add_quota","mode":"add","value":50}`, userID)
				return cacheInvalidationAttempt{
					request: func(t *testing.T) testsupport.APIResponse {
						return postUserRoute(t, router, "/api/user/manage", body)
					},
					userID:       userID,
					audit:        "管理用户: 调整额度",
					operationLog: fmt.Sprintf("管理员调整用户额度从 %s 到 %s", infralog.LogQuota(100), infralog.LogQuota(150)),
					applied:      func(t *testing.T) { assertQuota(t, userID, 150) },
				}
			},
		},
		{
			name:    "绑定邮箱",
			failure: "failed to invalidate user caches after binding email",
			arrange: func(t *testing.T) cacheInvalidationAttempt {
				const email = "cache-email-bind@example.com"
				userID := testsupport.SeedUser(t, "cache-email-bind", nil)
				security.RegisterVerificationCodeWithKey(email, "123456", security.EmailVerificationPurpose)
				router := emailBindRouter(userID)
				return cacheInvalidationAttempt{
					request: func(t *testing.T) testsupport.APIResponse { return bindEmail(t, router, email) },
					userID:  userID,
					applied: func(t *testing.T) {
						if user, found := testsupport.LoadUser(t, userID); !found || user.Email != email {
							t.Errorf("绑定已经生效，邮箱 = %q（用户存在 %v）, want %q", user.Email, found, email)
						}
					},
				}
			},
		},
		{
			name:    "划转邀请额度",
			failure: "failed to invalidate user caches after transferring invite quota",
			arrange: func(t *testing.T) cacheInvalidationAttempt {
				transfer := int(common.QuotaPerUnit)
				userID := testsupport.SeedUser(t, "cache-aff-transfer", map[string]any{"aff_quota": 2 * transfer})
				request := testsupport.Request{
					Method: http.MethodPost,
					Target: "/api/user/aff_transfer",
					Body:   fmt.Sprintf(`{"quota":%d}`, transfer),
					Values: map[string]any{"id": userID},
				}
				return cacheInvalidationAttempt{
					request: func(t *testing.T) testsupport.APIResponse {
						return testsupport.Call(t, usercontroller.TransferAffQuota, request)
					},
					userID: userID,
					applied: func(t *testing.T) {
						user, found := testsupport.LoadUser(t, userID)
						if !found {
							t.Fatalf("用户 %d 不在库里", userID)
						}
						assert.Equal(t, transfer, user.Quota, "划转已经生效，余额加上划转的额度")
						assert.Equal(t, transfer, user.AffQuota, "划转已经生效，邀请剩余额度减去划转的额度")
					},
				}
			},
		},
		{
			name:    "修改用户设置",
			failure: "failed to invalidate user caches after updating user setting",
			arrange: func(t *testing.T) cacheInvalidationAttempt {
				userID := testsupport.SeedUser(t, "cache-setting", nil)
				request := testsupport.Request{
					Method: http.MethodPut,
					Target: "/api/user/self/setting",
					Body:   `{"notify_type":"email","quota_warning_threshold":10}`,
					Values: map[string]any{"id": userID},
				}
				return cacheInvalidationAttempt{
					request: func(t *testing.T) testsupport.APIResponse {
						return testsupport.Call(t, usercontroller.UpdateUserSetting, request)
					},
					userID: userID,
					applied: func(t *testing.T) {
						user, found := testsupport.LoadUser(t, userID)
						if !found {
							t.Fatalf("用户 %d 不在库里", userID)
						}
						var setting shared.UserSetting
						if err := jsonx.Unmarshal([]byte(user.Setting), &setting); err != nil {
							t.Fatalf("解析用户 %d 的设置失败: %v", userID, err)
						}
						assert.Equal(t, shared.UserSetting{NotifyType: shared.NotifyTypeEmail, QuotaWarningThreshold: 10}, setting,
							"变更已经生效，设置已写入数据库")
					},
				}
			},
		},
		{
			name:    "按标识拉黑用户",
			failure: "failed to invalidate user caches after banning user",
			arrange: func(t *testing.T) cacheInvalidationAttempt {
				const username = "cache-ban-target"
				adminID := testsupport.SeedUser(t, "cache-ban-admin", nil)
				userID := testsupport.SeedUser(t, username, map[string]any{"github_id": "583231"})
				router := manageUserRouter(adminID)
				router.POST("/api/user/ban", usercontroller.BanUserByIdentifier)
				return cacheInvalidationAttempt{
					request: func(t *testing.T) testsupport.APIResponse {
						return postUserRoute(t, router, "/api/user/ban", `{"type":"github_id","value":"583231"}`)
					},
					userID: userID,
					audit:  "拉黑用户: " + username,
					applied: func(t *testing.T) {
						if user, found := testsupport.LoadUser(t, userID); !found || user.Status != common.UserStatusDisabled {
							t.Errorf("拉黑已经生效，用户 %d 的状态 = %d（用户存在 %v）, want 已禁用", userID, user.Status, found)
						}
					},
				}
			},
		},
	}

	// 管理接口的禁用、启用、提升与降级共用一处失效缓存。
	for _, action := range []struct {
		name       string
		action     string
		seed       map[string]any
		wantRole   int
		wantStatus int
	}{
		{name: "管理接口禁用用户", action: "disable", wantRole: common.RoleCommonUser, wantStatus: common.UserStatusDisabled},
		{name: "管理接口启用用户", action: "enable", seed: map[string]any{"status": common.UserStatusDisabled},
			wantRole: common.RoleCommonUser, wantStatus: common.UserStatusEnabled},
		{name: "管理接口提升用户为管理员", action: "promote", wantRole: common.RoleAdminUser, wantStatus: common.UserStatusEnabled},
		{name: "管理接口把用户降为普通用户", action: "demote", seed: map[string]any{"role": common.RoleAdminUser},
			wantRole: common.RoleCommonUser, wantStatus: common.UserStatusEnabled},
	} {
		sites = append(sites, cacheInvalidationSite{
			name:    action.name,
			failure: "failed to invalidate user caches after admin managing user",
			arrange: func(t *testing.T) cacheInvalidationAttempt {
				username := "cache-manage-" + action.action
				adminID := testsupport.SeedUser(t, username+"-admin", nil)
				userID := testsupport.SeedUser(t, username, action.seed)
				router := manageUserRouter(adminID)
				body := fmt.Sprintf(`{"id":%d,"action":%q}`, userID, action.action)
				return cacheInvalidationAttempt{
					request: func(t *testing.T) testsupport.APIResponse {
						return postUserRoute(t, router, "/api/user/manage", body)
					},
					userID: userID,
					audit:  "管理用户: " + action.action,
					applied: func(t *testing.T) {
						if user, found := testsupport.LoadUser(t, userID); !found || user.Role != action.wantRole || user.Status != action.wantStatus {
							t.Errorf("变更已经生效，用户 %d 的角色与状态 = %d / %d（用户存在 %v）, want %d / %d",
								userID, user.Role, user.Status, found, action.wantRole, action.wantStatus)
						}
					},
				}
			},
		})
	}
	return sites
}

// postUserRoute 经 router 向 path 发出 POST 请求，请求体为 body。
func postUserRoute(t *testing.T, router *gin.Engine, path, body string) testsupport.APIResponse {
	t.Helper()

	testsupport.InitTranslations(t)
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, path, strings.NewReader(body)))
	return testsupport.DecodeResponse(t, recorder)
}

// assertUserRowCount 断言连同已软删除的行在内，主键为 userID 的用户行数等于 want；message 说明这一断言对应的事实。
func assertUserRowCount(t *testing.T, userID int, want int64, message string) {
	t.Helper()

	var count int64
	if err := dbstore.DB.Unscoped().Model(&userstore.User{}).Where(clause.Eq{Column: clause.Column{Name: "id"}, Value: userID}).Count(&count).Error; err != nil {
		t.Fatalf("统计用户 %d 的行数失败: %v", userID, err)
	}
	assert.Equal(t, want, count, message)
}

// assertCacheInvalidationFailureIsReported 断言 attempt 这一次请求在失效缓存出错时的回应：回应数据库错误，留下说明这一步
// 并带着原因 reason 的系统错误日志；已经写入数据库的变更不回滚，失效缓存之前写下的操作日志与审计日志都在。
func assertCacheInvalidationFailureIsReported(t *testing.T, attempt cacheInvalidationAttempt, failed testsupport.APIResponse,
	logs *bytes.Buffer, failure, reason string) {
	t.Helper()

	testsupport.AssertAPIFailure(t, failed, i18n.MsgDatabaseError)
	logtest.AssertSysErrorContains(t, logs, failure)
	logtest.AssertSysErrorContains(t, logs, reason)
	attempt.applied(t)
	if attempt.audit != "" {
		assert.Equal(t, int64(1), testsupport.CountAuditLogs(t, attempt.audit), "失效缓存之前写下的审计日志已记录")
	}
	if attempt.operationLog != "" {
		assert.Equal(t, int64(1), testsupport.CountUserLogs(t, attempt.userID, attempt.operationLog), "失效缓存之前写下的操作日志已记录")
	}
}

// assertUserCacheInvalidationFailureIsReported 变更已经写入数据库之后失效用户缓存出错：入口回应数据库错误并留下带原因的
// 系统错误日志；已经写入数据库的变更不回滚，操作日志与审计日志已写下。
func assertUserCacheInvalidationFailureIsReported(t *testing.T) {
	t.Helper()

	testsupport.InitTranslations(t)
	testsupport.EnableAudit(t)
	for _, site := range cacheInvalidationSites() {
		t.Run(site.name, func(t *testing.T) {
			attempt := site.arrange(t)
			logs := testsupport.CaptureSysError(t)
			failed := callWithRedisDown(t, attempt.request)
			assertCacheInvalidationFailureIsReported(t, attempt, failed, logs, site.failure, testsupport.ClosedRedisClientError)
		})
	}
}

// assertTokenCacheInvalidationFailureIsReported 变更已经写入数据库之后失效令牌缓存出错：入口回应数据库错误并留下带原因的
// 系统错误日志；已经写入数据库的变更不回滚，操作日志与审计日志已写下。
func assertTokenCacheInvalidationFailureIsReported(t *testing.T) {
	t.Helper()

	testsupport.InitTranslations(t)
	testsupport.EnableAudit(t)
	for _, site := range cacheInvalidationSites() {
		t.Run(site.name, func(t *testing.T) {
			attempt := site.arrange(t)
			logs := testsupport.CaptureSysError(t)
			failed := callWithFailingTokenLookup(t, attempt.request)
			assertCacheInvalidationFailureIsReported(t, attempt, failed, logs, site.failure, testsupport.FaultError.Error())
		})
	}
}

// callWithRedisDown 在 Redis 不可用期间执行 request：缓存走 Redis 模式，客户端是一个已经关闭的连接池。
// 切换与复原之前都先排空后台任务，后台协程不会读到换进换出的客户端。
func callWithRedisDown(t *testing.T, request func(t *testing.T) testsupport.APIResponse) testsupport.APIResponse {
	t.Helper()

	runtime.WaitRelayTasks()
	stop := testsupport.FailUserCacheInvalidation(t)
	defer func() {
		runtime.WaitRelayTasks()
		stop()
	}()
	return request(t)
}

// callWithFailingTokenLookup 在失效令牌缓存时读取用户令牌出错的情况下执行 request：缓存走 Redis 模式并接入内嵌 Redis，
// 用户缓存照常失效，这次请求里对令牌表 key 列的查询出错。
func callWithFailingTokenLookup(t *testing.T, request func(t *testing.T) testsupport.APIResponse) testsupport.APIResponse {
	t.Helper()

	runtime.WaitRelayTasks()
	useEmbeddedRedis(t)
	stop := testsupport.FailReads(t, testsupport.TableOf("tokens"))
	defer func() {
		runtime.WaitRelayTasks()
		stop()
	}()
	return request(t)
}

// useEmbeddedRedis 让缓存走 Redis 模式并接入内嵌 Redis，返回接入的客户端；测试结束时排空后台任务、复原开关与
// 客户端并关闭客户端。
func useEmbeddedRedis(t *testing.T) *goredis.Client {
	t.Helper()

	previousEnabled, previousClient := redis.RedisEnabled, redis.RDB
	server := miniredis.RunT(t)
	client := goredis.NewClient(&goredis.Options{Addr: server.Addr()})
	redis.RedisEnabled, redis.RDB = true, client
	t.Cleanup(func() {
		runtime.WaitRelayTasks()
		redis.RedisEnabled, redis.RDB = previousEnabled, previousClient
		if err := client.Close(); err != nil {
			t.Errorf("关闭内嵌 Redis 的客户端失败: %v", err)
		}
	})
	return client
}

// openCacheInvalidationTestDB 用 SQLite 准备各入口用到的表。管理员删除用户时会在事务里一并删除用户的 2FA 备用码。
func openCacheInvalidationTestDB(t *testing.T) {
	t.Helper()

	openUserAuthVersionTestDB(t, &twofastore.TwoFABackupCode{})
}

// 变更用户之后失效用户缓存出错：入口回应数据库错误，已经写入数据库的变更不回滚，操作日志与审计日志已写下。
func TestUserCacheInvalidationFailureIsReported(t *testing.T) {
	openCacheInvalidationTestDB(t)
	assertUserCacheInvalidationFailureIsReported(t)
}

// 变更用户之后失效令牌缓存出错：入口回应数据库错误，已经写入数据库的变更不回滚，操作日志与审计日志已写下。
func TestTokenCacheInvalidationFailureIsReported(t *testing.T) {
	openCacheInvalidationTestDB(t)
	assertTokenCacheInvalidationFailureIsReported(t)
}
