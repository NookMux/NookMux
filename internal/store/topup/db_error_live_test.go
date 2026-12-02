package topupstore_test

import (
	"testing"

	"github.com/NookMux/NookMux/internal/httpapi/controller/testsupport"
	"github.com/NookMux/NookMux/internal/store/db/migrate"
)

// bootTopUpErrorStore 清空当前库、走生产启动路径建表（日志库与主库同库），并固定入账
// 换算与缓存开关。
func bootTopUpErrorStore(t *testing.T) {
	t.Helper()

	testsupport.BootLive(t)
	if err := dbmigrate.InitDB(); err != nil {
		t.Fatalf("InitDB 失败: %v", err)
	}
	if err := dbmigrate.InitLogDB(); err != nil {
		t.Fatalf("InitLogDB 失败: %v", err)
	}
	fixTopUpErrorSettings(t)
}

func TestLiveTopUpCompletionStopsOnOrderLoadFailure(t *testing.T) {
	bootTopUpErrorStore(t)
	assertTopUpCompletionStopsOnOrderLoadFailure(t)
}

func TestLiveTopUpByIdReportsQueryFailure(t *testing.T) {
	bootTopUpErrorStore(t)
	assertTopUpByIdReportsQueryFailure(t)
}

func TestLiveTopUpListsReportQueryFailure(t *testing.T) {
	bootTopUpErrorStore(t)
	assertTopUpListsReportQueryFailure(t)
}
