package modelcontroller_test

import (
	"testing"

	"github.com/NookMux/NookMux/internal/httpapi/controller/testsupport"
	dbmigrate "github.com/NookMux/NookMux/internal/store/db/migrate"
)

// bootModelDBErrorStore 清空当前库并走生产启动路径建表，日志库与主库同库。
func bootModelDBErrorStore(t *testing.T) {
	t.Helper()

	testsupport.BootLive(t)
	if err := dbmigrate.InitDB(); err != nil {
		t.Fatalf("InitDB 失败: %v", err)
	}
	if err := dbmigrate.InitLogDB(); err != nil {
		t.Fatalf("InitLogDB 失败: %v", err)
	}
}

func TestLiveModelMetaStopsOnReadFailure(t *testing.T) {
	bootModelDBErrorStore(t)
	assertModelMetaStopsOnReadFailure(t)
}

func TestLiveSyncOverwriteFailureIsReported(t *testing.T) {
	bootModelDBErrorStore(t)
	assertSyncOverwriteFailureIsReported(t)
}

func TestLiveSyncCreateStopsOnVendorLookupFailure(t *testing.T) {
	bootModelDBErrorStore(t)
	assertSyncCreateStopsOnVendorLookupFailure(t)
}

func TestLiveSyncCreateStopsOnExistingLookupFailure(t *testing.T) {
	bootModelDBErrorStore(t)
	assertSyncCreateStopsOnExistingLookupFailure(t)
}

func TestLiveSyncCreateLogsInsertFailure(t *testing.T) {
	bootModelDBErrorStore(t)
	assertSyncCreateLogsInsertFailure(t)
}

func TestLivePreviewStopsOnReadFailure(t *testing.T) {
	bootModelDBErrorStore(t)
	assertPreviewStopsOnReadFailure(t)
}

func TestLiveSyncOverwritePartialFailureIsReported(t *testing.T) {
	bootModelDBErrorStore(t)
	assertSyncOverwritePartialFailureIsReported(t)
}
