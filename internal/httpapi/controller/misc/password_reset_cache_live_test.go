package misccontroller_test

import "testing"

// 在当前库上，找回口令成功：用户缓存与令牌缓存各失效一次，回应与重置凭证的消费不变。
func TestLiveResetPasswordInvalidatesCachesOnce(t *testing.T) {
	bootMiscErrorStore(t)
	assertResetPasswordInvalidatesCachesOnce(t)
}

// 在当前库上，找回口令提交之后失效用户缓存出错：回应数据库错误，已经提交的口令重置不回滚。
func TestLiveResetPasswordReportsUserCacheInvalidationFailure(t *testing.T) {
	bootMiscErrorStore(t)
	assertResetPasswordReportsUserCacheInvalidationFailure(t)
}

// 在当前库上，找回口令提交之后失效令牌缓存出错：回应数据库错误，已经提交的口令重置不回滚。
func TestLiveResetPasswordReportsTokenCacheInvalidationFailure(t *testing.T) {
	bootMiscErrorStore(t)
	assertResetPasswordReportsTokenCacheInvalidationFailure(t)
}
