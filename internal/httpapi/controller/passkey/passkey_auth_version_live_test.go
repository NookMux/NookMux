package passkeycontroller_test

import "testing"

// 在当前库上管理员重置用户的 Passkey 之后既有会话没有被失效时不回应成功，不留审计日志。
func TestLiveAdminResetPasskeyReportsErrorWhenSessionsAreNotInvalidated(t *testing.T) {
	bootPasskeyControllerStore(t)
	assertAdminResetPasskeyReportsErrorWhenSessionsAreNotInvalidated(t)
}
