package twofacontroller_test

import "testing"

// 在当前库上用户禁用 2FA 之后既有会话没有被失效时不回应成功，不留操作日志。
func TestLiveDisable2FAReportsErrorWhenSessionsAreNotInvalidated(t *testing.T) {
	bootTwoFAStore(t)
	assertDisable2FAReportsErrorWhenSessionsAreNotInvalidated(t)
}

// 在当前库上用户重新生成备用码之后既有会话没有被失效时不回应成功，不留操作日志。
func TestLiveRegenerateBackupCodesReportsErrorWhenSessionsAreNotInvalidated(t *testing.T) {
	bootTwoFAStore(t)
	assertRegenerateBackupCodesReportsErrorWhenSessionsAreNotInvalidated(t)
}

// 在当前库上管理员强制禁用 2FA 之后既有会话没有被失效时不回应成功，不留管理操作日志与审计日志。
func TestLiveAdminDisable2FAReportsErrorWhenSessionsAreNotInvalidated(t *testing.T) {
	bootTwoFAStore(t)
	assertAdminDisable2FAReportsErrorWhenSessionsAreNotInvalidated(t)
}
