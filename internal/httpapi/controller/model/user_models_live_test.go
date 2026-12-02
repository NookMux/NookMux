package modelcontroller_test

import (
	"testing"

	"github.com/NookMux/NookMux/internal/httpapi/controller/testsupport"
	dbmigrate "github.com/NookMux/NookMux/internal/store/db/migrate"
)

// TestLiveUserModelsRequestStopsOnReadFailure 清空当前库并走生产启动路径建表，在真实数据库上复验
// 读取渠道能力失败时用户的模型清单接口以数据库错误结束。
func TestLiveUserModelsRequestStopsOnReadFailure(t *testing.T) {
	testsupport.BootLive(t)
	if err := dbmigrate.InitDB(); err != nil {
		t.Fatalf("InitDB 失败: %v", err)
	}
	assertUserModelsRequestStopsOnReadFailure(t)
}
