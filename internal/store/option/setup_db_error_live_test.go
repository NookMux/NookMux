package optionstore_test

import (
	"testing"

	"github.com/NookMux/NookMux/internal/httpapi/controller/testsupport"
	dbmigrate "github.com/NookMux/NookMux/internal/store/db/migrate"
)

// bootSetupCheckStore 清空当前库并走生产启动路径建表。
func bootSetupCheckStore(t *testing.T) {
	t.Helper()

	testsupport.BootLive(t)
	if err := dbmigrate.InitDB(); err != nil {
		t.Fatalf("InitDB 失败: %v", err)
	}
}

// TestLiveCheckSetup 在真实数据库上覆盖 TestCheckSetup 的全部用例，一次建表。第一个用例需要
// 既无 setup 记录也无超级管理员的空库，排在最前；其余用例开始时先清掉 setup 记录。
func TestLiveCheckSetup(t *testing.T) {
	bootSetupCheckStore(t)
	for _, tc := range checkSetupCases {
		t.Run(tc.name, tc.assert)
	}
}
