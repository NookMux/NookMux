package accountstore_test

import (
	"testing"

	"github.com/NookMux/NookMux/internal/httpapi/controller/testsupport"
	dbmigrate "github.com/NookMux/NookMux/internal/store/db/migrate"
	"github.com/NookMux/NookMux/internal/store/storetest"
	"github.com/stretchr/testify/assert"
)

// TestLiveHardDeleteUserWithCredentials 在当前库上删除用户时连同它名下的令牌、Passkey 凭据与两步验证记录一并删除，
// 任一步失败整体回滚。
func TestLiveHardDeleteUserWithCredentials(t *testing.T) {
	bootAccountStore(t)
	assertHardDeleteUserWithCredentials(t, failTwoFADelete, func(t testing.TB, err error) {
		assert.ErrorIs(t, err, testsupport.FaultError, "删除失败应带着注入的数据库错误")
	})
}

// bootAccountStore 清空当前库并走生产启动路径建表。
func bootAccountStore(t *testing.T) {
	t.Helper()

	storetest.Boot(t)
	storetest.RunAsMaster(t)
	if err := dbmigrate.InitDB(); err != nil {
		t.Fatalf("InitDB 失败: %v", err)
	}
}
