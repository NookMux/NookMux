package loginkeystore_test

import (
	"testing"

	"github.com/NookMux/NookMux/internal/httpapi/controller/testsupport"
	dbmigrate "github.com/NookMux/NookMux/internal/store/db/migrate"
)

// bootLoginKeyStore 清空当前库并走生产启动路径建表。
func bootLoginKeyStore(t *testing.T) {
	t.Helper()

	testsupport.BootLive(t)
	if err := dbmigrate.InitDB(); err != nil {
		t.Fatalf("InitDB 失败: %v", err)
	}
}

// TestLiveInitPasswordEncryptionKeyCreatesAndReloads 在真实数据库上：活跃槽位上没有密钥时生成
// 一把并写入，再次调用时加载库里那一把。
func TestLiveInitPasswordEncryptionKeyCreatesAndReloads(t *testing.T) {
	bootLoginKeyStore(t)
	assertInitPasswordEncryptionKeyCreatesAndReloads(t)
}

// TestLiveInitPasswordEncryptionKeyKeepsKeyOfAnotherReplica 在真实数据库上：读取时槽位是空的、
// 写入之前另一个副本已经写入并提交时，加载的是另一个副本的密钥。
func TestLiveInitPasswordEncryptionKeyKeepsKeyOfAnotherReplica(t *testing.T) {
	bootLoginKeyStore(t)
	assertInitPasswordEncryptionKeyKeepsKeyOfAnotherReplica(t)
}

// TestLiveInitPasswordEncryptionKeyStopsOnWriteFailure 在真实数据库上：密钥写入失败时返回
// 带着原因的错误。
func TestLiveInitPasswordEncryptionKeyStopsOnWriteFailure(t *testing.T) {
	bootLoginKeyStore(t)
	assertInitPasswordEncryptionKeyStopsOnWriteFailure(t)
}
