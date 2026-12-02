package usercontroller_test

import "testing"

// 在当前库上，打开默认令牌时注册：建号事务提交之后不回读用户行，默认令牌归属到新账号。
func TestLiveRegisterCreatesDefaultTokenForNewUser(t *testing.T) {
	bootUserDBErrorStore(t)
	assertRegisterCreatesDefaultTokenForNewUser(t)
}
