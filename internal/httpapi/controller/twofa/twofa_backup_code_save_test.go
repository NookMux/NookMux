package twofacontroller_test

import (
	"testing"

	"github.com/NookMux/NookMux/internal/common/logtest"
	"github.com/NookMux/NookMux/internal/httpapi/controller/testsupport"
	twofacontroller "github.com/NookMux/NookMux/internal/httpapi/controller/twofa"
	"github.com/NookMux/NookMux/internal/i18n"
	"github.com/stretchr/testify/assert"
)

// assertSetup2FAReportsCauseWhenBackupCodesCannotBeSaved 发起 2FA 设置时备用码写不进库：回应「保存恢复码失败」，系统
// 错误日志记着这一步并带上数据库的原因，不回应成功。故障排除后照常开始设置。
func assertSetup2FAReportsCauseWhenBackupCodesCannotBeSaved(t *testing.T) {
	t.Helper()

	testsupport.InitTranslations(t)
	// 没有任何认证因子的账户：没有 2FA、Passkey 与口令
	userID := testsupport.SeedUser(t, "twofa-backup-save-setup", map[string]any{"password": ""})
	logs := testsupport.CaptureSysError(t)

	stop := testsupport.FailCreates(t, testsupport.TableOf(backupCodeTable))
	failed := callSetup2FA(t, userID, nil)
	stop()
	testsupport.AssertAPIFailure(t, failed, i18n.MsgTwoFABackupSaveFailed)
	logtest.AssertSysErrorContains(t, logs, "保存备用码失败")
	logtest.AssertSysErrorContains(t, logs, testsupport.FaultError.Error())

	testsupport.AssertAPISuccess(t, callSetup2FA(t, userID, nil))
}

// assertRegenerateBackupCodesReportsCauseWhenBackupCodesCannotBeSaved 重新生成备用码时新的备用码写不进库：回应「保存
// 恢复码失败」，系统错误日志记着这一步并带上数据库的原因；旧的备用码随这次写入一并回滚，保持可用。
func assertRegenerateBackupCodesReportsCauseWhenBackupCodesCannotBeSaved(t *testing.T) {
	t.Helper()

	testsupport.InitTranslations(t)
	userID := testsupport.SeedUser(t, "twofa-backup-save-regenerate", nil)
	seedBackupCode(t, userID)
	logs := testsupport.CaptureSysError(t)

	stop := testsupport.FailCreates(t, testsupport.TableOf(backupCodeTable))
	failed := testsupport.Call(t, twofacontroller.RegenerateBackupCodes, regenerateBackupCodes(userID, validTOTPCode(t)))
	stop()
	testsupport.AssertAPIFailure(t, failed, i18n.MsgTwoFABackupSaveFailed)
	logtest.AssertSysErrorContains(t, logs, "保存备用码失败")
	logtest.AssertSysErrorContains(t, logs, testsupport.FaultError.Error())
	assert.Equal(t, 1, countUnusedBackupCodes(t, userID), "新的备用码保存失败时旧的备用码保持可用")
}

// 发起 2FA 设置时备用码写不进库：回应保存恢复码失败，系统错误日志带着数据库的原因。
func TestSetup2FAReportsCauseWhenBackupCodesCannotBeSaved(t *testing.T) {
	openTwoFAFlowTestDB(t)
	assertSetup2FAReportsCauseWhenBackupCodesCannotBeSaved(t)
}

// 重新生成备用码时新的备用码写不进库：回应保存恢复码失败，系统错误日志带着数据库的原因，旧的备用码保持可用。
func TestRegenerateBackupCodesReportsCauseWhenBackupCodesCannotBeSaved(t *testing.T) {
	openTwoFATestDB(t)
	assertRegenerateBackupCodesReportsCauseWhenBackupCodesCannotBeSaved(t)
}
