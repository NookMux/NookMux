package twofacontroller_test

import (
	"testing"

	"github.com/NookMux/NookMux/internal/httpapi/controller/testsupport"
	dbmigrate "github.com/NookMux/NookMux/internal/store/db/migrate"
)

// bootTwoFAStore 清空当前库并走生产启动路径建表，日志库与主库同库。
func bootTwoFAStore(t *testing.T) {
	t.Helper()

	testsupport.BootLive(t)
	if err := dbmigrate.InitDB(); err != nil {
		t.Fatalf("InitDB 失败: %v", err)
	}
	if err := dbmigrate.InitLogDB(); err != nil {
		t.Fatalf("InitLogDB 失败: %v", err)
	}
}

func TestLiveVerify2FALoginReportsLockedAccount(t *testing.T) {
	bootTwoFAStore(t)
	assertVerify2FALoginReportsLockedAccount(t)
}

func TestLiveDisable2FAReportsLockedAccount(t *testing.T) {
	bootTwoFAStore(t)
	assertDisable2FAReportsLockedAccount(t)
}

func TestLiveRegenerateBackupCodesReportsLockedAccount(t *testing.T) {
	bootTwoFAStore(t)
	assertRegenerateBackupCodesReportsLockedAccount(t)
}

func TestLiveLockedAccountIgnoresMalformedCodes(t *testing.T) {
	bootTwoFAStore(t)
	assertLockedAccountIgnoresMalformedCodes(t)
}
