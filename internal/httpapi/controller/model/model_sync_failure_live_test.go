package modelcontroller_test

import (
	"testing"
)

// TestLiveSyncSkipsStaySuccessful 清空当前库并走生产启动路径建表，
// 在真实数据库上复验只有正常跳过的同步以成功回应。
func TestLiveSyncSkipsStaySuccessful(t *testing.T) {
	bootModelDBErrorStore(t)
	assertSyncSkipsStaySuccessful(t)
}

// TestLiveSyncFailureIsAudited 在真实数据库上复验同步之后审计记录的 after-data 写入 failed。
func TestLiveSyncFailureIsAudited(t *testing.T) {
	bootModelDBErrorStore(t)
	assertSyncFailureIsAudited(t)
}

// TestLiveSyncStopsOnUpstreamListFailure 在真实数据库上复验上游清单拉取失败时同步与预览以失败回应。
func TestLiveSyncStopsOnUpstreamListFailure(t *testing.T) {
	bootModelDBErrorStore(t)
	assertSyncStopsOnUpstreamListFailure(t)
}
