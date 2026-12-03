package usercontroller_test

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/NookMux/NookMux/internal/common"
	"github.com/NookMux/NookMux/internal/common/logtest"
	"github.com/NookMux/NookMux/internal/httpapi/controller/testsupport"
	usercontroller "github.com/NookMux/NookMux/internal/httpapi/controller/user"
	"github.com/NookMux/NookMux/internal/i18n"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	userstore "github.com/NookMux/NookMux/internal/store/user"
	"github.com/gin-gonic/gin"
)

// adminUserEntry 是管理端按主键定位用户的一个入口：request 以超级管理员 adminID 的身份对主键为 userID
// 的用户发起请求。
type adminUserEntry struct {
	name string
	// tag 是这个入口专用的用户名后缀，各入口准备的测试用户互不重名。
	tag     string
	handler func(c *gin.Context)
	request func(adminID, userID int) testsupport.Request
}

// adminUserEntries 列出管理端按主键定位用户的三个入口：读取、修改与删除。
func adminUserEntries() []adminUserEntry {
	return []adminUserEntry{
		{
			name:    "读取用户",
			tag:     "read",
			handler: usercontroller.GetUser,
			request: func(_, userID int) testsupport.Request {
				return testsupport.Request{
					Method:  http.MethodGet,
					Pattern: "/api/user/:id",
					Target:  fmt.Sprintf("/api/user/%d", userID),
					Values:  map[string]any{"role": common.RoleRootUser},
				}
			},
		},
		{
			name:    "修改用户",
			tag:     "update",
			handler: usercontroller.UpdateUser,
			request: func(adminID, userID int) testsupport.Request {
				return testsupport.Request{
					Method: http.MethodPut,
					Target: "/api/user/",
					Body:   fmt.Sprintf("{\"id\":%d,\"username\":\"not-found-target\",\"display_name\":\"改后的显示名\",\"role\":%d,\"group\":\"default\"}", userID, common.RoleCommonUser),
					Values: map[string]any{"id": adminID, "role": common.RoleRootUser},
				}
			},
		},
		{
			name:    "删除用户",
			tag:     "delete",
			handler: usercontroller.DeleteUser,
			request: func(adminID, userID int) testsupport.Request {
				return testsupport.Request{
					Method:  http.MethodDelete,
					Pattern: "/api/user/:id",
					Target:  fmt.Sprintf("/api/user/%d", userID),
					Values:  map[string]any{"id": adminID, "role": common.RoleRootUser},
				}
			},
		},
	}
}

// assertAdminUserEntriesReportMissingUser 管理端读取、修改、删除用户：目标用户不存在时回应「用户不存在」，
// 不回应数据库错误；读取目标用户出错时回应数据库错误并留下带原因的系统错误日志，目标用户保持原样。
func assertAdminUserEntriesReportMissingUser(t *testing.T) {
	t.Helper()

	const missingID = 999999
	if count := testsupport.CountUsers(t, "id", missingID); count != 0 {
		t.Fatalf("主键 %d 已被占用，换一个不存在的主键", missingID)
	}
	adminID := testsupport.SeedUser(t, "not-found-admin", map[string]any{"role": common.RoleRootUser})

	for _, entry := range adminUserEntries() {
		t.Run(entry.name, func(t *testing.T) {
			missing := testsupport.Call(t, entry.handler, entry.request(adminID, missingID))
			testsupport.AssertAPIFailure(t, missing, i18n.MsgUserNotExists)

			targetID := testsupport.SeedUser(t, "not-found-target-"+entry.tag, map[string]any{"display_name": "原显示名"})
			logs := testsupport.CaptureSysError(t)
			stop := testsupport.FailReads(t, testsupport.NthReadOf("users", 1))
			failed := testsupport.Call(t, entry.handler, entry.request(adminID, targetID))
			stop()
			testsupport.AssertAPIFailure(t, failed, i18n.MsgDatabaseError)
			logtest.AssertSysErrorContains(t, logs, testsupport.FaultError.Error())

			target, found := testsupport.LoadUser(t, targetID)
			if !found {
				t.Fatalf("读取目标用户出错后用户 %d 不在了库里", targetID)
			}
			if target.DisplayName != "原显示名" {
				t.Errorf("读取目标用户出错后显示名 = %q, want 保持 %q", target.DisplayName, "原显示名")
			}
		})
	}
}

// assertManageUserReportsDeletedUser 管理接口对已注销的用户执行启用、禁用、提升或降级：通过了动作自身的
// 检查之后，写入前读不到未注销的用户行，回应「用户不存在」，这一行保持已注销。
func assertManageUserReportsDeletedUser(t *testing.T) {
	t.Helper()

	actions := []struct {
		name   string
		action string
		seed   map[string]any
	}{
		{name: "启用", action: "enable"},
		{name: "禁用", action: "disable"},
		{name: "提升", action: "promote"},
		{name: "降级", action: "demote", seed: map[string]any{"role": common.RoleAdminUser}},
	}
	for i, tc := range actions {
		t.Run(tc.name, func(t *testing.T) {
			username := fmt.Sprintf("manage-deleted-%d", i)
			deletedID := testsupport.SeedUser(t, username, tc.seed)
			if err := userstore.SoftDeleteUserByIdTx(dbstore.DB, deletedID); err != nil {
				t.Fatalf("注销用户 %s 失败: %v", username, err)
			}
			adminID := testsupport.SeedUser(t, username+"-admin", map[string]any{"role": common.RoleRootUser})
			router := manageUserRouter(adminID)

			body := fmt.Sprintf("{\"id\":%d,\"action\":%q}", deletedID, tc.action)
			response := postUserRoute(t, router, "/api/user/manage", body)
			testsupport.AssertAPIFailure(t, response, i18n.MsgUserNotExists)
			if count := testsupport.CountUsers(t, "id", deletedID); count != 0 {
				t.Errorf("用户 %d 仍是未注销的用户, want 保持已注销", deletedID)
			}
		})
	}
}

// 管理端读取、修改、删除用户时目标用户不存在回应「用户不存在」，读取出错回应数据库错误。
func TestAdminUserEntriesReportMissingUser(t *testing.T) {
	openUserAuthVersionTestDB(t)
	assertAdminUserEntriesReportMissingUser(t)
}

// 管理接口对已注销的用户执行启用、禁用、提升或降级时回应「用户不存在」。
func TestManageUserReportsDeletedUser(t *testing.T) {
	openUserAuthVersionTestDB(t)
	assertManageUserReportsDeletedUser(t)
}
