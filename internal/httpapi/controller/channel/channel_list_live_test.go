package channelcontroller_test

import "testing"

// TestLiveChannelListResponse 清空当前库并走生产启动路径建表，在真实数据库上复验渠道列表接口的
// 过滤、分页与响应字段。
func TestLiveChannelListResponse(t *testing.T) {
	bootChannelStoreErrorStore(t)
	assertChannelListResponse(t)
}

// TestLiveChannelListStopsOnReadFailure 清空当前库并走生产启动路径建表，在真实数据库上复验渠道列表
// 接口在某一步读取失败时以对应的提示结束。
func TestLiveChannelListStopsOnReadFailure(t *testing.T) {
	bootChannelStoreErrorStore(t)
	assertChannelListStopsOnReadFailure(t)
}
