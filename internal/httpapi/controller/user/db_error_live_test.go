package usercontroller_test

import (
	"testing"

	"github.com/NookMux/NookMux/internal/httpapi/controller/testsupport"
	dbmigrate "github.com/NookMux/NookMux/internal/store/db/migrate"
)

// bootUserDBErrorStore 清空当前库并走生产启动路径建表，日志库与主库同库。
func bootUserDBErrorStore(t *testing.T) {
	t.Helper()

	testsupport.BootLive(t)
	if err := dbmigrate.InitDB(); err != nil {
		t.Fatalf("InitDB 失败: %v", err)
	}
	if err := dbmigrate.InitLogDB(); err != nil {
		t.Fatalf("InitLogDB 失败: %v", err)
	}
}

func TestLiveEmailBindStopsOnOccupationCheckFailure(t *testing.T) {
	bootUserDBErrorStore(t)
	assertEmailBindStopsOnOccupationCheckFailure(t)
}

func TestLiveUpdateSelfStopsOnLoadFailure(t *testing.T) {
	bootUserDBErrorStore(t)
	assertUpdateSelfStopsOnLoadFailure(t)
}

func TestLiveDeleteSelfStopsOnReadFailure(t *testing.T) {
	bootUserDBErrorStore(t)
	assertDeleteSelfStopsOnReadFailure(t)
}

func TestLiveGenerateAccessTokenStopsOnConflictCheckFailure(t *testing.T) {
	bootUserDBErrorStore(t)
	assertGenerateAccessTokenStopsOnConflictCheckFailure(t)
}

func TestLiveManageUserStopsOnReadFailure(t *testing.T) {
	bootUserDBErrorStore(t)
	assertManageUserStopsOnReadFailure(t)
}

func TestLiveManageUserRejectsNonPositiveID(t *testing.T) {
	bootUserDBErrorStore(t)
	assertManageUserRejectsNonPositiveID(t)
}

func TestLiveRegisterStopsOnInviterLookupFailure(t *testing.T) {
	bootUserDBErrorStore(t)
	assertRegisterStopsOnInviterLookupFailure(t)
}

func TestLiveManageUserReportsMissingUser(t *testing.T) {
	bootUserDBErrorStore(t)
	assertManageUserReportsMissingUser(t)
}

func TestLiveRegisterWithoutInviter(t *testing.T) {
	bootUserDBErrorStore(t)
	assertRegisterWithoutInviter(t)
}
