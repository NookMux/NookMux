package channelcontroller_test

import (
	"testing"
)

// TestLiveTagEditRefreshesCacheOnlyAfterSuccess 清空当前库并走生产启动路径建表，在真实数据库上复验
// 按标签编辑渠道时渠道缓存只在编辑成功之后刷新。
func TestLiveTagEditRefreshesCacheOnlyAfterSuccess(t *testing.T) {
	bootChannelStoreErrorStore(t)
	assertTagEditRefreshesCacheOnlyAfterSuccess(t)
}
