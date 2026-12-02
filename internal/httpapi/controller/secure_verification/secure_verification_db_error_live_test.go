package secureverificationcontroller_test

import (
	"testing"

	"github.com/NookMux/NookMux/internal/httpapi/controller/testsupport"
	dbmigrate "github.com/NookMux/NookMux/internal/store/db/migrate"
)

// bootUniversalVerifyStore 清空当前库并走生产启动路径建表，日志库与主库同库。
func bootUniversalVerifyStore(t *testing.T) {
	t.Helper()

	testsupport.BootLive(t)
	if err := dbmigrate.InitDB(); err != nil {
		t.Fatalf("InitDB 失败: %v", err)
	}
	if err := dbmigrate.InitLogDB(); err != nil {
		t.Fatalf("InitLogDB 失败: %v", err)
	}
}

func TestLiveUniversalVerifyReturnsDatabaseErrorWhenTwoFALookupFails(t *testing.T) {
	bootUniversalVerifyStore(t)
	assertUniversalVerifyReturnsDatabaseErrorWhenTwoFALookupFails(t)
}

func TestLiveUniversalVerifyReportsLockedAccount(t *testing.T) {
	bootUniversalVerifyStore(t)
	assertUniversalVerifyReportsLockedAccount(t)
}

func TestLiveLockedAccountIgnoresMalformedCodes(t *testing.T) {
	bootUniversalVerifyStore(t)
	assertLockedAccountIgnoresMalformedCodes(t)
}
