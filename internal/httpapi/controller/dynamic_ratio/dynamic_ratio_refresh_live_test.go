package dynamicratiocontroller_test

import (
	"testing"

	"github.com/NookMux/NookMux/internal/httpapi/controller/testsupport"
	dbmigrate "github.com/NookMux/NookMux/internal/store/db/migrate"
)

// TestLiveDynamicRatioChangeSurvivesRefreshFailure 清空当前库并走生产启动路径建表，在真实数据库上复验
// 规则的新增、修改、重排与删除落库之后刷新缓存出错时的处理。
func TestLiveDynamicRatioChangeSurvivesRefreshFailure(t *testing.T) {
	testsupport.BootLive(t)
	if err := dbmigrate.InitDB(); err != nil {
		t.Fatalf("InitDB 失败: %v", err)
	}
	if err := dbmigrate.InitLogDB(); err != nil {
		t.Fatalf("InitLogDB 失败: %v", err)
	}
	emptyDynamicRatioCache(t)
	assertDynamicRatioChangeSurvivesRefreshFailure(t)
}
