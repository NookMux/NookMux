package userstore_test

import (
	"testing"

	"github.com/NookMux/NookMux/internal/httpapi/controller/testsupport"
	dbmigrate "github.com/NookMux/NookMux/internal/store/db/migrate"
)

// bootInviteRewardStore 清空当前库并走生产启动路径建表，日志库与主库同库。
func bootInviteRewardStore(t *testing.T) {
	t.Helper()

	testsupport.BootLive(t)
	if err := dbmigrate.InitDB(); err != nil {
		t.Fatalf("InitDB 失败: %v", err)
	}
	if err := dbmigrate.InitLogDB(); err != nil {
		t.Fatalf("InitLogDB 失败: %v", err)
	}
}

// TestLiveUserRegistrationRewards 在真实数据库上覆盖 TestUserRegistrationRewards 的全部用例。一次建表，
// 各用例的用户名与主键互不重叠。
func TestLiveUserRegistrationRewards(t *testing.T) {
	bootInviteRewardStore(t)
	forEachRegistrationCase(t)
}
