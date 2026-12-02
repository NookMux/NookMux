package userstore_test

import "testing"

// 在当前库上，按邮箱重置口令只写库：缓存失效操作出错时照常完成，返回该用户的主键。
func TestLiveResetUserPasswordByEmailOnlyWritesDatabase(t *testing.T) {
	bootUserErrorStore(t)
	assertResetUserPasswordByEmailOnlyWritesDatabase(t)
}
