package twofastore_test

import (
	"errors"
	"testing"

	dbstore "github.com/NookMux/NookMux/internal/store/db"
	twofastore "github.com/NookMux/NookMux/internal/store/twofa"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// assertTwoFAWritesFollowTheEnclosingTransaction 存储层在事务内禁用 2FA、替换备用码时只跟着外层事务生效：外层
// 事务回滚，两步都不生效，2FA 保持启用，原有的备用码保持未使用；外层事务提交，两步才生效。用户没有 2FA 设置
// 时，事务内禁用返回 ErrTwoFANotEnabled。
func assertTwoFAWritesFollowTheEnclosingTransaction(t *testing.T) {
	t.Helper()

	const (
		userID           = 1
		userWithoutTwoFA = 2
		newBackupCode    = "ZZZZ9999"
	)
	abort := errors.New("test: 外层事务中止")
	seedTwoFAStore(t, userID)

	// 回滚：禁用 2FA 与替换备用码都不生效
	err := dbstore.DB.Transaction(func(tx *dbstore.Handle) error {
		if err := twofastore.CreateBackupCodesTx(tx, userID, []string{newBackupCode}); err != nil {
			return err
		}
		if err := twofastore.DisableTwoFATx(tx, userID); err != nil {
			return err
		}
		return abort
	})
	require.ErrorIs(t, err, abort, "外层事务中止")
	assert.Equal(t, int64(1), countTwoFAStoreSettings(t, userID), "回滚后 2FA 设置仍在")
	assert.True(t, loadTwoFAStoreSettings(t, userID).IsEnabled, "回滚后 2FA 保持启用")
	assert.Equal(t, 1, unusedTwoFAStoreBackupCodes(t, userID), "回滚后原有的备用码保持未使用")

	// 回滚：替换备用码不生效，原有的备用码保持未使用
	err = dbstore.DB.Transaction(func(tx *dbstore.Handle) error {
		if err := twofastore.CreateBackupCodesTx(tx, userID, []string{newBackupCode}); err != nil {
			return err
		}
		return abort
	})
	require.ErrorIs(t, err, abort, "外层事务中止")
	assert.Equal(t, 1, unusedTwoFAStoreBackupCodes(t, userID), "回滚后原有的备用码保持未使用")

	// 提交：替换备用码生效，原有的备用码被新的一批替换
	require.NoError(t, dbstore.DB.Transaction(func(tx *dbstore.Handle) error {
		return twofastore.CreateBackupCodesTx(tx, userID, []string{newBackupCode})
	}), "提交替换备用码的事务")
	assert.Equal(t, 1, unusedTwoFAStoreBackupCodes(t, userID), "提交后未使用的备用码是新登记的那一枚")
	verified, err := loadTwoFAStoreSettings(t, userID).ValidateBackupCodeAndUpdateUsage(newBackupCode)
	require.NoError(t, err, "用新登记的备用码验证")
	assert.True(t, verified, "提交后新登记的备用码可用")

	// 提交：禁用 2FA 生效，设置与备用码一并删除
	require.NoError(t, dbstore.DB.Transaction(func(tx *dbstore.Handle) error {
		return twofastore.DisableTwoFATx(tx, userID)
	}), "提交禁用 2FA 的事务")
	assert.Zero(t, countTwoFAStoreSettings(t, userID), "提交后 2FA 设置已删除")
	assert.Equal(t, 0, unusedTwoFAStoreBackupCodes(t, userID), "提交后备用码已删除")

	// 用户没有 2FA 设置时返回 ErrTwoFANotEnabled
	err = dbstore.DB.Transaction(func(tx *dbstore.Handle) error {
		return twofastore.DisableTwoFATx(tx, userWithoutTwoFA)
	})
	assert.ErrorIs(t, err, twofastore.ErrTwoFANotEnabled, "没有 2FA 设置的用户")
}

// 存储层在事务内禁用 2FA、替换备用码只跟着外层事务生效。
func TestTwoFAWritesFollowTheEnclosingTransaction(t *testing.T) {
	openTwoFAStoreTestDB(t)
	assertTwoFAWritesFollowTheEnclosingTransaction(t)
}
