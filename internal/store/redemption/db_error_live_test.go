package redemptionstore_test

import (
	"testing"

	"github.com/NookMux/NookMux/internal/httpapi/controller/testsupport"
	"github.com/NookMux/NookMux/internal/store/db/migrate"
)

// bootRedemptionErrorStore 清空当前库并走生产启动路径建表，日志库与主库同库。
func bootRedemptionErrorStore(t *testing.T) {
	t.Helper()

	testsupport.BootLive(t)
	if err := dbmigrate.InitDB(); err != nil {
		t.Fatalf("InitDB 失败: %v", err)
	}
	if err := dbmigrate.InitLogDB(); err != nil {
		t.Fatalf("InitLogDB 失败: %v", err)
	}
}

func TestLiveRedeemReportsLookupFailure(t *testing.T) {
	bootRedemptionErrorStore(t)
	assertRedeemReportsLookupFailure(t)
}

func TestLiveRedemptionListsReportQueryFailure(t *testing.T) {
	bootRedemptionErrorStore(t)
	assertRedemptionListsReportQueryFailure(t)
}
