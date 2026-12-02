package usercontroller_test

import "testing"

// 在当前库上，带邀请码注册时任一处写不进库即整体回滚，不留下账号；故障排除后注册成功，三项赠送到账。
func TestLiveRegisterRollsBackWhenAnyWriteFails(t *testing.T) {
	bootUserDBErrorStore(t)
	assertRegisterRollsBackWhenAnyWriteFails(t)
}
