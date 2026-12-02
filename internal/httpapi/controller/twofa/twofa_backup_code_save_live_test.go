package twofacontroller_test

import "testing"

// 在当前库上发起 2FA 设置时备用码写不进库：回应保存恢复码失败，系统错误日志带着数据库自己的原因。
func TestLiveSetup2FAReportsCauseWhenBackupCodesCannotBeSaved(t *testing.T) {
	bootTwoFAStore(t)
	assertSetup2FAReportsCauseWhenBackupCodesCannotBeSaved(t)
}

// 在当前库上重新生成备用码时新的备用码写不进库：回应保存恢复码失败，系统错误日志带着数据库自己的原因，
// 旧的备用码保持可用。
func TestLiveRegenerateBackupCodesReportsCauseWhenBackupCodesCannotBeSaved(t *testing.T) {
	bootTwoFAStore(t)
	assertRegenerateBackupCodesReportsCauseWhenBackupCodesCannotBeSaved(t)
}
