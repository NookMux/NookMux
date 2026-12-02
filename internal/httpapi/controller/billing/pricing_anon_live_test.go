package billingcontroller

import (
	"testing"

	"github.com/NookMux/NookMux/internal/httpapi/controller/testsupport"
	dbmigrate "github.com/NookMux/NookMux/internal/store/db/migrate"
)

// bootPricingAnonStore 清空当前库并走生产启动路径建表，日志库与主库同库。
func bootPricingAnonStore(t *testing.T) {
	t.Helper()

	testsupport.BootLive(t)
	if err := dbmigrate.InitDB(); err != nil {
		t.Fatalf("InitDB 失败: %v", err)
	}
	if err := dbmigrate.InitLogDB(); err != nil {
		t.Fatalf("InitLogDB 失败: %v", err)
	}
}

// TestLiveGetPricingAnonymousStripsEnableGroups 清空当前库并走生产启动路径建表，在真实数据库上
// 复验定价接口对匿名请求隐去 enable_groups、对已登录的请求保留。
func TestLiveGetPricingAnonymousStripsEnableGroups(t *testing.T) {
	bootPricingAnonStore(t)
	assertPricingHidesEnableGroupsFromAnonymous(t)
}
