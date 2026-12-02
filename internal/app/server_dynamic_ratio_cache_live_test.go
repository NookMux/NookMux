package app

import (
	"testing"
)

// TestLiveLoadDynamicRatioCacheReturnsReadError 清空当前库并走生产启动路径建表，在真实数据库上复验
// 启动时加载动态倍率缓存对读取失败的处理。
func TestLiveLoadDynamicRatioCacheReturnsReadError(t *testing.T) {
	bootChannelCacheStore(t)
	emptyDynamicRatioCache(t)
	assertLoadDynamicRatioCacheReturnsReadError(t)
}
