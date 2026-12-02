package usercontroller_test

import "testing"

// 在当前库上管理员重置用户口令之后既有会话没有被失效时不回应成功：资料与口令的修改一并回滚，不留操作日志与
// 审计日志。
func TestLiveAdminPasswordResetRollsBackWhenSessionsCannotBeInvalidated(t *testing.T) {
	bootUserDBErrorStore(t)
	assertAdminPasswordResetRollsBackWhenSessionsCannotBeInvalidated(t)
}

// 在当前库上用户修改自己的密码之后既有会话没有被失效时不回应成功：口令修改一并回滚。
func TestLiveSelfPasswordChangeRollsBackWhenSessionsCannotBeInvalidated(t *testing.T) {
	bootUserDBErrorStore(t)
	assertSelfPasswordChangeRollsBackWhenSessionsCannotBeInvalidated(t)
}

// 在当前库上管理员经管理接口删除用户之后既有会话没有被失效时不回应成功：删除一并回滚，不留审计日志。
func TestLiveManageUserDeleteRollsBackWhenSessionsCannotBeInvalidated(t *testing.T) {
	bootUserDBErrorStore(t)
	assertManageUserDeleteRollsBackWhenSessionsCannotBeInvalidated(t)
}
