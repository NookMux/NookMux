package twofacontroller_test

import "testing"

// 在当前库上管理员强制禁用 2FA 把「目标用户不存在」与「读取用户被数据库拒绝」分开回应。
func TestLiveAdminDisable2FASeparatesMissingUserFromDatabaseError(t *testing.T) {
	bootTwoFAStore(t)
	assertAdminDisable2FASeparatesMissingUserFromDatabaseError(t)
}
