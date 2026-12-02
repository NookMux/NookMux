package usercontroller_test

import "testing"

// 在当前库上，管理端读取、修改、删除用户时目标用户不存在回应「用户不存在」，读取出错回应数据库错误。
func TestLiveAdminUserEntriesReportMissingUser(t *testing.T) {
	bootUserDBErrorStore(t)
	assertAdminUserEntriesReportMissingUser(t)
}

// 在当前库上，管理接口对已注销的用户执行启用、禁用、提升或降级时回应「用户不存在」。
func TestLiveManageUserReportsDeletedUser(t *testing.T) {
	bootUserDBErrorStore(t)
	assertManageUserReportsDeletedUser(t)
}
