package passkeystore_test

import (
	"encoding/base64"
	"errors"
	"strings"
	"testing"
	"time"

	dbstore "github.com/NookMux/NookMux/internal/store/db"
	passkeystore "github.com/NookMux/NookMux/internal/store/passkey"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

// injectedWriteFailure 是故障注入让 passkey_credentials 表上的写入（创建、更新、删除）失败时返回的错误，
// injectedReadFailure 是按主键复查的查询失败时返回的错误。
var (
	injectedWriteFailure = errors.New("test: passkey_credentials 上的写入被拒绝")
	injectedReadFailure  = errors.New("test: passkey_credentials 上的复查被拒绝")
)

// seedStampedPasskey 以 map 行为 seededUserID 写入一条登记于一小时前的凭据，返回读回的这条凭据。
func seedStampedPasskey(t *testing.T) *passkeystore.PasskeyCredential {
	t.Helper()

	stamp := time.Now().Add(-time.Hour).Truncate(time.Second)
	err := dbstore.DB.Model(&passkeystore.PasskeyCredential{}).Create(map[string]any{
		"user_id":          seededUserID,
		"credential_id":    base64.StdEncoding.EncodeToString(seededCredentialID),
		"public_key":       "cHVibGljLWtleQ==",
		"device_name":      "测试设备",
		"attestation_type": "none",
		"created_at":       stamp,
		"updated_at":       stamp,
	}).Error
	require.NoError(t, err, "写入 Passkey 凭据")

	credential, err := passkeystore.GetPasskeyByUserID(seededUserID)
	require.NoError(t, err, "读回刚写入的凭据")
	return credential
}

// passkeyWrite 是一次写入 Passkey 凭据的调用。
type passkeyWrite struct {
	name string
	call func() error
}

// passkeyWrites 列出写入 Passkey 凭据的调用：登记、更新、按主键删除、按用户删除、在事务内按用户删除。
// seeded 是 seededUserID 名下已有的那条凭据。
func passkeyWrites(seeded *passkeystore.PasskeyCredential) []passkeyWrite {
	fresh := &passkeystore.PasskeyCredential{UserID: otherUserID, CredentialID: "Y3JlZGVudGlhbC1uZXc=", PublicKey: "cHVibGljLWtleQ=="}
	return []passkeyWrite{
		{"登记", func() error { return passkeystore.CreatePasskeyCredential(fresh) }},
		{"更新", func() error { return passkeystore.UpdatePasskeyCredential(seeded) }},
		{"按主键删除", func() error { return passkeystore.DeletePasskeyByID(seeded.ID) }},
		{"按用户删除", func() error { return passkeystore.DeletePasskeyByUserID(seededUserID) }},
		{"事务内按用户删除", func() error {
			return dbstore.DB.Transaction(func(tx *dbstore.Handle) error {
				return passkeystore.DeletePasskeyByUserIDTx(tx, seededUserID)
			})
		}},
	}
}

// failPasskeyWrites 让此后对 passkey_credentials 的创建、更新、删除在执行前以 injectedWriteFailure 失败，
// 返回的函数撤销注入。
func failPasskeyWrites(t *testing.T) (restore func()) {
	t.Helper()

	const callback = "passkey_test:fail_writes"
	failWrites := func(tx *gorm.DB) {
		if tx.Statement.Table == passkeyTable {
			_ = tx.AddError(injectedWriteFailure)
		}
	}
	creates, updates, deletes := dbstore.DB.Callback().Create(), dbstore.DB.Callback().Update(), dbstore.DB.Callback().Delete()
	require.NoError(t, creates.Before("gorm:create").Register(callback, failWrites))
	require.NoError(t, updates.Before("gorm:update").Register(callback, failWrites))
	require.NoError(t, deletes.Before("gorm:delete").Register(callback, failWrites))
	return func() {
		_ = creates.Remove(callback)
		_ = updates.Remove(callback)
		_ = deletes.Remove(callback)
	}
}

// assertPasskeyWritesReportTheCause 写入 Passkey 凭据出错时返回的错误说明是哪一步、哪个用户或凭据，并带上
// 原因，不判定为未找到。fail 让此后对 passkey_credentials 的写入失败并返回撤销函数；assertCause 断言
// 返回的错误里带着原因。
func assertPasskeyWritesReportTheCause(t *testing.T, fail func(t *testing.T) (restore func()), assertCause func(t testing.TB, err error)) {
	t.Helper()

	seedPasskey(t)
	seeded, err := passkeystore.GetPasskeyByUserID(seededUserID)
	require.NoError(t, err, "读回 seededUserID 的凭据")

	restore := fail(t)
	defer restore()

	for _, write := range passkeyWrites(seeded) {
		err := write.call()
		require.Error(t, err, write.name)
		assert.Contains(t, strings.ToLower(err.Error()), "passkey credential", "%s：错误应说明是哪一步", write.name)
		assert.False(t, errors.Is(err, dbstore.ErrNotFound), "%s：写入出错不得当成未找到（%v）", write.name, err)
		assertCause(t, err)
	}
}

// assertPasskeyUpdateFollowsTheStoredCredential 更新凭据按主键写进库里已有的那条凭据，登记时间沿用原值，
// 数据原样不变的更新同样算命中；这条凭据已被删除（管理员重置、用户解绑）时更新返回 ErrPasskeyNotFound，
// 不把它重新插回来。
func assertPasskeyUpdateFollowsTheStoredCredential(t *testing.T) {
	t.Helper()

	credential := seedStampedPasskey(t)
	usedAt := time.Now().Add(-time.Minute).Truncate(time.Second)
	credential.DeviceName = "改名后的设备"
	credential.SignCount = 7
	credential.LastUsedAt = &usedAt
	require.NoError(t, passkeystore.UpdatePasskeyCredential(credential), "更新凭据")
	require.NoError(t, passkeystore.UpdatePasskeyCredential(credential), "数据原样不变的更新")

	stored, err := passkeystore.GetPasskeyByUserID(seededUserID)
	require.NoError(t, err, "读回更新后的凭据")
	assert.Equal(t, "改名后的设备", stored.DeviceName)
	assert.Equal(t, uint32(7), stored.SignCount)
	require.NotNil(t, stored.LastUsedAt, "更新后的最后使用时间")
	assert.True(t, stored.LastUsedAt.Equal(usedAt), "最后使用时间：got %v, want %v", stored.LastUsedAt, usedAt)
	assert.True(t, stored.CreatedAt.Equal(credential.CreatedAt), "登记时间应沿用原值：got %v, want %v", stored.CreatedAt, credential.CreatedAt)

	require.NoError(t, passkeystore.DeletePasskeyByUserID(seededUserID), "删除凭据")
	assert.ErrorIs(t, passkeystore.UpdatePasskeyCredential(credential), passkeystore.ErrPasskeyNotFound, "更新已删除的凭据")
	credentials, err := passkeystore.GetPasskeysByUserID(seededUserID)
	require.NoError(t, err, "列出用户绑定的凭据")
	assert.Empty(t, credentials, "已删除的凭据不应被重新插回来")

	// 凭据为空、主键为 0 的调用不触达数据库，直接返回错误
	for name, call := range map[string]func() error{
		"登记空凭据":    func() error { return passkeystore.CreatePasskeyCredential(nil) },
		"更新空凭据":    func() error { return passkeystore.UpdatePasskeyCredential(nil) },
		"按主键 0 更新": func() error { return passkeystore.UpdatePasskeyCredential(&passkeystore.PasskeyCredential{}) },
		"按主键 0 删除": func() error { return passkeystore.DeletePasskeyByID(0) },
		"按用户 0 删除": func() error { return passkeystore.DeletePasskeyByUserID(0) },
	} {
		assert.Error(t, call(), name)
	}
}

// reportNoRowsUpdated 让 passkey_credentials 表上的更新在执行完毕后把影响行数改报为 0，返回的函数撤销
// 挂载。用来复现「凭据还在，连接却对新值与原值相同的更新报 0 行」：未带 clientFoundRows 的 MySQL
// 连接就是这样回报的，更新是否生效只能靠按主键复查。
func reportNoRowsUpdated(t *testing.T) (restore func()) {
	t.Helper()

	const callback = "passkey_test:report_no_rows"
	updates := dbstore.DB.Callback().Update()
	require.NoError(t, updates.After("gorm:update").Register(callback, func(tx *gorm.DB) {
		if tx.Statement.Table == passkeyTable {
			tx.RowsAffected = 0
		}
	}))
	return func() { require.NoError(t, updates.Remove(callback)) }
}

// failPasskeyRechecks 让 passkey_credentials 表上的 count 查询（更新没有命中任何行之后按主键的复查）在
// 执行前以 injectedReadFailure 失败，返回的函数撤销注入。
func failPasskeyRechecks(t *testing.T) (restore func()) {
	t.Helper()

	const callback = "passkey_test:fail_rechecks"
	queries := dbstore.DB.Callback().Query()
	require.NoError(t, queries.Before("gorm:query").Register(callback, func(tx *gorm.DB) {
		if _, isCount := tx.Statement.Dest.(*int64); isCount && tx.Statement.Table == passkeyTable {
			_ = tx.AddError(injectedReadFailure)
		}
	}))
	return func() { require.NoError(t, queries.Remove(callback)) }
}

// assertPasskeyUpdateRechecksTheStoredCredential 连接把更新报成 0 行：凭据仍在时更新照常成功并落库；
// 按主键复查自己出错时返回那个数据库错误，不判定为未找到；凭据已被删除时才返回 ErrPasskeyNotFound。
func assertPasskeyUpdateRechecksTheStoredCredential(t *testing.T) {
	t.Helper()

	credential := seedStampedPasskey(t)
	restore := reportNoRowsUpdated(t)
	defer restore()

	credential.SignCount = 9
	require.NoError(t, passkeystore.UpdatePasskeyCredential(credential), "连接把更新报成 0 行而凭据仍在")
	stored, err := passkeystore.GetPasskeyByID(credential.ID)
	require.NoError(t, err, "读回更新后的凭据")
	assert.Equal(t, uint32(9), stored.SignCount, "报成 0 行的更新照样落库")

	stop := failPasskeyRechecks(t)
	err = passkeystore.UpdatePasskeyCredential(credential)
	stop()
	require.Error(t, err, "按主键复查出错")
	assert.ErrorIs(t, err, injectedReadFailure, "按主键复查出错应返回那个数据库错误")
	assert.False(t, errors.Is(err, passkeystore.ErrPasskeyNotFound), "复查出错不得判定为未找到（%v）", err)

	require.NoError(t, passkeystore.DeletePasskeyByID(credential.ID), "删除凭据")
	assert.ErrorIs(t, passkeystore.UpdatePasskeyCredential(credential), passkeystore.ErrPasskeyNotFound, "凭据已被删除时更新")
	credentials, err := passkeystore.GetPasskeysByUserID(seededUserID)
	require.NoError(t, err, "列出用户绑定的凭据")
	assert.Empty(t, credentials, "已删除的凭据不应被重新插回来")
}

// TestPasskeyWritesReportTheCause 写入 Passkey 凭据出错时返回带上下文与原因的数据库错误。
func TestPasskeyWritesReportTheCause(t *testing.T) {
	openPasskeyTestDB(t)
	assertPasskeyWritesReportTheCause(t, failPasskeyWrites, func(t testing.TB, err error) {
		assert.ErrorIs(t, err, injectedWriteFailure, "写入出错应带上原因")
	})
}

// TestPasskeyUpdateFollowsTheStoredCredential 更新凭据只跟着库里的那条凭据走：凭据已被删除时返回
// ErrPasskeyNotFound，不把它重新插回来。
func TestPasskeyUpdateFollowsTheStoredCredential(t *testing.T) {
	openPasskeyTestDB(t)
	assertPasskeyUpdateFollowsTheStoredCredential(t)
}

// TestPasskeyUpdateRechecksTheStoredCredential 更新凭据的影响行数为 0 时按主键复查：凭据仍在算写入成功，
// 复查出错返回那个数据库错误，凭据已被删除才返回 ErrPasskeyNotFound。
func TestPasskeyUpdateRechecksTheStoredCredential(t *testing.T) {
	openPasskeyTestDB(t)
	assertPasskeyUpdateRechecksTheStoredCredential(t)
}
