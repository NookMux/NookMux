package usercontroller_test

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/NookMux/NookMux/internal/common"
	"github.com/NookMux/NookMux/internal/httpapi/controller/testsupport"
	usercontroller "github.com/NookMux/NookMux/internal/httpapi/controller/user"
	auditstore "github.com/NookMux/NookMux/internal/store/audit"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	userstore "github.com/NookMux/NookMux/internal/store/user"
	"github.com/NookMux/NookMux/pkg/jsonx"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm/clause"
)

// auditChanges 返回描述为 description 的那一条审计日志记录的变更：before、after 各是变化字段在变更前、
// 变更后的值。审计日志经后台任务异步写入，读取前先等后台任务结束。
func auditChanges(t *testing.T, description string) (before map[string]any, after map[string]any) {
	t.Helper()

	require.Equal(t, int64(1), testsupport.CountAuditLogs(t, description), "描述为 %q 的审计日志条数", description)
	var logs []auditstore.AuditLog
	if err := dbstore.DB.Where(clause.Eq{Column: clause.Column{Name: "description"}, Value: description}).Order(clause.OrderByColumn{Column: clause.Column{Name: "id"}}).Find(&logs).Error; err != nil {
		t.Fatalf("读取描述为 %q 的审计日志失败: %v", description, err)
	}
	if err := jsonx.Unmarshal([]byte(logs[0].BeforeData), &before); err != nil {
		t.Fatalf("解析审计日志 %q 的变更前数据失败: %v", description, err)
	}
	if err := jsonx.Unmarshal([]byte(logs[0].AfterData), &after); err != nil {
		t.Fatalf("解析审计日志 %q 的变更后数据失败: %v", description, err)
	}
	return before, after
}

// assertAuditFields 断言审计日志一侧的数据 side 里，fields 列出的各字段的值与给定值相等。
func assertAuditFields(t *testing.T, side map[string]any, fields map[string]any, message string) {
	t.Helper()

	for field, want := range fields {
		assert.Equal(t, want, side[field], "%s：%s", message, field)
	}
}

// assertManageUserDisableReportsAppliedState 管理接口禁用用户并写下封禁备注：回应里的状态是禁用，审计日志
// 记下备注从原值改为封禁备注。
func assertManageUserDisableReportsAppliedState(t *testing.T) {
	t.Helper()

	testsupport.EnableAudit(t)

	const username = "applied-state-manage"
	adminID := testsupport.SeedUser(t, "applied-state-admin", map[string]any{"role": common.RoleRootUser})
	userID := testsupport.SeedUser(t, username, map[string]any{"remark": "原备注"})
	router := manageUserRouter(adminID)

	body := fmt.Sprintf("{\"id\":%d,\"action\":\"disable\",\"remark\":\"滥用接口\"}", userID)
	done := postUserRoute(t, router, "/api/user/manage", body)
	testsupport.AssertAPISuccess(t, done)
	var reported userstore.User
	testsupport.DecodeData(t, done, &reported)
	assert.Equal(t, userstore.User{Role: common.RoleCommonUser, Status: common.UserStatusDisabled}, reported, "回应里是变更后的角色与状态")

	before, after := auditChanges(t, "管理用户: disable")
	assertAuditFields(t, after, map[string]any{"action": "disable", "remark": "滥用接口"}, "审计日志的变更后数据")
	assertAuditFields(t, before, map[string]any{"remark": "原备注"}, "审计日志的变更前数据")
}

// assertBanReportsAppliedState 按第三方账号拉黑用户并写下封禁备注：回应里用户的状态是禁用，审计日志记下
// 状态由启用变为禁用、备注由原值改为封禁备注。
func assertBanReportsAppliedState(t *testing.T) {
	t.Helper()

	testsupport.EnableAudit(t)

	const username = "applied-state-ban"
	adminID := testsupport.SeedUser(t, "applied-state-ban-admin", map[string]any{"role": common.RoleRootUser})
	testsupport.SeedUser(t, username, map[string]any{"github_id": "583231", "remark": "原备注"})
	router := manageUserRouter(adminID)
	router.POST("/api/user/ban", usercontroller.BanUserByIdentifier)

	body := "{\"type\":\"github_id\",\"value\":\"583231\",\"remark\":\"恶意注册\"}"
	done := postUserRoute(t, router, "/api/user/ban", body)
	testsupport.AssertAPISuccess(t, done)
	var response usercontroller.BanUserResponse
	testsupport.DecodeData(t, done, &response)
	require.NotNil(t, response.User, "回应里带有被拉黑的用户")
	assert.Equal(t, common.UserStatusDisabled, response.User.Status, "回应里用户的状态是变更后的值")

	before, after := auditChanges(t, "拉黑用户: "+username)
	assertAuditFields(t, after, map[string]any{"status": float64(common.UserStatusDisabled), "remark": "恶意注册"}, "审计日志的变更后数据")
	assertAuditFields(t, before, map[string]any{"status": float64(common.UserStatusEnabled), "remark": "原备注"}, "审计日志的变更前数据")
}

// assertAdminEditReportsAppliedState 管理员修改用户的显示名、额度与备注：审计日志记下这三个字段从原值改为
// 提交的值。
func assertAdminEditReportsAppliedState(t *testing.T) {
	t.Helper()

	testsupport.EnableAudit(t)

	const username = "applied-state-edit"
	adminID := testsupport.SeedUser(t, "applied-state-edit-admin", map[string]any{"role": common.RoleRootUser})
	userID := testsupport.SeedUser(t, username, map[string]any{"display_name": "原显示名", "quota": 100})
	request := testsupport.Request{
		Method: http.MethodPut,
		Target: "/api/user/",
		Body:   fmt.Sprintf("{\"id\":%d,\"username\":%q,\"display_name\":\"改后的显示名\",\"role\":%d,\"quota\":200,\"group\":\"default\",\"remark\":\"新备注\"}", userID, username, common.RoleCommonUser),
		Values: map[string]any{"id": adminID, "role": common.RoleRootUser},
	}
	testsupport.AssertAPISuccess(t, testsupport.Call(t, usercontroller.UpdateUser, request))

	before, after := auditChanges(t, "修改用户: "+username)
	assertAuditFields(t, after, map[string]any{"display_name": "改后的显示名", "quota": float64(200), "remark": "新备注"}, "审计日志的变更后数据")
	assertAuditFields(t, before, map[string]any{"display_name": "原显示名", "quota": float64(100)}, "审计日志的变更前数据")
}

// 管理员变更用户之后，回应与审计日志的变更后数据都是变更后的值。
func TestUserChangesReportAppliedState(t *testing.T) {
	openUserAuthVersionTestDB(t)
	assertManageUserDisableReportsAppliedState(t)
	assertBanReportsAppliedState(t)
	assertAdminEditReportsAppliedState(t)
}
