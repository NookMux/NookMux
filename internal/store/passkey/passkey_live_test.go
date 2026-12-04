package passkeystore_test

import (
	"strings"
	"testing"

	dbstore "github.com/NookMux/NookMux/internal/store/db"
	dbmigrate "github.com/NookMux/NookMux/internal/store/db/migrate"
	passkeystore "github.com/NookMux/NookMux/internal/store/passkey"
	"github.com/NookMux/NookMux/internal/store/storetest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// bootPasskeyStore 清空当前库并走生产启动路径建表。
func bootPasskeyStore(t *testing.T) {
	t.Helper()

	storetest.Boot(t)
	storetest.RunAsMaster(t)
	if err := dbmigrate.InitDB(); err != nil {
		t.Fatalf("InitDB 失败: %v", err)
	}
}

// dropPasskeyTable 删除 passkey_credentials 表，此后对它的读取以数据库自己的错误失败；返回的函数按迁移建表的
// 方式把它建回来：对冻结的模型结构里这张表的模型执行 AutoMigrate，与对账迁移建表的那一步相同。
func dropPasskeyTable(t *testing.T) func() {
	t.Helper()

	require.NoError(t, dbstore.DB.Migrator().DropTable(&passkeystore.PasskeyCredential{}), "删除 passkey_credentials 表")
	return func() {
		require.NoError(t, dbmigrate.AutoMigrateFrozenTables(passkeyTable), "重建 passkey_credentials 表")
	}
}

// TestLivePasskeyLookupsSeparateMissingFromFailure 在当前库上读取 Passkey 凭据时「确实没有」
// 与「查询出错」返回不同的错误：表读不到时返回数据库自己的错误，不判定为未找到。
func TestLivePasskeyLookupsSeparateMissingFromFailure(t *testing.T) {
	bootPasskeyStore(t)
	assertPasskeyLookupsSeparateMissingFromFailure(t, dropPasskeyTable, func(t testing.TB, err error) {
		assert.Contains(t, strings.ToLower(err.Error()), passkeyTable, "查询出错应返回数据库自己的错误")
	})
}

// TestLivePasskeyListsSeparateEmptyFromFailure 在当前库上列出与计数 Passkey 凭据时「没有凭据」
// 与「查询出错」的结果不同：表读不到时返回数据库自己的错误。
func TestLivePasskeyListsSeparateEmptyFromFailure(t *testing.T) {
	bootPasskeyStore(t)
	assertPasskeyListsSeparateEmptyFromFailure(t, dropPasskeyTable, func(t testing.TB, err error) {
		assert.Contains(t, strings.ToLower(err.Error()), passkeyTable, "查询出错应返回数据库自己的错误")
	})
}
