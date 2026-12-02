package usercontroller_test

import "testing"

// 在当前库上，管理员变更用户之后，回应与审计日志的变更后数据都是变更后的值。
func TestLiveUserChangesReportAppliedState(t *testing.T) {
	bootUserDBErrorStore(t)
	assertManageUserDisableReportsAppliedState(t)
	assertBanReportsAppliedState(t)
	assertAdminEditReportsAppliedState(t)
}
