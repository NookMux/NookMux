package channelcontroller_test

import (
	"testing"

	"github.com/NookMux/NookMux/internal/httpapi/controller/testsupport"
	dbmigrate "github.com/NookMux/NookMux/internal/store/db/migrate"
)

// bootChannelStoreErrorStore 清空当前库并走生产启动路径建表，日志库与主库同库。
func bootChannelStoreErrorStore(t *testing.T) {
	t.Helper()

	testsupport.BootLive(t)
	if err := dbmigrate.InitDB(); err != nil {
		t.Fatalf("InitDB 失败: %v", err)
	}
	if err := dbmigrate.InitLogDB(); err != nil {
		t.Fatalf("InitLogDB 失败: %v", err)
	}
}

func TestLiveMissingModelsListEnabledModelsWithoutMetadata(t *testing.T) {
	bootChannelStoreErrorStore(t)
	assertMissingModelsListEnabledModelsWithoutMetadata(t)
}

func TestLiveMissingModelsRequestStopsOnReadFailure(t *testing.T) {
	bootChannelStoreErrorStore(t)
	assertMissingModelsRequestStopsOnReadFailure(t)
}

func TestLiveChannelDeletionSucceedsWhenCacheRefreshFails(t *testing.T) {
	bootChannelStoreErrorStore(t)
	assertChannelDeletionSucceedsWhenCacheRefreshFails(t)
}

func TestLiveChannelSearchTagModeStopsOnTagReadFailure(t *testing.T) {
	bootChannelStoreErrorStore(t)
	assertChannelSearchTagModeStopsOnTagReadFailure(t)
}
