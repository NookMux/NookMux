package twofastore_test

import (
	"errors"
	"path/filepath"
	"testing"
	"time"

	dbstore "github.com/NookMux/NookMux/internal/store/db"
	"github.com/NookMux/NookMux/internal/store/dialect"
	twofastore "github.com/NookMux/NookMux/internal/store/twofa"
	"github.com/glebarez/sqlite"
	"github.com/pquerna/otp/totp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// twoFATable 是 2FA 设置表名，故障注入按它识别语句。
const twoFATable = "two_fas"

// twoFAStoreSecret 是用例里 2FA 设置的 TOTP 密钥，twoFAStoreBackupCode 是登记的备用码。存储层的用例
// 只读写 2FA 的两张表，不需要用户表里有对应的用户。
const (
	twoFAStoreSecret     = "JBSWY3DPEHPK3PXP"
	twoFAStoreBackupCode = "ABCD1234"
)

// injectedWriteFailure 是故障注入让 two_fas 表上的更新失败时返回的错误，injectedReadFailure 是复查
// 查询失败时返回的错误。
var (
	injectedWriteFailure = errors.New("test: two_fas 表上的更新被拒绝")
	injectedReadFailure  = errors.New("test: two_fas 表上的复查被拒绝")
)

// openTwoFAStoreTestDB 用临时文件上的 SQLite 库替换主库句柄并建出 two_fas、two_fa_backup_codes 表，
// 测试结束后关闭连接、复原句柄。
func openTwoFAStoreTestDB(t *testing.T) {
	t.Helper()

	previous := dbstore.DB
	handle, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "twofa.db")), &gorm.Config{})
	if err != nil {
		t.Fatalf("打开 SQLite 测试库失败: %v", err)
	}
	if err := handle.AutoMigrate(&twofastore.TwoFA{}, &twofastore.TwoFABackupCode{}); err != nil {
		t.Fatalf("建出 2FA 的两张表失败: %v", err)
	}
	dbstore.DB = dbstore.NewHandle(handle, dialect.SQLite)
	t.Cleanup(func() {
		if sqlDB, err := handle.DB(); err == nil {
			_ = sqlDB.Close()
		}
		dbstore.DB = previous
	})
}

// seedTwoFAStoreSettings 以 map 行为用户 userID 写入启用的 2FA 设置，返回读回的这条设置。
// 不用结构体 Create：GORM 会把结构体里带 default 标签的零值替换成默认值。
func seedTwoFAStoreSettings(t *testing.T, userID int) *twofastore.TwoFA {
	t.Helper()

	now := time.Now()
	err := dbstore.DB.Model(&twofastore.TwoFA{}).Create(map[string]any{
		"user_id":         userID,
		"secret":          twoFAStoreSecret,
		"is_enabled":      true,
		"failed_attempts": 0,
		"created_at":      now,
		"updated_at":      now,
	}).Error
	require.NoError(t, err, "写入 2FA 设置")
	return loadTwoFAStoreSettings(t, userID)
}

// seedTwoFAStore 为用户 userID 写入启用的 2FA 设置并登记一枚未使用的备用码，返回读回的 2FA 设置。
func seedTwoFAStore(t *testing.T, userID int) *twofastore.TwoFA {
	t.Helper()

	twoFA := seedTwoFAStoreSettings(t, userID)
	require.NoError(t, twofastore.CreateBackupCodes(userID, []string{twoFAStoreBackupCode}), "登记备用码")
	return twoFA
}

// loadTwoFAStoreSettings 读回用户 userID 的 2FA 设置，恰好一条。
func loadTwoFAStoreSettings(t *testing.T, userID int) *twofastore.TwoFA {
	t.Helper()

	var rows []twofastore.TwoFA
	require.NoError(t, dbstore.DB.Where(clause.Eq{Column: clause.Column{Name: "user_id"}, Value: userID}).Find(&rows).Error, "读回 2FA 设置")
	require.Len(t, rows, 1, "用户 %d 的 2FA 设置条数", userID)
	return &rows[0]
}

// countTwoFAStoreSettings 返回用户 userID 名下 2FA 设置的行数。
func countTwoFAStoreSettings(t *testing.T, userID int) int64 {
	t.Helper()

	var count int64
	require.NoError(t, dbstore.DB.Model(&twofastore.TwoFA{}).Where(clause.Eq{Column: clause.Column{Name: "user_id"}, Value: userID}).Count(&count).Error, "统计 2FA 设置")
	return count
}

// unusedTwoFAStoreBackupCodes 返回用户 userID 未被核销的备用码数量。
func unusedTwoFAStoreBackupCodes(t *testing.T, userID int) int {
	t.Helper()

	count, err := twofastore.GetUnusedBackupCodeCount(userID)
	require.NoError(t, err, "统计未使用的备用码")
	return count
}

// deleteTwoFAStoreSettings 删除用户 userID 的 2FA 设置（硬删除），备用码保留：另一个请求在读取这条
// 设置之后把 2FA 禁用了。
func deleteTwoFAStoreSettings(t *testing.T, userID int) {
	t.Helper()

	require.NoError(t, dbstore.DB.Unscoped().Where(clause.Eq{Column: clause.Column{Name: "user_id"}, Value: userID}).Delete(&twofastore.TwoFA{}).Error, "删除 2FA 设置")
}

// validTwoFAStoreTOTP 返回用例密钥当前有效的 TOTP 验证码。
func validTwoFAStoreTOTP(t *testing.T) string {
	t.Helper()

	code, err := totp.GenerateCode(twoFAStoreSecret, time.Now())
	require.NoError(t, err, "生成 TOTP 验证码")
	return code
}

// failTwoFAStoreUpdates 让 two_fas 表上的更新语句在执行前以 injectedWriteFailure 失败，返回的函数撤销注入。
func failTwoFAStoreUpdates(t *testing.T) (restore func()) {
	t.Helper()

	const callback = "twofa_test:fail_updates"
	updates := dbstore.DB.Callback().Update()
	require.NoError(t, updates.Before("gorm:update").Register(callback, func(tx *gorm.DB) {
		if tx.Statement.Table == twoFATable {
			_ = tx.AddError(injectedWriteFailure)
		}
	}))
	return func() { require.NoError(t, updates.Remove(callback)) }
}

// reportNoRowsUpdated 让 two_fas 表上的更新在执行完毕后把影响行数改报为 0，返回的函数撤销挂载。
// 用来复现「设置还在，连接却对新值与原值相同的更新报 0 行」：未带 clientFoundRows 的 MySQL 连接就是这样
// 回报的，写入是否生效只能靠按主键复查。
func reportNoRowsUpdated(t *testing.T) (restore func()) {
	t.Helper()

	const callback = "twofa_test:report_no_rows"
	updates := dbstore.DB.Callback().Update()
	require.NoError(t, updates.After("gorm:update").Register(callback, func(tx *gorm.DB) {
		if tx.Statement.Table == twoFATable {
			tx.RowsAffected = 0
		}
	}))
	return func() { require.NoError(t, updates.Remove(callback)) }
}

// failTwoFAStoreRechecks 让 two_fas 表上的 count 查询（更新没有命中任何行之后按主键的复查）在执行前以
// injectedReadFailure 失败，返回的函数撤销注入。
func failTwoFAStoreRechecks(t *testing.T) (restore func()) {
	t.Helper()

	const callback = "twofa_test:fail_rechecks"
	queries := dbstore.DB.Callback().Query()
	require.NoError(t, queries.Before("gorm:query").Register(callback, func(tx *gorm.DB) {
		if _, isCount := tx.Statement.Dest.(*int64); isCount && tx.Statement.Table == twoFATable {
			_ = tx.AddError(injectedReadFailure)
		}
	}))
	return func() { require.NoError(t, queries.Remove(callback)) }
}

// assertTwoFAWritesFollowTheStoredSettings 写入 2FA 设置的几种写入都跟着库里的那条设置走：启用、清零失败
// 次数与验证通过后的使用记录写进已有的行。这条设置在读取之后被删除时，这些写入返回包裹
// dbstore.ErrNotFound 的错误，不把已删除的设置重新插回来，本对象的状态也不变。新值与原值相同的重置不报错；
// 连接把更新报成 0 行而设置仍在时，各写入按主键复查后照常成功。
func assertTwoFAWritesFollowTheStoredSettings(t *testing.T) {
	t.Helper()

	const userID = 7
	twoFA := seedTwoFAStore(t, userID)

	t.Run("写进已有的行", func(t *testing.T) {
		require.NoError(t, twoFA.Enable(), "启用")
		stored := loadTwoFAStoreSettings(t, userID)
		assert.True(t, stored.IsEnabled, "启用应落库")

		valid, err := twoFA.ValidateTOTPAndUpdateUsage(validTwoFAStoreTOTP(t))
		require.NoError(t, err, "以正确的 TOTP 验证")
		assert.True(t, valid, "以正确的 TOTP 验证")
		stored = loadTwoFAStoreSettings(t, userID)
		assert.Zero(t, stored.FailedAttempts, "验证通过后失败次数清零")
		require.NotNil(t, stored.LastUsedAt, "验证通过后记下最后使用时间")
		assert.NotNil(t, twoFA.LastUsedAt, "验证通过后本对象记下最后使用时间")
	})

	t.Run("设置在读取之后被删除", func(t *testing.T) {
		deleteTwoFAStoreSettings(t, userID)
		// 成功的写入会把失败次数清零；写入不生效时本对象保持这个值
		twoFA.FailedAttempts = 3

		assert.ErrorIs(t, twoFA.Enable(), dbstore.ErrNotFound, "启用")
		assert.ErrorIs(t, twoFA.ResetFailedAttempts(), dbstore.ErrNotFound, "清零失败次数")
		valid, err := twoFA.ValidateTOTPAndUpdateUsage(validTwoFAStoreTOTP(t))
		require.ErrorIs(t, err, dbstore.ErrNotFound, "以正确的 TOTP 验证")
		assert.False(t, valid, "2FA 设置已删除时验证不应通过")

		assert.Zero(t, countTwoFAStoreSettings(t, userID), "已删除的 2FA 设置不应被重新插回来")
		assert.Equal(t, 3, twoFA.FailedAttempts, "写入不生效时本对象的失败次数不变")
	})

	// 设置本来就没有失败次数、也没有锁定：重置写的都是原值，不报错
	t.Run("值没有变化的重置", func(t *testing.T) {
		const userID = 73
		twoFA := seedTwoFAStoreSettings(t, userID)

		require.NoError(t, twoFA.ResetFailedAttempts(), "重置一条没有失败次数、也没有锁定的设置")
		assert.Zero(t, twoFA.FailedAttempts, "重置后本对象的失败次数")
		assert.Nil(t, twoFA.LockedUntil, "重置后本对象没有锁定截止时间")
		stored := loadTwoFAStoreSettings(t, userID)
		assert.Zero(t, stored.FailedAttempts, "重置后落库的失败次数")
		assert.Nil(t, stored.LockedUntil, "重置后落库的锁定截止时间")
	})

	t.Run("连接把更新报成 0 行而设置仍在", func(t *testing.T) {
		const userID = 74
		twoFA := seedTwoFAStore(t, userID)
		restore := reportNoRowsUpdated(t)
		defer restore()

		require.NoError(t, twoFA.ResetFailedAttempts(), "清零失败次数")
		require.NoError(t, twoFA.Enable(), "启用")
		valid, err := twoFA.ValidateTOTPAndUpdateUsage(validTwoFAStoreTOTP(t))
		require.NoError(t, err, "以正确的 TOTP 验证")
		assert.True(t, valid, "以正确的 TOTP 验证")
		valid, err = twoFA.ValidateBackupCodeAndUpdateUsage(twoFAStoreBackupCode)
		require.NoError(t, err, "以备用码验证")
		assert.True(t, valid, "以备用码验证")
		assert.Zero(t, unusedTwoFAStoreBackupCodes(t, userID), "以备用码验证通过后备用码被核销")
		require.NotNil(t, loadTwoFAStoreSettings(t, userID).LastUsedAt, "验证通过后记下最后使用时间")

		// 复查自己出错时返回那个数据库错误，不判定为未找到
		stop := failTwoFAStoreRechecks(t)
		err = twoFA.ResetFailedAttempts()
		stop()
		require.ErrorIs(t, err, injectedReadFailure, "按主键复查出错")

		// 设置真的不在时，复查同样得出已删除
		deleteTwoFAStoreSettings(t, userID)
		assert.ErrorIs(t, twoFA.ResetFailedAttempts(), dbstore.ErrNotFound, "设置已删除时清零失败次数")
	})
}

// assertBackupCodeRedemptionRollsBackWithTheUsageRecord 备用码核销与使用记录同成同败。failUsageWrite 让
// 使用记录这次写入失败并返回撤销函数：写入失败时返回错误，备用码保持未使用，撤销故障后同一枚备用码
// 照常通过并被核销。这条 2FA 设置在读取之后被删除时同样回滚，并返回 dbstore.ErrNotFound。
func assertBackupCodeRedemptionRollsBackWithTheUsageRecord(t *testing.T, failUsageWrite func(t *testing.T) (restore func())) {
	t.Helper()

	t.Run("使用记录写不进库", func(t *testing.T) {
		const userID = 71
		twoFA := seedTwoFAStore(t, userID)

		restore := failUsageWrite(t)
		valid, err := twoFA.ValidateBackupCodeAndUpdateUsage(twoFAStoreBackupCode)
		restore()
		require.Error(t, err, "使用记录写不进库时应返回错误")
		assert.False(t, errors.Is(err, dbstore.ErrNotFound), "写入失败的错误：%v", err)
		assert.False(t, valid)
		assert.Equal(t, 1, unusedTwoFAStoreBackupCodes(t, userID), "使用记录写不进库时备用码应保持未使用")
		assert.Nil(t, twoFA.LastUsedAt, "使用记录写不进库时本对象不记最后使用时间")

		// 故障排除后：表被重建过的库里设置行已不在，重新写入后同一枚备用码照常通过
		if countTwoFAStoreSettings(t, userID) == 0 {
			twoFA = seedTwoFAStoreSettings(t, userID)
		}
		valid, err = twoFA.ValidateBackupCodeAndUpdateUsage(twoFAStoreBackupCode)
		require.NoError(t, err, "故障排除后以备用码验证")
		assert.True(t, valid, "故障排除后以备用码验证")
		assert.Zero(t, unusedTwoFAStoreBackupCodes(t, userID), "通过后备用码被核销")
		require.NotNil(t, loadTwoFAStoreSettings(t, userID).LastUsedAt, "通过后记下最后使用时间")
	})

	t.Run("设置在读取之后被删除", func(t *testing.T) {
		const userID = 72
		twoFA := seedTwoFAStore(t, userID)
		deleteTwoFAStoreSettings(t, userID)

		valid, err := twoFA.ValidateBackupCodeAndUpdateUsage(twoFAStoreBackupCode)
		require.ErrorIs(t, err, dbstore.ErrNotFound, "2FA 设置已删除时以备用码验证")
		assert.False(t, valid)
		assert.Equal(t, 1, unusedTwoFAStoreBackupCodes(t, userID), "2FA 设置已删除时备用码应保持未使用")
		assert.Zero(t, countTwoFAStoreSettings(t, userID), "已删除的 2FA 设置不应被重新插回来")
	})
}

// TestTwoFAWritesFollowTheStoredSettings 存储层写入 2FA 设置只跟着库里的那条设置走：设置在读取之后被
// 删除时各写入返回包裹 dbstore.ErrNotFound 的错误，不把已删除的设置重新插回来；值没有变化的重置
// 不报错，连接把更新报成 0 行时按主键复查。
func TestTwoFAWritesFollowTheStoredSettings(t *testing.T) {
	openTwoFAStoreTestDB(t)
	assertTwoFAWritesFollowTheStoredSettings(t)
}

// TestBackupCodeRedemptionRollsBackWithTheUsageRecord 备用码核销与使用记录在同一个事务里：使用记录写不进库
// 或 2FA 设置已被删除时备用码保持未使用。
func TestBackupCodeRedemptionRollsBackWithTheUsageRecord(t *testing.T) {
	openTwoFAStoreTestDB(t)
	assertBackupCodeRedemptionRollsBackWithTheUsageRecord(t, failTwoFAStoreUpdates)
}
