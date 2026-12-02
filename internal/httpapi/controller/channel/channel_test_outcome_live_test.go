package channelcontroller

import (
	"testing"

	"github.com/NookMux/NookMux/internal/httpapi/controller/testsupport"
	dbmigrate "github.com/NookMux/NookMux/internal/store/db/migrate"
)

// bootChannelTestOutcomeStore 清空当前库并走生产启动路径建表，日志库与主库同库。
func bootChannelTestOutcomeStore(t *testing.T) {
	t.Helper()

	testsupport.BootLive(t)
	if err := dbmigrate.InitDB(); err != nil {
		t.Fatalf("InitDB 失败: %v", err)
	}
	if err := dbmigrate.InitLogDB(); err != nil {
		t.Fatalf("InitLogDB 失败: %v", err)
	}
}

// TestLiveSettleChannelTestLeavesUntestedChannelUntouched 在真实数据库上复验请求发出之前就结束的
// 测试不改变渠道。
func TestLiveSettleChannelTestLeavesUntestedChannelUntouched(t *testing.T) {
	bootChannelTestOutcomeStore(t)
	assertSettleChannelTestLeavesUntestedChannelUntouched(t)
}

// TestLiveSettleChannelTestDisablesChannelOnRequestError 在真实数据库上复验请求发出之后失败的测试
// 照旧禁用渠道。
func TestLiveSettleChannelTestDisablesChannelOnRequestError(t *testing.T) {
	bootChannelTestOutcomeStore(t)
	assertSettleChannelTestDisablesChannelOnRequestError(t)
}

// TestLiveSettleChannelTestEnablesChannelOnSuccess 在真实数据库上复验请求发出之后通过的测试照旧
// 启用渠道并记录响应时间。
func TestLiveSettleChannelTestEnablesChannelOnSuccess(t *testing.T) {
	bootChannelTestOutcomeStore(t)
	assertSettleChannelTestEnablesChannelOnSuccess(t)
}

// TestLiveTestAllChannelsLeavesUntestedChannels 在真实数据库上复验全量渠道测试对没能发出测试请求
// 的渠道的处理。
func TestLiveTestAllChannelsLeavesUntestedChannels(t *testing.T) {
	bootChannelTestOutcomeStore(t)
	assertTestAllChannelsLeavesUntestedChannels(t)
}
