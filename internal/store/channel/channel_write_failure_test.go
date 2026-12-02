package channelstore

import (
	"errors"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/NookMux/NookMux/internal/domain/channel/constant"
	relayconstant "github.com/NookMux/NookMux/internal/relay/constant"
	"github.com/NookMux/NookMux/internal/store/db"
	"gorm.io/gorm"
)

// TestChannelSideWritesReportDatabaseFailure 响应时间、余额与已用额度在请求之后单独写回，没有向
// 调用方返回错误的出口：数据库写入失败时，失败连同渠道主键与原因记进系统错误日志，不进普通
// 系统日志。
func TestChannelSideWritesReportDatabaseFailure(t *testing.T) {
	setupChannelCacheTestDB(t)
	channel := createChannelCacheTestChannel(t, Channel{Name: "side-writes"})
	logs := captureChannelSysLog(t)
	errorLogs := captureChannelSysError(t)
	injected := errors.New("注入的渠道写入失败")
	stop := failChannelUpdates(t, dbstore.DB, injected)

	channel.UpdateResponseTime(321)
	channel.UpdateBalance(12.5)
	UpdateChannelUsedQuota(channel.Id, 7)

	for _, want := range []string{
		"failed to update response time",
		"failed to update balance",
		"failed to update channel used quota",
	} {
		requireSysLogMentioning(t, errorLogs, want, "channel_id="+strconv.Itoa(channel.Id), injected.Error())
		if strings.Contains(logs.String(), want) {
			t.Errorf("数据库写入失败 %q 同时出现在普通系统日志里: %q", want, logs.String())
		}
	}

	stop()
	channel.UpdateResponseTime(321)
	channel.UpdateBalance(12.5)
	UpdateChannelUsedQuota(channel.Id, 7)
	if got := errorLogs.String(); strings.Count(got, injected.Error()) != 3 {
		t.Errorf("故障排除后的系统错误日志 = %q, want 仍只有故障期间的 3 条", got)
	}
}

// failChannelReads 让 handle 上对 channels 表的读取在执行前即以 injected 失败，返回解除注入的函数。
func failChannelReads(t *testing.T, handle *dbstore.Handle, injected error) func() {
	t.Helper()

	const callback = "test:fail_channel_reads"
	if err := handle.Callback().Query().Before("gorm:query").Register(callback, func(tx *gorm.DB) {
		if tx.Statement.Table == "channels" {
			_ = tx.AddError(injected)
		}
	}); err != nil {
		t.Fatalf("注册读取回调失败: %v", err)
	}
	return func() {
		if err := handle.Callback().Query().Remove(callback); err != nil {
			t.Errorf("移除读取回调失败: %v", err)
		}
	}
}

// TestPreferAbilitiesByRequestFormatLogsChannelReadFailure 按线路偏好筛选候选能力时要读取渠道的线路
// 设置：读取失败时保留全部候选能力，错误连同渠道主键记进系统错误日志。
func TestPreferAbilitiesByRequestFormatLogsChannelReadFailure(t *testing.T) {
	setupChannelCacheTestDB(t)
	errorLogs := captureChannelSysError(t)

	abilities := []Ability{
		{Group: "default", Model: "probe-model", ChannelId: 11, Enabled: true},
		{Group: "default", Model: "probe-model", ChannelId: 12, Enabled: true},
	}
	injected := errors.New("注入的渠道读取失败")
	stop := failChannelReads(t, dbstore.DB, injected)
	got := preferAbilitiesByRequestFormat(abilities, constant.APITypeOpenAI, relayconstant.RelayFormatOpenAIResponses)
	stop()

	if !reflect.DeepEqual(got, abilities) {
		t.Errorf("读取渠道失败时的候选能力 = %+v, want 全部候选 %+v", got, abilities)
	}
	requireSysLogMentioning(t, errorLogs, "failed to load channels", "[11 12]", injected.Error())
}
