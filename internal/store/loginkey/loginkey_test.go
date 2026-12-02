package loginkeystore_test

import (
	"errors"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/NookMux/NookMux/internal/httpapi/controller/testsupport"
	"github.com/NookMux/NookMux/internal/infra/passwordcrypto"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	"github.com/NookMux/NookMux/internal/store/loginkey"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

// activeSlot 是登录密码加密密钥的活跃槽位。
const activeSlot = "active"

// storedLoginKeys 读回密钥表的全部行。
func storedLoginKeys(t *testing.T) []loginkeystore.LoginEncryptionKey {
	t.Helper()

	var keys []loginkeystore.LoginEncryptionKey
	if err := dbstore.DB.Find(&keys).Error; err != nil {
		t.Fatalf("读回密钥表失败: %v", err)
	}
	return keys
}

// clearLoginKeys 删除密钥表的全部行。
func clearLoginKeys(t *testing.T) {
	t.Helper()

	if err := dbstore.DB.Where("id > ?", 0).Delete(&loginkeystore.LoginEncryptionKey{}).Error; err != nil {
		t.Fatalf("清空密钥表失败: %v", err)
	}
}

// writeLoginKey 在活跃槽位上写入一把密钥，相当于另一个副本完成了初始化。
func writeLoginKey(t *testing.T, privateKeyPEM string) error {
	return dbstore.DB.Create(&loginkeystore.LoginEncryptionKey{Slot: activeSlot, PrivateKeyPEM: privateKeyPEM}).Error
}

// newLoginKeyPEM 生成一把登录密码加密私钥。
func newLoginKeyPEM(t *testing.T) string {
	t.Helper()

	privateKeyPEM, err := passwordcrypto.GeneratePrivateKeyPEM()
	if err != nil {
		t.Fatalf("生成登录密码加密私钥失败: %v", err)
	}
	return privateKeyPEM
}

// keyIDOf 把 privateKeyPEM 载入内存，返回这把密钥的标识。
func keyIDOf(t *testing.T, privateKeyPEM string) string {
	t.Helper()

	if err := passwordcrypto.LoadPrivateKeyPEM(privateKeyPEM); err != nil {
		t.Fatalf("载入登录密码加密私钥失败: %v", err)
	}
	return loadedKeyID()
}

// loadedKeyID 返回当前载入内存的密钥标识。
func loadedKeyID() string {
	keyID, _ := passwordcrypto.PasswordEncryptionPublicKey()
	return keyID
}

// writeLoginKeyAfterFirstRead 让接下来对密钥表的第一次读取完成之后，另一个副本在活跃槽位上
// 写入 privateKeyPEM 并提交；返回撤销挂载的函数。
func writeLoginKeyAfterFirstRead(t *testing.T, privateKeyPEM string) (stop func()) {
	t.Helper()

	var (
		reads  atomic.Int64
		errMsg atomic.Value
	)
	const callback = "test:write_login_key_after_first_read"
	if err := dbstore.DB.Callback().Query().After("gorm:query").Register(callback, func(tx *gorm.DB) {
		if tx.Statement.Table == "login_encryption_keys" && reads.Add(1) == 1 {
			if err := writeLoginKey(t, privateKeyPEM); err != nil {
				errMsg.Store(err.Error())
			}
		}
	}); err != nil {
		t.Fatalf("注册读取后回调失败: %v", err)
	}
	stop = func() {
		if err := dbstore.DB.Callback().Query().Remove(callback); err != nil {
			t.Errorf("移除读取后回调失败: %v", err)
		}
	}
	t.Cleanup(stop)
	t.Cleanup(func() {
		if stored, ok := errMsg.Load().(string); ok {
			t.Errorf("另一个副本写入密钥失败: %s", stored)
		}
	})
	return stop
}

// failLoginKeyInserts 让密钥表上每一条插入语句在执行前以 injected 失败，返回撤销挂载的函数。
func failLoginKeyInserts(t *testing.T, injected error) (stop func()) {
	t.Helper()

	const callback = "test:fail_login_key_inserts"
	if err := dbstore.DB.Callback().Raw().Before("gorm:raw").Register(callback, func(tx *gorm.DB) {
		if strings.Contains(tx.Statement.SQL.String(), "login_encryption_keys") {
			_ = tx.AddError(injected)
		}
	}); err != nil {
		t.Fatalf("注册写入故障注入失败: %v", err)
	}
	stop = func() {
		if err := dbstore.DB.Callback().Raw().Remove(callback); err != nil {
			t.Errorf("移除写入故障注入失败: %v", err)
		}
	}
	t.Cleanup(stop)
	return stop
}

// assertInitPasswordEncryptionKeyCreatesAndReloads 活跃槽位上没有密钥时生成一把并写入；再次调用
// 时加载库里那一把，密钥表里始终只有一行。
func assertInitPasswordEncryptionKeyCreatesAndReloads(t *testing.T) {
	t.Helper()

	clearLoginKeys(t)
	require.NoError(t, loginkeystore.InitPasswordEncryptionKey())
	keys := storedLoginKeys(t)
	require.Len(t, keys, 1, "初始化之后密钥表的行数")
	assert.Equal(t, activeSlot, keys[0].Slot)
	createdID := loadedKeyID()
	require.NotEmpty(t, createdID, "初始化之后内存里应有一把密钥")

	// 内存里换一把别的密钥之后再初始化：加载的是库里那一把。
	otherID := keyIDOf(t, newLoginKeyPEM(t))
	require.NoError(t, loginkeystore.InitPasswordEncryptionKey())
	assert.Equal(t, createdID, loadedKeyID(), "再次初始化应加载库里已有的密钥")
	assert.NotEqual(t, otherID, loadedKeyID())
	keys = storedLoginKeys(t)
	require.Len(t, keys, 1, "再次初始化之后密钥表的行数")
}

// assertInitPasswordEncryptionKeyKeepsKeyOfAnotherReplica 读取时槽位是空的，写入之前另一个副本
// 已经在槽位上写入并提交：本次生成的密钥不再写入，加载的是另一个副本的那一把。
func assertInitPasswordEncryptionKeyKeepsKeyOfAnotherReplica(t *testing.T) {
	t.Helper()

	clearLoginKeys(t)
	otherPEM := newLoginKeyPEM(t)
	otherID := keyIDOf(t, otherPEM)
	stop := writeLoginKeyAfterFirstRead(t, otherPEM)

	require.NoError(t, loginkeystore.InitPasswordEncryptionKey())
	stop()

	assert.Equal(t, otherID, loadedKeyID(), "应加载另一个副本写入的密钥")
	keys := storedLoginKeys(t)
	require.Len(t, keys, 1, "另一个副本写入之后密钥表里只有它那一行")
	assert.Equal(t, otherPEM, keys[0].PrivateKeyPEM)
}

// assertInitPasswordEncryptionKeyStopsOnWriteFailure 密钥写入失败时返回带着原因的错误，
// 不带着别的密钥继续启动。
func assertInitPasswordEncryptionKeyStopsOnWriteFailure(t *testing.T) {
	t.Helper()

	clearLoginKeys(t)
	injected := errors.New("注入的密钥写入失败")
	stop := failLoginKeyInserts(t, injected)

	err := loginkeystore.InitPasswordEncryptionKey()
	stop()

	require.ErrorIs(t, err, injected)
	assert.Empty(t, storedLoginKeys(t), "写入失败后密钥表里不应有行")
}

func TestInitPasswordEncryptionKeyCreatesAndReloads(t *testing.T) {
	testsupport.OpenTestDB(t, &loginkeystore.LoginEncryptionKey{})
	assertInitPasswordEncryptionKeyCreatesAndReloads(t)
}

func TestInitPasswordEncryptionKeyKeepsKeyOfAnotherReplica(t *testing.T) {
	testsupport.OpenTestDB(t, &loginkeystore.LoginEncryptionKey{})
	assertInitPasswordEncryptionKeyKeepsKeyOfAnotherReplica(t)
}

func TestInitPasswordEncryptionKeyStopsOnWriteFailure(t *testing.T) {
	testsupport.OpenTestDB(t, &loginkeystore.LoginEncryptionKey{})
	assertInitPasswordEncryptionKeyStopsOnWriteFailure(t)
}
