package misccontroller_test

import (
	"testing"

	"github.com/NookMux/NookMux/internal/httpapi/controller/testsupport"
	dbmigrate "github.com/NookMux/NookMux/internal/store/db/migrate"
)

// bootMiscErrorStore 清空当前库并走生产启动路径建表，日志库与主库同库。
func bootMiscErrorStore(t *testing.T) {
	t.Helper()

	testsupport.BootLive(t)
	if err := dbmigrate.InitDB(); err != nil {
		t.Fatalf("InitDB 失败: %v", err)
	}
	if err := dbmigrate.InitLogDB(); err != nil {
		t.Fatalf("InitLogDB 失败: %v", err)
	}
}

func TestLiveEmailOccupationCheckFailureReturnsDatabaseError(t *testing.T) {
	bootMiscErrorStore(t)
	assertEmailOccupationCheckFailureReturnsDatabaseError(t)
}
