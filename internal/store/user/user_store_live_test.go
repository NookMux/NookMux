package userstore_test

import "testing"

// TestLiveFindRootUserReturnsSmallestActiveRoot 在当前库上 FindRootUser 返回主键最小的未软删除的超级管理员。
func TestLiveFindRootUserReturnsSmallestActiveRoot(t *testing.T) {
	bootUserErrorStore(t)
	assertFindRootUser(t)
}

// TestLiveUserLookupsByIdAndUniqueness 在当前库上按主键读用户整行与状态、判断访问令牌是否被占用、统计邮箱
// 占用数时对软删除用户的取舍各不相同。
func TestLiveUserLookupsByIdAndUniqueness(t *testing.T) {
	bootUserErrorStore(t)
	assertUserLookupsByIdAndUniqueness(t)
}

// TestLiveSearchUsersAdvancedMatchesLiterally 在当前库上搜索用户时关键字里的 % 与 _ 按字面比较，分组按字面等值过滤。
func TestLiveSearchUsersAdvancedMatchesLiterally(t *testing.T) {
	bootUserErrorStore(t)
	assertSearchUsersAdvancedMatchesLiterally(t)
}

// TestLiveUserEditUpdateAndSoftDelete 在当前库上管理员修改资料、用户修改自己的资料、按本对象写入用户行与软删除
// 用户各自写入对应的列。
func TestLiveUserEditUpdateAndSoftDelete(t *testing.T) {
	bootUserErrorStore(t)
	assertUserEditUpdateAndSoftDelete(t)
}

// TestLiveUserQuotaAdjustments 在当前库上调整用户余额的三个入口只写额度列。
func TestLiveUserQuotaAdjustments(t *testing.T) {
	bootUserErrorStore(t)
	assertUserQuotaAdjustments(t)
}

// TestLiveOAuthBindingWrites 在当前库上绑定第三方账号只写两个绑定列，建号、绑定与注册赠送在同一个事务里完成。
func TestLiveOAuthBindingWrites(t *testing.T) {
	bootUserErrorStore(t)
	assertOAuthBindingWrites(t)
}
