package usercontroller_test

import "testing"

// 在当前库上，变更用户之后失效用户缓存出错：入口回应数据库错误，已经写入数据库的变更不回滚，操作日志与审计日志已写下。
func TestLiveUserCacheInvalidationFailureIsReported(t *testing.T) {
	bootUserDBErrorStore(t)
	assertUserCacheInvalidationFailureIsReported(t)
}

// 在当前库上，变更用户之后失效令牌缓存出错：入口回应数据库错误，已经写入数据库的变更不回滚，操作日志与审计日志已写下。
func TestLiveTokenCacheInvalidationFailureIsReported(t *testing.T) {
	bootUserDBErrorStore(t)
	assertTokenCacheInvalidationFailureIsReported(t)
}
