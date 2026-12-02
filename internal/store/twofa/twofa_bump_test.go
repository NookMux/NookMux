package twofastore_test

import (
	"errors"
	"testing"

	"github.com/NookMux/NookMux/internal/httpapi/controller/testsupport"
	twofastore "github.com/NookMux/NookMux/internal/store/twofa"
	userstore "github.com/NookMux/NookMux/internal/store/user"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// twoFABumpFailure 是禁用 2FA 的入口在凭证版本号写不进库时放进错误里的说明文字。
const twoFABumpFailure = "test: 凭证版本号写不进库"

// assertTwoFAWritesBumpAuthVersion 替换备用码、禁用 2FA 时凭证版本号随同递增；凭证版本号写不进库则两步都不
// 生效，2FA 保持启用、原有的备用码保持未使用。failBump 让凭证版本号的更新失败，failBackupCodeWrite 让备用码
// 记录的写入失败，assertFailure 断言这时返回的错误。
func assertTwoFAWritesBumpAuthVersion(t *testing.T, failBump func(t *testing.T) (stop func()), failBackupCodeWrite func(t *testing.T) (stop func()), assertFailure func(t testing.TB, err error)) {
	t.Helper()

	const (
		replacementCode = "ZZZZ9999"
		unsavedCode     = "YYYY8888"
	)
	userID := testsupport.SeedUser(t, "twofa-bump", nil)
	seedTwoFAStore(t, userID)
	authVersion := func() int { return testsupport.LoadAuthVersion(t, userID) }

	t.Run("替换备用码并让既有会话失效", func(t *testing.T) {
		require.NoError(t, twofastore.CreateBackupCodesAndBumpAuthVersion(userID, []string{replacementCode}), "替换备用码")

		assert.Equal(t, 2, authVersion(), "凭证版本号递增")
		assert.Equal(t, 1, unusedTwoFAStoreBackupCodes(t, userID), "未使用的备用码是新登记的那一枚")
		verified, err := loadTwoFAStoreSettings(t, userID).ValidateBackupCodeAndUpdateUsage(replacementCode)
		require.NoError(t, err, "用新登记的备用码验证")
		assert.True(t, verified, "新登记的备用码可用")
	})

	t.Run("备用码写不进库", func(t *testing.T) {
		require.NoError(t, twofastore.CreateBackupCodes(userID, []string{twoFAStoreBackupCode}), "重新登记备用码")
		stop := failBackupCodeWrite(t)
		defer stop()

		err := twofastore.CreateBackupCodesAndBumpAuthVersion(userID, []string{unsavedCode})
		assert.ErrorIs(t, err, twofastore.ErrBackupCodesSaveFailed, "备用码写不进库")
		assertFailure(t, err)
		assert.Equal(t, 2, authVersion(), "凭证版本号不变")
		assert.Equal(t, 1, unusedTwoFAStoreBackupCodes(t, userID), "原有的备用码保持未使用")
	})

	t.Run("凭证版本号写不进库时备用码不替换", func(t *testing.T) {
		stop := failBump(t)
		defer stop()

		err := twofastore.CreateBackupCodesAndBumpAuthVersion(userID, []string{unsavedCode})
		assert.False(t, errors.Is(err, twofastore.ErrBackupCodesSaveFailed), "备用码写得进库")
		assertFailure(t, err)
		assert.Equal(t, 2, authVersion(), "凭证版本号不变")
		assert.Equal(t, 1, unusedTwoFAStoreBackupCodes(t, userID), "原有的备用码保持未使用")
	})

	t.Run("禁用 2FA 并让既有会话失效", func(t *testing.T) {
		require.NoError(t, twofastore.DisableTwoFAAndBumpAuthVersion(userID, twoFABumpFailure), "禁用 2FA")

		assert.Zero(t, countTwoFAStoreSettings(t, userID), "2FA 设置已删除")
		assert.Equal(t, 0, unusedTwoFAStoreBackupCodes(t, userID), "备用码已删除")
		assert.Equal(t, 3, authVersion(), "凭证版本号递增")
	})

	t.Run("凭证版本号写不进库时 2FA 保持启用", func(t *testing.T) {
		seedTwoFAStore(t, userID)
		stop := failBump(t)
		defer stop()

		err := twofastore.DisableTwoFAAndBumpAuthVersion(userID, twoFABumpFailure)
		require.Error(t, err, "禁用 2FA")
		assert.Contains(t, err.Error(), twoFABumpFailure, "错误里说明凭证版本号写不进库")
		assertFailure(t, err)
		assert.Equal(t, int64(1), countTwoFAStoreSettings(t, userID), "2FA 设置仍在")
		assert.True(t, loadTwoFAStoreSettings(t, userID).IsEnabled, "2FA 保持启用")
		assert.Equal(t, 1, unusedTwoFAStoreBackupCodes(t, userID), "备用码保持未使用")
		assert.Equal(t, 3, authVersion(), "凭证版本号不变")
	})

	t.Run("没有 2FA 设置的用户", func(t *testing.T) {
		other := testsupport.SeedUser(t, "twofa-bump-none", nil)
		err := twofastore.DisableTwoFAAndBumpAuthVersion(other, twoFABumpFailure)
		assert.ErrorIs(t, err, twofastore.ErrTwoFANotEnabled, "没有 2FA 设置的用户")
		assert.Equal(t, 1, testsupport.LoadAuthVersion(t, other), "凭证版本号不变")
	})
}

// failTwoFABump 让凭证版本号的更新以注入的错误失败。
func failTwoFABump(t *testing.T) (stop func()) {
	t.Helper()

	return testsupport.FailAuthVersionBump(t)
}

// failTwoFABackupCodeWrite 让 two_fa_backup_codes 表上清掉原有备用码的那一步以注入的错误失败。
func failTwoFABackupCodeWrite(t *testing.T) (stop func()) {
	t.Helper()

	return testsupport.FailDeletes(t, testsupport.TableOf("two_fa_backup_codes"))
}

// TestTwoFAWritesBumpAuthVersion 替换备用码、禁用 2FA 时凭证版本号随同递增，凭证版本号写不进库则两步都不生效。
func TestTwoFAWritesBumpAuthVersion(t *testing.T) {
	testsupport.OpenTestDB(t, &userstore.User{}, &twofastore.TwoFA{}, &twofastore.TwoFABackupCode{})
	assertTwoFAWritesBumpAuthVersion(t, failTwoFABump, failTwoFABackupCodeWrite, func(t testing.TB, err error) {
		assert.ErrorIs(t, err, testsupport.FaultError, "写不进库应带着注入的数据库错误")
	})
}
