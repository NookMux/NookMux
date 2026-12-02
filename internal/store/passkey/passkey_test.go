package passkeystore_test

import (
	"encoding/base64"
	"errors"
	"path/filepath"
	"testing"

	dbstore "github.com/NookMux/NookMux/internal/store/db"
	"github.com/NookMux/NookMux/internal/store/dialect"
	passkeystore "github.com/NookMux/NookMux/internal/store/passkey"
	"github.com/glebarez/sqlite"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

// passkeyTable 是 Passkey 凭据表名，用例按它识别作用在这张表上的语句。
const passkeyTable = "passkey_credentials"

// 用例写入的那条凭据属于 seededUserID，凭证 ID 是 seededCredentialID 的 base64 编码；
// otherUserID 没有绑定任何凭据。
var (
	seededUserID       = 7
	otherUserID        = 8
	seededCredentialID = []byte("credential")
)

// injectedQueryFailure 是故障注入让读取失败时返回的错误。
var injectedQueryFailure = errors.New("test: passkey_credentials 上的读取被拒绝")

// openPasskeyTestDB 用临时文件上的 SQLite 库替换主库句柄并建出 passkey_credentials 表，
// 测试结束后关闭连接、复原句柄。
func openPasskeyTestDB(t *testing.T) {
	t.Helper()

	previous := dbstore.DB
	handle, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "passkey.db")), &gorm.Config{})
	if err != nil {
		t.Fatalf("打开 SQLite 测试库失败: %v", err)
	}
	if err := handle.AutoMigrate(&passkeystore.PasskeyCredential{}); err != nil {
		t.Fatalf("建出 passkey_credentials 表失败: %v", err)
	}
	dbstore.DB = dbstore.NewHandle(handle, dialect.SQLite)
	t.Cleanup(func() {
		if sqlDB, err := handle.DB(); err == nil {
			_ = sqlDB.Close()
		}
		dbstore.DB = previous
	})
}

// seedPasskey 以 map 行为 seededUserID 写入一条凭据。
func seedPasskey(t *testing.T) {
	t.Helper()

	credentialID := base64.StdEncoding.EncodeToString(seededCredentialID)
	err := dbstore.DB.Model(&passkeystore.PasskeyCredential{}).Create(map[string]any{
		"user_id":          seededUserID,
		"credential_id":    credentialID,
		"public_key":       "cHVibGljLWtleQ==",
		"attestation_type": "none",
	}).Error
	require.NoError(t, err, "写入 Passkey 凭据")
}

// passkeyLookup 是一次读取凭据的调用。
type passkeyLookup struct {
	name string
	call func() (*passkeystore.PasskeyCredential, error)
}

// hittingLookups 是读到已有凭据（主键 seededID）的三种读取。
func hittingLookups(seededID int) []passkeyLookup {
	return []passkeyLookup{
		{"按用户 ID", func() (*passkeystore.PasskeyCredential, error) {
			return passkeystore.GetPasskeyByUserID(seededUserID)
		}},
		{"按凭证 ID", func() (*passkeystore.PasskeyCredential, error) {
			return passkeystore.GetPasskeyByCredentialID(seededCredentialID)
		}},
		{"按主键", func() (*passkeystore.PasskeyCredential, error) {
			return passkeystore.GetPasskeyByID(seededID)
		}},
	}
}

// missingLookups 是确实没有凭据可读的读取：没有绑定凭据的用户、未登记的凭证 ID 与主键，
// 以及空的用户 ID、凭证 ID。
func missingLookups() []passkeyLookup {
	return []passkeyLookup{
		{"没有凭据的用户", func() (*passkeystore.PasskeyCredential, error) {
			return passkeystore.GetPasskeyByUserID(otherUserID)
		}},
		{"未登记的凭证 ID", func() (*passkeystore.PasskeyCredential, error) {
			return passkeystore.GetPasskeyByCredentialID([]byte("missing"))
		}},
		{"不存在的主键", func() (*passkeystore.PasskeyCredential, error) {
			return passkeystore.GetPasskeyByID(99)
		}},
		{"空的用户 ID", func() (*passkeystore.PasskeyCredential, error) {
			return passkeystore.GetPasskeyByUserID(0)
		}},
		{"空的凭证 ID", func() (*passkeystore.PasskeyCredential, error) {
			return passkeystore.GetPasskeyByCredentialID(nil)
		}},
	}
}

// queryingLookups 是会访问数据库的读取：读到已有凭据的三种，加上确实没有、但查询条件
// 非空而照样访问数据库的三种。
func queryingLookups(seededID int) []passkeyLookup {
	return append(hittingLookups(seededID), missingLookups()[:3]...)
}

// failPasskeyQueries 让此后对 passkey_credentials 的读取在执行前以 injectedQueryFailure 失败，
// 返回的函数撤销注入。
func failPasskeyQueries(t *testing.T) func() {
	t.Helper()

	const callback = "passkey_test:fail_reads"
	queries := dbstore.DB.Callback().Query()
	require.NoError(t, queries.Before("gorm:query").Register(callback, func(tx *gorm.DB) {
		if tx.Statement.Table == passkeyTable {
			_ = tx.AddError(injectedQueryFailure)
		}
	}))
	t.Cleanup(func() { _ = queries.Remove(callback) })
	return func() { require.NoError(t, queries.Remove(callback)) }
}

// assertPasskeyLookupsSeparateMissingFromFailure 断言读取 Passkey 凭据时「确实没有」与
// 「查询出错」返回不同的错误：前者用 errors.Is 判定为 dbstore.ErrNotFound，后者是数据库
// 错误、不得判定为未找到。fail 让 passkey_credentials 上的读取失败并返回撤销故障的函数；
// assertFailure 断言查询出错时返回的那个错误。
func assertPasskeyLookupsSeparateMissingFromFailure(t *testing.T, fail func(t *testing.T) (restore func()), assertFailure func(t testing.TB, err error)) {
	t.Helper()

	seedPasskey(t)
	seeded, err := passkeystore.GetPasskeyByUserID(seededUserID)
	require.NoError(t, err, "按用户 ID 读回刚写入的凭据")

	t.Run("读到已有凭据", func(t *testing.T) {
		for _, lookup := range hittingLookups(seeded.ID) {
			credential, err := lookup.call()
			require.NoError(t, err, lookup.name)
			assert.Equal(t, seeded.ID, credential.ID, lookup.name)
		}
	})

	t.Run("确实没有", func(t *testing.T) {
		for _, lookup := range missingLookups() {
			credential, err := lookup.call()
			require.Error(t, err, lookup.name)
			assert.ErrorIs(t, err, dbstore.ErrNotFound, "%s：应判定为未找到", lookup.name)
			assert.ErrorIs(t, err, passkeystore.ErrPasskeyNotFound, "%s：应判定为未找到", lookup.name)
			assert.Nil(t, credential, lookup.name)
		}
	})

	t.Run("查询出错", func(t *testing.T) {
		restore := fail(t)
		defer restore()
		for _, lookup := range queryingLookups(seeded.ID) {
			credential, err := lookup.call()
			require.Error(t, err, lookup.name)
			assert.False(t, errors.Is(err, dbstore.ErrNotFound), "%s：查询出错不得当成未找到（%v）", lookup.name, err)
			assert.Nil(t, credential, lookup.name)
			assertFailure(t, err)
		}
	})
}

// TestPasskeyLookupsSeparateMissingFromFailure 读取 Passkey 凭据时「确实没有」与「查询出错」
// 返回不同的错误：查询出错时原样返回数据库错误。
func TestPasskeyLookupsSeparateMissingFromFailure(t *testing.T) {
	openPasskeyTestDB(t)
	assertPasskeyLookupsSeparateMissingFromFailure(t, failPasskeyQueries, func(t testing.TB, err error) {
		assert.ErrorIs(t, err, injectedQueryFailure, "查询出错应原样返回数据库错误")
	})
}

// assertPasskeyListsSeparateEmptyFromFailure 断言列出与计数时「没有凭据」与「查询出错」的结果
// 不同：前者是空列表与 0，后者返回错误。fail 让 passkey_credentials 上的读取失败并返回撤销
// 故障的函数；assertFailure 断言查询出错时返回的那个错误。
func assertPasskeyListsSeparateEmptyFromFailure(t *testing.T, fail func(t *testing.T) (restore func()), assertFailure func(t testing.TB, err error)) {
	t.Helper()

	seedPasskey(t)
	credentials, err := passkeystore.GetPasskeysByUserID(seededUserID)
	require.NoError(t, err, "列出用户绑定的凭据")
	require.Len(t, credentials, 1, "用户绑定的凭据条数")

	t.Run("没有凭据", func(t *testing.T) {
		credentials, err := passkeystore.GetPasskeysByUserID(otherUserID)
		require.NoError(t, err, "列出没有凭据的用户")
		assert.Empty(t, credentials, "没有凭据的用户应是空列表")
		count, err := passkeystore.CountPasskeysByUserID(otherUserID)
		require.NoError(t, err, "统计没有凭据的用户的凭据条数")
		assert.Zero(t, count, "没有凭据的用户的凭据条数")
	})

	t.Run("查询出错", func(t *testing.T) {
		restore := fail(t)
		defer restore()
		credentials, err := passkeystore.GetPasskeysByUserID(seededUserID)
		require.Error(t, err, "列出凭据")
		assert.Nil(t, credentials, "查询出错时不返回凭据")
		assertFailure(t, err)
		count, err := passkeystore.CountPasskeysByUserID(seededUserID)
		require.Error(t, err, "统计凭据条数")
		assert.Zero(t, count, "查询出错时条数为 0")
		assertFailure(t, err)
	})
}

// TestPasskeyListsSeparateEmptyFromFailure 列出与计数 Passkey 凭据时「没有凭据」与「查询出错」
// 的结果不同：查询出错时原样返回数据库错误。
func TestPasskeyListsSeparateEmptyFromFailure(t *testing.T) {
	openPasskeyTestDB(t)
	assertPasskeyListsSeparateEmptyFromFailure(t, failPasskeyQueries, func(t testing.TB, err error) {
		assert.ErrorIs(t, err, injectedQueryFailure, "查询出错应原样返回数据库错误")
	})
}
