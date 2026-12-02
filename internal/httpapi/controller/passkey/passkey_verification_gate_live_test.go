package passkeycontroller_test

import (
	"testing"

	"github.com/NookMux/NookMux/internal/httpapi/controller/testsupport"
	dbmigrate "github.com/NookMux/NookMux/internal/store/db/migrate"
)

// bootPasskeyControllerStore 清空当前库并走生产启动路径建表，日志库与主库同库。
func bootPasskeyControllerStore(t *testing.T) {
	t.Helper()

	testsupport.BootLive(t)
	if err := dbmigrate.InitDB(); err != nil {
		t.Fatalf("InitDB 失败: %v", err)
	}
	if err := dbmigrate.InitLogDB(); err != nil {
		t.Fatalf("InitLogDB 失败: %v", err)
	}
}

func TestLivePasskeyRegisterBeginDoesNotSkipVerificationWhenPasskeyLookupFails(t *testing.T) {
	bootPasskeyControllerStore(t)
	assertPasskeyRegisterBeginDoesNotSkipVerificationWhenPasskeyLookupFails(t)
}

func TestLivePasskeyRegisterFinishDoesNotSkipVerificationWhenPasskeyLookupFails(t *testing.T) {
	bootPasskeyControllerStore(t)
	assertPasskeyRegisterFinishDoesNotSkipVerificationWhenPasskeyLookupFails(t)
}

func TestLivePasskeyLoginFinishReportsDatabaseErrorWhenCredentialLookupFails(t *testing.T) {
	bootPasskeyControllerStore(t)
	assertPasskeyLoginFinishReportsDatabaseErrorWhenCredentialLookupFails(t)
}

func TestLivePasskeyVerifyUsesTheCredentialListReadByTheController(t *testing.T) {
	bootPasskeyControllerStore(t)
	assertPasskeyVerifyUsesTheCredentialListReadByTheController(t)
}
