package ticketcontroller_test

import (
	"testing"

	"github.com/NookMux/NookMux/internal/httpapi/controller/testsupport"
	dbmigrate "github.com/NookMux/NookMux/internal/store/db/migrate"
)

// TestLiveTicketFlowResponses 清空当前库并走生产启动路径建表，日志库与主库同库，
// 在真实数据库上复验工单的回复、关闭与改状态的回应与写入。
func TestLiveTicketFlowResponses(t *testing.T) {
	testsupport.BootLive(t)
	if err := dbmigrate.InitDB(); err != nil {
		t.Fatalf("InitDB 失败: %v", err)
	}
	if err := dbmigrate.InitLogDB(); err != nil {
		t.Fatalf("InitLogDB 失败: %v", err)
	}
	assertTicketFlowResponses(t)
}
