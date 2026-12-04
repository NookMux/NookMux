package twofastore_test

import (
	"testing"

	dbstore "github.com/NookMux/NookMux/internal/store/db"
	dbmigrate "github.com/NookMux/NookMux/internal/store/db/migrate"
	"github.com/NookMux/NookMux/internal/store/storetest"
	twofastore "github.com/NookMux/NookMux/internal/store/twofa"
	"github.com/stretchr/testify/require"
)

// bootTwoFAStore 清空当前库并走生产启动路径建表。
func bootTwoFAStore(t *testing.T) {
	t.Helper()

	storetest.Boot(t)
	storetest.RunAsMaster(t)
	if err := dbmigrate.InitDB(); err != nil {
		t.Fatalf("InitDB 失败: %v", err)
	}
}

// dropTwoFASettingsTable 删除 two_fas 表，此后对它的更新以数据库自己的错误失败；返回的函数按迁移建表的
// 方式把它建回来：对冻结的模型结构里这张表的模型执行 AutoMigrate，与对账迁移建表的那一步相同。
func dropTwoFASettingsTable(t *testing.T) (restore func()) {
	t.Helper()

	require.NoError(t, dbstore.DB.Migrator().DropTable(&twofastore.TwoFA{}), "删除 two_fas 表")
	return func() {
		require.NoError(t, dbmigrate.AutoMigrateFrozenTables("two_fas"), "重建 two_fas 表")
	}
}

// TestLiveTwoFAWritesFollowTheStoredSettings 在当前库上存储层写入 2FA 设置只跟着库里的那条设置走：设置在
// 读取之后被删除时各写入返回包裹 dbstore.ErrNotFound 的错误，不把已删除的设置重新插回来；连接把更新报成
// 0 行而设置仍在时，各写入按主键复查后照常成功。
func TestLiveTwoFAWritesFollowTheStoredSettings(t *testing.T) {
	bootTwoFAStore(t)
	assertTwoFAWritesFollowTheStoredSettings(t)
}

// TestLiveBackupCodeRedemptionRollsBackWithTheUsageRecord 在当前库上备用码核销与使用记录在同一个事务里：
// 使用记录写入被数据库拒绝或 2FA 设置已被删除时，备用码保持未使用。
func TestLiveBackupCodeRedemptionRollsBackWithTheUsageRecord(t *testing.T) {
	bootTwoFAStore(t)
	assertBackupCodeRedemptionRollsBackWithTheUsageRecord(t, dropTwoFASettingsTable)
}

// TestLiveTwoFAWritesFollowTheEnclosingTransaction 在当前库上存储层在事务内禁用 2FA、替换备用码只跟着外层事务
// 生效：外层事务回滚时两步都不生效，提交时才生效。
func TestLiveTwoFAWritesFollowTheEnclosingTransaction(t *testing.T) {
	bootTwoFAStore(t)
	assertTwoFAWritesFollowTheEnclosingTransaction(t)
}
