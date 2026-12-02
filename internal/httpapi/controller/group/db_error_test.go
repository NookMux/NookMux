package groupcontroller_test

import (
	"net/http"
	"testing"

	groupcontroller "github.com/NookMux/NookMux/internal/httpapi/controller/group"
	"github.com/NookMux/NookMux/internal/httpapi/controller/testsupport"
	"github.com/NookMux/NookMux/internal/i18n"
	userstore "github.com/NookMux/NookMux/internal/store/user"
)

// assertUserGroupsStopOnReadFailure 读取用户分组失败时，可用分组接口返回数据库错误，
// 不按默认分组给出可用分组与倍率。
func assertUserGroupsStopOnReadFailure(t *testing.T) {
	t.Helper()

	userID := testsupport.SeedUser(t, "group-user", nil)
	request := testsupport.Request{
		Method: http.MethodGet,
		Target: "/api/user/self/groups",
		Values: map[string]any{"id": userID},
	}

	// 对照：读取正常时返回可用分组。
	testsupport.AssertAPISuccess(t, testsupport.Call(t, groupcontroller.GetUserGroups, request))

	// 用户分组是对 users 表的第 1 次读取。
	stop := testsupport.FailReads(t, testsupport.NthReadOf("users", 1))
	testsupport.AssertAPIFailure(t, testsupport.Call(t, groupcontroller.GetUserGroups, request), i18n.MsgDatabaseError)
	stop()
}

func TestUserGroupsStopOnReadFailure(t *testing.T) {
	testsupport.OpenTestDB(t, &userstore.User{})
	assertUserGroupsStopOnReadFailure(t)
}
