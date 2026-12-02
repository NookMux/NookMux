package secureverificationcontroller_test

import "testing"

// 在当前库上通用安全验证读取当前用户被数据库拒绝时回应数据库错误；用户已不存在时回应用户信息获取失败。
func TestLiveUniversalVerifySeparatesUserLookupFailureFromMissingUser(t *testing.T) {
	bootUniversalVerifyStore(t)
	assertUniversalVerifySeparatesUserLookupFailureFromMissingUser(t)
}
