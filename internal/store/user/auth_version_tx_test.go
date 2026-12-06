package userstore_test

import (
	"errors"
	"fmt"
	"testing"

	"github.com/NookMux/NookMux/internal/httpapi/controller/testsupport"
	"github.com/NookMux/NookMux/internal/infra/security"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	userstore "github.com/NookMux/NookMux/internal/store/user"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// authVersionColumnWrite 判定一条语句是否为写入 users 表凭证版本号的更新。
func authVersionColumnWrite(tx *gorm.DB) bool {
	if tx.Statement.Table != "users" {
		return false
	}
	values, ok := tx.Statement.Dest.(map[string]interface{})
	if !ok {
		return false
	}
	_, ok = values["auth_version"]
	return ok
}

// credentialWrite 判定一条语句是否为写入 users 表的登录凭证：除去写入凭证版本号的更新，其余写入
// 用户行的更新都算，软删除发出的更新也在其中。
func credentialWrite(tx *gorm.DB) bool {
	return tx.Statement.Table == "users" && !authVersionColumnWrite(tx)
}

// loadAuthVersionIncludingDeleted 返回用户 userID 的凭证版本号，已软删除的用户同样读得到。
func loadAuthVersionIncludingDeleted(t *testing.T, userID int) int {
	t.Helper()

	var versions []int
	require.NoError(t, dbstore.DB.Unscoped().Model(&userstore.User{}).Where(clause.Eq{Column: clause.Column{Name: "id"}, Value: userID}).Pluck("auth_version", &versions).Error,
		"读回用户 %d 的凭证版本号", userID)
	require.Len(t, versions, 1, "用户 %d 的凭证版本号条数", userID)
	return versions[0]
}

// assertStoredPassword 断言用户 userID 的口令与 password 相符。
func assertStoredPassword(t *testing.T, userID int, password string) {
	t.Helper()

	user, found := testsupport.LoadUser(t, userID)
	require.True(t, found, "用户 %d 应仍是未软删除的用户", userID)
	assert.True(t, security.ValidatePasswordAndHash(password, user.Password), "用户 %d 的口令应与 %q 相符", userID, password)
}

// assertCredentialChangeKeptOriginal 断言一次没有生效的凭证变更之后用户 userID 仍是未软删除的启用用户，
// 口令仍是 password，凭证版本号仍是 1。
func assertCredentialChangeKeptOriginal(t *testing.T, userID int, password string) {
	t.Helper()

	assertStoredPassword(t, userID, password)
	assert.Equal(t, 1, loadAuthVersionIncludingDeleted(t, userID), "凭证变更没有生效时凭证版本号不变")
}

// txCredentialChange 是一种在事务内变更用户登录凭证的写入。
type txCredentialChange struct {
	name string
	// change 在 tx 内以用户名 username、新口令 newPassword 写入新的登录凭证并递增凭证版本号。
	change func(tx *dbstore.Handle, userID int, username, newPassword string) error
	// deletesUser 表示这次变更软删除用户。
	deletesUser bool
}

// txCredentialChanges 列出事务内变更登录凭证的几种写入：管理员重置口令、用户修改自己的口令、
// 管理员删除用户。
var txCredentialChanges = []txCredentialChange{
	{
		name: "管理员重置口令",
		change: func(tx *dbstore.Handle, userID int, username, newPassword string) error {
			user := &userstore.User{Id: userID, Username: username, Password: newPassword, DisplayName: "重置后的显示名", Group: "default"}
			if err := user.EditTx(tx, true); err != nil {
				return err
			}
			return userstore.BumpAuthVersionTx(tx, userID)
		},
	},
	{
		name: "用户修改自己的口令",
		change: func(tx *dbstore.Handle, userID int, username, newPassword string) error {
			user := &userstore.User{Id: userID, Username: username, Password: newPassword, DisplayName: "修改后的显示名"}
			if err := user.UpdateTx(tx, true); err != nil {
				return err
			}
			return userstore.BumpAuthVersionTx(tx, userID)
		},
	},
	{
		name:        "管理员删除用户",
		deletesUser: true,
		change: func(tx *dbstore.Handle, userID int, _, _ string) error {
			if err := userstore.BumpAuthVersionTx(tx, userID); err != nil {
				return err
			}
			return userstore.SoftDeleteUserByIdTx(tx, userID)
		},
	},
}

// assertCredentialChangeAndAuthVersionShareTheTransaction 事务内变更登录凭证的几种写入只跟着外层事务生效：
// 外层事务回滚、凭证写不进库或凭证版本号递增写不进库时，两步都不生效，用户保持原状；外层事务提交时
// 两步才生效，凭证版本号同时加一。
func assertCredentialChangeAndAuthVersionShareTheTransaction(t *testing.T) {
	t.Helper()

	const (
		originalPassword = "original-password"
		newPassword      = "new-password-123"
	)
	hash, err := security.Password2Hash(originalPassword)
	require.NoError(t, err, "生成原口令的哈希")
	abort := errors.New("test: 外层事务中止")

	for i, change := range txCredentialChanges {
		t.Run(change.name, func(t *testing.T) {
			username := fmt.Sprintf("auth-version-tx-%d", i)
			userID := testsupport.SeedUser(t, username, map[string]any{"password": hash})
			run := func() error {
				return dbstore.DB.Transaction(func(tx *dbstore.Handle) error {
					return change.change(tx, userID, username, newPassword)
				})
			}
			assertKeptOriginal := func(cause string) {
				t.Helper()

				if _, found := testsupport.LoadUser(t, userID); !found {
					t.Errorf("%s：用户 %d 不应被软删除", cause, userID)
				}
				assertCredentialChangeKeptOriginal(t, userID, originalPassword)
			}

			// 外层事务回滚：两步都不生效
			rollbackErr := dbstore.DB.Transaction(func(tx *dbstore.Handle) error {
				if err := change.change(tx, userID, username, newPassword); err != nil {
					return err
				}
				return abort
			})
			require.ErrorIs(t, rollbackErr, abort, "外层事务中止")
			assertKeptOriginal("外层事务回滚")

			// 凭证版本号递增写不进库：事务以注入的错误结束
			stop := testsupport.FailUpdates(t, authVersionColumnWrite)
			bumpErr := run()
			stop()
			require.ErrorIs(t, bumpErr, testsupport.FaultError, "凭证版本号递增写不进库")
			assertKeptOriginal("凭证版本号递增写不进库")

			// 凭证写不进库：事务以注入的错误结束。软删除经删除回调发出，故障注入挂在删除语句上。
			if change.deletesUser {
				stop = testsupport.FailDeletes(t, testsupport.TableOf("users"))
			} else {
				stop = testsupport.FailUpdates(t, credentialWrite)
			}
			writeErr := run()
			stop()
			require.ErrorIs(t, writeErr, testsupport.FaultError, "凭证写不进库")
			assertKeptOriginal("凭证写不进库")

			// 没有故障：两步都生效
			require.NoError(t, run(), "提交变更凭证的事务")
			if change.deletesUser {
				if _, found := testsupport.LoadUser(t, userID); found {
					t.Errorf("提交后用户 %d 应已被软删除", userID)
				}
			} else {
				assertStoredPassword(t, userID, newPassword)
			}
			assert.Equal(t, 2, loadAuthVersionIncludingDeleted(t, userID), "提交后凭证版本号加一")
		})
	}
}

// assertBumpAuthVersionTxFollowsTheEnclosingTransaction BumpAuthVersionTx 只跟着外层事务生效：外层事务回滚时
// 凭证版本号不变，提交时才加一。
func assertBumpAuthVersionTxFollowsTheEnclosingTransaction(t *testing.T) {
	t.Helper()

	abort := errors.New("test: 外层事务中止")
	userID := testsupport.SeedUser(t, "auth-version-bump", nil)

	rollbackErr := dbstore.DB.Transaction(func(tx *dbstore.Handle) error {
		if err := userstore.BumpAuthVersionTx(tx, userID); err != nil {
			return err
		}
		return abort
	})
	require.ErrorIs(t, rollbackErr, abort, "外层事务中止")
	assert.Equal(t, 1, loadAuthVersionIncludingDeleted(t, userID), "外层事务回滚后凭证版本号不变")

	require.NoError(t, dbstore.DB.Transaction(func(tx *dbstore.Handle) error {
		return userstore.BumpAuthVersionTx(tx, userID)
	}), "提交递增凭证版本号的事务")
	assert.Equal(t, 2, loadAuthVersionIncludingDeleted(t, userID), "外层事务提交后凭证版本号加一")
}

// assertResetUserPasswordByEmailStopsOnFailure 按邮箱重置口令：写入新口令与递增凭证版本号同成同败。
// 任一步写不进库时返回错误，口令与凭证版本号都不变；两步都写入成功时口令更新、凭证版本号加一，
// 返回该用户的主键。
func assertResetUserPasswordByEmailStopsOnFailure(t *testing.T) {
	t.Helper()

	const (
		email            = "auth-version-reset@example.com"
		originalPassword = "original-password"
		newPassword      = "new-password-123"
	)
	hash, err := security.Password2Hash(originalPassword)
	require.NoError(t, err, "生成原口令的哈希")
	userID := testsupport.SeedUser(t, "auth-version-reset", map[string]any{"email": email, "password": hash})

	stop := testsupport.FailUpdates(t, authVersionColumnWrite)
	_, err = userstore.ResetUserPasswordByEmail(email, newPassword)
	stop()
	require.ErrorIs(t, err, testsupport.FaultError, "凭证版本号递增写不进库")
	assertCredentialChangeKeptOriginal(t, userID, originalPassword)

	stop = testsupport.FailUpdates(t, credentialWrite)
	_, err = userstore.ResetUserPasswordByEmail(email, newPassword)
	stop()
	require.ErrorIs(t, err, testsupport.FaultError, "新口令写不进库")
	assertCredentialChangeKeptOriginal(t, userID, originalPassword)

	resetID, err := userstore.ResetUserPasswordByEmail(email, newPassword)
	require.NoError(t, err, "重置口令")
	assert.Equal(t, userID, resetID, "返回重置口令的用户")
	assertStoredPassword(t, userID, newPassword)
	assert.Equal(t, 2, loadAuthVersionIncludingDeleted(t, userID), "重置口令后凭证版本号加一")
}

// BumpAuthVersionTx 只跟着外层事务生效。
func TestBumpAuthVersionTxFollowsTheEnclosingTransaction(t *testing.T) {
	openUserErrorStore(t)
	assertBumpAuthVersionTxFollowsTheEnclosingTransaction(t)
}

// 事务内变更登录凭证与递增凭证版本号同成同败。
func TestCredentialChangeAndAuthVersionShareTheTransaction(t *testing.T) {
	openUserErrorStore(t)
	assertCredentialChangeAndAuthVersionShareTheTransaction(t)
}

// 按邮箱重置口令与递增凭证版本号同成同败。
func TestResetUserPasswordByEmailStopsOnFailure(t *testing.T) {
	openUserErrorStore(t)
	assertResetUserPasswordByEmailStopsOnFailure(t)
}
