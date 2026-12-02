package app

import (
	"testing"

	dbmigrate "github.com/NookMux/NookMux/internal/store/db/migrate"
	"github.com/NookMux/NookMux/internal/store/storetest"
)

// TestLiveWarmChannelCacheReturnsReadError 清空当前库并走生产启动路径建表，在真实数据库上
// 复验渠道缓存预热对读取失败的处理。
func TestLiveWarmChannelCacheReturnsReadError(t *testing.T) {
	bootChannelCacheStore(t)
	useMemoryCache(t)
	assertWarmChannelCacheReturnsReadError(t)
}

// TestLiveWarmChannelCacheRebuildsAbilitiesAfterPanic 清空当前库并走生产启动路径建表，在真实
// 数据库上复验渠道缓存预热在缓存构建 panic 后重建渠道能力表。
func TestLiveWarmChannelCacheRebuildsAbilitiesAfterPanic(t *testing.T) {
	bootChannelCacheStore(t)
	useMemoryCache(t)
	assertWarmChannelCacheRebuildsAbilitiesAfterPanic(t)
}

// bootChannelCacheStore 清空当前库并走生产启动路径建表，日志库与主库同库。
func bootChannelCacheStore(t *testing.T) {
	t.Helper()

	storetest.Boot(t)
	storetest.RunAsMaster(t)
	if err := dbmigrate.InitDB(); err != nil {
		t.Fatalf("InitDB 失败: %v", err)
	}
	if err := dbmigrate.InitLogDB(); err != nil {
		t.Fatalf("InitLogDB 失败: %v", err)
	}
}
