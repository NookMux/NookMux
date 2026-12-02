package customvoice

import (
	"testing"

	"github.com/NookMux/NookMux/internal/httpapi/controller/testsupport"
	dbmigrate "github.com/NookMux/NookMux/internal/store/db/migrate"
)

// bootCustomVoiceStore 清空当前库并走生产启动路径建表，日志库与主库同库。
func bootCustomVoiceStore(t *testing.T) {
	t.Helper()

	testsupport.BootLive(t)
	if err := dbmigrate.InitDB(); err != nil {
		t.Fatalf("InitDB 失败: %v", err)
	}
	if err := dbmigrate.InitLogDB(); err != nil {
		t.Fatalf("InitLogDB 失败: %v", err)
	}
}

// TestLiveCustomVoiceVoiceFailureIsReported 清空当前库并走生产启动路径建表，在真实数据库上复验
// 定制音色流程读写音色记录出错时的处理：试听查重、确认报价与确认定制查询音色记录出错，以及
// 确认定制更新音色记录出错。
func TestLiveCustomVoiceVoiceFailureIsReported(t *testing.T) {
	bootCustomVoiceStore(t)
	assertCustomVoiceVoiceReadFailureIsReported(t)
	assertCustomVoiceConfirmUpdateFailureIsReported(t)
}

// TestLiveCustomVoiceBillingFailureIsReported 清空当前库并走生产启动路径建表，在真实数据库上复验
// 定制音色流程其余读写数据库出错时的处理：扣费时查询与扣减余额出错，解析上游渠道时查询出错，
// 以及试听写入音色记录出错。
func TestLiveCustomVoiceBillingFailureIsReported(t *testing.T) {
	bootCustomVoiceStore(t)
	assertCustomVoiceChargeFailureIsReported(t)
	assertCustomVoiceChannelLookupFailureIsReported(t)
	assertCustomVoicePreviewSaveFailureIsReported(t)
}
