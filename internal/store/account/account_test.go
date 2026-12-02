package accountstore_test

import (
	"testing"
	"time"

	"github.com/NookMux/NookMux/internal/common"
	"github.com/NookMux/NookMux/internal/httpapi/controller/testsupport"
	accountstore "github.com/NookMux/NookMux/internal/store/account"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	dbmigrate "github.com/NookMux/NookMux/internal/store/db/migrate"
	passkeystore "github.com/NookMux/NookMux/internal/store/passkey"
	"github.com/NookMux/NookMux/internal/store/storetest"
	tokenstore "github.com/NookMux/NookMux/internal/store/token"
	twofastore "github.com/NookMux/NookMux/internal/store/twofa"
	userstore "github.com/NookMux/NookMux/internal/store/user"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// accountAllUsers 表示统计某张表的全部行、不按用户筛选。
const accountAllUsers = 0

// accountFixture 是删除用户的用例里的三个用户：owner 与 other 各自持有令牌、Passkey 凭据与两步验证记录，
// deleted 是一个已软删除、名下留有记录的用户。字段是它们的主键。
type accountFixture struct {
	owner   int
	other   int
	deleted int
}

// seedAccountFixture 写入用例的三个用户及各自名下的一枚令牌、一条 Passkey 凭据、一条两步验证设置与一条
// 备用码记录，主键由自增分配。
func seedAccountFixture(t *testing.T) accountFixture {
	t.Helper()

	seedAccountUserWithCredentials(t, "账号-属主", time.Time{})
	seedAccountUserWithCredentials(t, "账号-他人", time.Time{})
	seedAccountUserWithCredentials(t, "账号-已注销", time.Now())
	return accountFixture{
		owner:   accountUserID(t, "账号-属主"),
		other:   accountUserID(t, "账号-他人"),
		deleted: accountUserID(t, "账号-已注销"),
	}
}

// seedAccountUserWithCredentials 以 map 行写入一个用户及其名下的一枚令牌、一条 Passkey 凭据、一条两步验证
// 设置与一条备用码记录。deletedAt 非零时用户是已软删除的。
func seedAccountUserWithCredentials(t *testing.T, username string, deletedAt time.Time) {
	t.Helper()

	user := map[string]any{
		"username":     username,
		"password":     "placeholder-password",
		"display_name": username,
		"role":         common.RoleCommonUser,
		"status":       common.UserStatusEnabled,
		"quota":        0,
		"auth_version": 1,
	}
	if !deletedAt.IsZero() {
		user["deleted_at"] = deletedAt
	}
	if err := dbstore.DB.Model(&userstore.User{}).Create(user).Error; err != nil {
		t.Fatalf("写入用户 %s 失败: %v", username, err)
	}
	now := time.Now()
	rows := []struct {
		model any
		row   map[string]any
	}{
		{&tokenstore.Token{}, map[string]any{
			"user_id": accountUserID(t, username), "key": "sk-account-" + username, "name": username,
			"status": common.TokenStatusEnabled, "group": "default",
		}},
		{&passkeystore.PasskeyCredential{}, map[string]any{
			"user_id": accountUserID(t, username), "credential_id": "credential-" + username, "public_key": "public-key",
			"created_at": now, "updated_at": now,
		}},
		{&twofastore.TwoFA{}, map[string]any{
			"user_id": accountUserID(t, username), "secret": "secret-" + username, "is_enabled": true,
			"created_at": now, "updated_at": now,
		}},
		{&twofastore.TwoFABackupCode{}, map[string]any{
			"user_id": accountUserID(t, username), "code_hash": "code-hash-" + username, "created_at": now,
		}},
	}
	for _, entry := range rows {
		if err := dbstore.DB.Model(entry.model).Create(entry.row).Error; err != nil {
			t.Fatalf("写入用户 %s 的 %T 失败: %v", username, entry.model, err)
		}
	}
}

// accountUserID 返回用户 username 的主键，已软删除的用户同样找得到。
func accountUserID(t *testing.T, username string) int {
	t.Helper()

	var ids []int
	require.NoError(t, dbstore.DB.Unscoped().Model(&userstore.User{}).Where("username = ?", username).Pluck("id", &ids).Error,
		"读回用户 %s 的主键", username)
	require.Len(t, ids, 1, "用户 %s 的主键", username)
	return ids[0]
}

// accountRows 统计 model 所指的表里属于用户 userID 的行数（含软删除的行）；userID 为 accountAllUsers 时
// 不按用户筛选。
func accountRows(t *testing.T, model any, userID int) int64 {
	t.Helper()

	query := dbstore.DB.Unscoped().Model(model)
	if userID != accountAllUsers {
		query = query.Where("user_id = ?", userID)
	}
	var count int64
	require.NoError(t, query.Count(&count).Error, "统计 %T 里用户 %d 的行数", model, userID)
	return count
}

// accountUserRows 统计 users 表里主键为 id 的行数（含软删除的行）。
func accountUserRows(t *testing.T, id int) int64 {
	t.Helper()

	var count int64
	require.NoError(t, dbstore.DB.Unscoped().Model(&userstore.User{}).Where("id = ?", id).Count(&count).Error, "统计用户 %d 的行数", id)
	return count
}

// credentialModels 列出删除用户时随用户行一并删除的四种记录。
var credentialModels = []any{&tokenstore.Token{}, &passkeystore.PasskeyCredential{}, &twofastore.TwoFA{}, &twofastore.TwoFABackupCode{}}

// assertHardDeleteUserWithCredentials 删除用户时把它的令牌、Passkey 凭据、两步验证设置与备用码记录连同用户行
// 一并删除，已软删除的用户连同它名下的记录一起删除，其他用户的记录不受影响；其中一步写不进库时整体回滚，
// 用户的记录与用户行都还在。failTwoFADelete 让删除 two_fas 表的语句失败，assertFailure 断言这时返回的错误。
func assertHardDeleteUserWithCredentials(t *testing.T, failTwoFADelete func(t *testing.T) (stop func()), assertFailure func(t testing.TB, err error)) {
	t.Helper()

	users := seedAccountFixture(t)

	t.Run("连同用户行与名下记录一并删除", func(t *testing.T) {
		require.NoError(t, accountstore.HardDeleteUserWithCredentials(users.owner), "删除用户及其名下记录")

		assert.Zero(t, accountUserRows(t, users.owner), "删除后用户行")
		for _, model := range credentialModels {
			assert.Zero(t, accountRows(t, model, users.owner), "删除后用户名下的 %T", model)
			assert.Equal(t, int64(1), accountRows(t, model, users.other), "其他用户名下的 %T", model)
		}
		assert.Equal(t, int64(1), accountUserRows(t, users.other), "其他用户的用户行")
	})

	t.Run("已软删除的用户同样删除", func(t *testing.T) {
		require.NoError(t, accountstore.HardDeleteUserWithCredentials(users.deleted), "删除已软删除的用户及其名下记录")

		assert.Zero(t, accountUserRows(t, users.deleted), "删除后已软删除用户的用户行")
		for _, model := range credentialModels {
			assert.Zero(t, accountRows(t, model, users.deleted), "删除后已软删除用户名下的 %T", model)
		}
	})

	t.Run("删除两步验证设置失败时整体回滚", func(t *testing.T) {
		stop := failTwoFADelete(t)
		defer stop()

		err := accountstore.HardDeleteUserWithCredentials(users.other)
		require.Error(t, err, "删除用户及其名下记录")
		assertFailure(t, err)

		assert.Equal(t, int64(1), accountUserRows(t, users.other), "回滚后用户行")
		// 回滚后先于两步验证设置执行的删除都不生效：令牌、Passkey 凭据与备用码记录仍在，两步验证设置也在。
		for _, model := range credentialModels {
			assert.Equal(t, int64(1), accountRows(t, model, users.other), "回滚后用户名下的 %T", model)
		}
	})

	t.Run("主键为空的用户不删除任何记录", func(t *testing.T) {
		require.Error(t, accountstore.HardDeleteUserWithCredentials(0), "删除主键为空的用户")

		assert.Equal(t, int64(1), accountUserRows(t, users.other), "用户行")
		assert.Equal(t, int64(1), accountRows(t, &tokenstore.Token{}, accountAllUsers), "令牌总数")
	})
}

// TestHardDeleteUserWithCredentials 删除用户时连同它名下的令牌、Passkey 凭据与两步验证记录一并删除，任一步失败
// 整体回滚。
func TestHardDeleteUserWithCredentials(t *testing.T) {
	testsupport.OpenTestDB(t, &userstore.User{}, &tokenstore.Token{}, &passkeystore.PasskeyCredential{},
		&twofastore.TwoFA{}, &twofastore.TwoFABackupCode{})
	assertHardDeleteUserWithCredentials(t, failTwoFADelete, func(t testing.TB, err error) {
		assert.ErrorIs(t, err, testsupport.FaultError, "删除失败应带着注入的数据库错误")
	})
}

// failTwoFADelete 让删除 two_fas 表的语句以注入的错误失败。
func failTwoFADelete(t *testing.T) (stop func()) {
	t.Helper()

	return testsupport.FailDeletes(t, testsupport.TableOf("two_fas"))
}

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
