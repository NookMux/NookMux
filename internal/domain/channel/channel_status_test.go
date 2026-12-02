package channel_test

import (
	"bytes"
	"errors"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/NookMux/NookMux/internal/common"
	domainchannel "github.com/NookMux/NookMux/internal/domain/channel"
	channelconstant "github.com/NookMux/NookMux/internal/domain/channel/constant"
	"github.com/NookMux/NookMux/internal/httpapi"
	channelstore "github.com/NookMux/NookMux/internal/store/channel"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

// 本文件验证渠道自动启停的调用方如何处理存储层的结果：状态写入失败按失败处理并把原因记入系统
// 错误日志，不发起通知；渠道状态变化并提交之后才通知 root 用户。auto 分组选渠道时优先级档数
// 统计失败按错误返回。

const (
	// rootUserLoadFailure 是测试库里没有 root 用户时，通知入口记入系统错误日志的片段：测试库用它
	// 确认一次通知被发起。
	rootUserLoadFailure = "failed to load root user"
)

// errStatusWriteFailed 是故障注入让渠道能力的写入失败时返回的错误。
var errStatusWriteFailed = errors.New("注入的渠道能力写入失败")

// errPriorityCountFailed 是故障注入让渠道能力统计失败时返回的错误。
var errPriorityCountFailed = errors.New("注入的渠道能力统计失败")

// captureDomainSysError 把 common.SysError 的输出接到返回的缓冲区，测试结束后复原。
func captureDomainSysError(t *testing.T) *bytes.Buffer {
	t.Helper()

	var buffer bytes.Buffer
	previous := gin.DefaultErrorWriter
	gin.DefaultErrorWriter = &buffer
	t.Cleanup(func() { gin.DefaultErrorWriter = previous })
	return &buffer
}

// requireSysErrorLine 断言 logs 里有某一行同时提到 wants 里的每一段。
func requireSysErrorLine(t *testing.T, logs *bytes.Buffer, wants ...string) {
	t.Helper()

	for _, line := range strings.Split(strings.TrimSpace(logs.String()), "\n") {
		matched := true
		for _, want := range wants {
			matched = matched && strings.Contains(line, want)
		}
		if matched {
			return
		}
	}
	t.Errorf("系统错误日志里没有同时提到 %q 的一行，得到: %q", wants, logs.String())
}

// failAbilityWrites 让对 abilities 表的写入在执行前即以 errStatusWriteFailed 失败，返回的函数撤销注入，
// 测试结束时也会撤销。
func failAbilityWrites(t *testing.T) (stop func()) {
	t.Helper()

	var once sync.Once
	updates := dbstore.DB.Callback().Update()
	const name = "channeltest:fail_ability_writes"
	if err := updates.Before("gorm:update").Register(name, func(tx *gorm.DB) {
		if tx.Statement.Table == "abilities" {
			_ = tx.AddError(errStatusWriteFailed)
		}
	}); err != nil {
		t.Fatalf("注册故障注入回调失败: %v", err)
	}
	stop = func() {
		once.Do(func() {
			if err := updates.Remove(name); err != nil {
				t.Errorf("移除故障注入回调失败: %v", err)
			}
		})
	}
	t.Cleanup(stop)
	return stop
}

// failAbilityCounts 让对 abilities 表的统计在执行前即以 errPriorityCountFailed 失败，返回的函数撤销
// 注入，测试结束时也会撤销。
func failAbilityCounts(t *testing.T) (stop func()) {
	t.Helper()

	var once sync.Once
	queries := dbstore.DB.Callback().Query()
	const name = "channeltest:fail_ability_counts"
	if err := queries.Before("gorm:query").Register(name, func(tx *gorm.DB) {
		if _, isCount := tx.Statement.Dest.(*int64); isCount && tx.Statement.Table == "abilities" {
			_ = tx.AddError(errPriorityCountFailed)
		}
	}); err != nil {
		t.Fatalf("注册故障注入回调失败: %v", err)
	}
	stop = func() {
		once.Do(func() {
			if err := queries.Remove(name); err != nil {
				t.Errorf("移除故障注入回调失败: %v", err)
			}
		})
	}
	t.Cleanup(stop)
	return stop
}

// statusChannelError 构造名称为 name 的渠道的错误信息：单 Key、启用自动禁用。
func statusChannelError(channelID int, name string) *domainchannel.ChannelError {
	return domainchannel.NewChannelError(channelID, channelconstant.ChannelTypeOpenAI, name, false, "", true)
}

// storedStatus 读回渠道 channelID 的状态。
func storedStatus(t *testing.T, channelID int) int {
	t.Helper()

	stored, err := channelstore.GetChannelById(channelID, false)
	if err != nil {
		t.Fatalf("读取渠道 %d 失败: %v", channelID, err)
	}
	return stored.Status
}

// arrangeChannelStatus 把渠道 channelID 切换到 status，供用例布置前置状态。
func arrangeChannelStatus(t *testing.T, channelID int, status int) {
	t.Helper()

	if updated, err := channelstore.UpdateChannelStatus(channelID, "", status, "arrange"); err != nil || !updated {
		t.Fatalf("把渠道 %d 切换到状态 %d: updated = %v, err = %v, want true 与 nil", channelID, status, updated, err)
	}
}

// assertDisableChannelTreatsWriteFailureAsFailure 渠道状态写入失败时自动禁用按失败处理：原因连同渠道名称
// 与主键记入系统错误日志，渠道保持启用，不发起通知。
func assertDisableChannelTreatsWriteFailureAsFailure(t *testing.T) {
	t.Helper()

	const name = "status-disable-failure"
	channelID := seedProbeChannel(t, name, "default")
	errorLogs := captureDomainSysError(t)

	stop := failAbilityWrites(t)
	domainchannel.DisableChannel(*statusChannelError(channelID, name), "quota exhausted")
	stop()

	requireSysErrorLine(t, errorLogs, "自动禁用失败", name, "#"+strconv.Itoa(channelID), errStatusWriteFailed.Error())
	if got := storedStatus(t, channelID); got != common.ChannelStatusEnabled {
		t.Errorf("写入失败后渠道的状态 = %d, want 保持 %d", got, common.ChannelStatusEnabled)
	}
	if strings.Contains(errorLogs.String(), rootUserLoadFailure) {
		t.Errorf("写入失败时仍发起了通知: %q", errorLogs.String())
	}
}

// assertDisableChannelNotifiesAfterStatusChange 渠道已是目标状态时不发起通知；状态变化并提交之后才
// 通知 root 用户。
func assertDisableChannelNotifiesAfterStatusChange(t *testing.T) {
	t.Helper()

	const name = "status-disable-notify"
	channelID := seedProbeChannel(t, name, "default")
	errorLogs := captureDomainSysError(t)

	domainchannel.DisableChannel(*statusChannelError(channelID, name), "quota exhausted")
	if got := storedStatus(t, channelID); got != common.ChannelStatusAutoDisabled {
		t.Fatalf("自动禁用后渠道的状态 = %d, want %d", got, common.ChannelStatusAutoDisabled)
	}
	requireSysErrorLine(t, errorLogs, rootUserLoadFailure)

	logged := errorLogs.Len()
	domainchannel.DisableChannel(*statusChannelError(channelID, name), "quota exhausted")
	if errorLogs.Len() != logged {
		t.Errorf("渠道已是目标状态时仍发起了通知: %q", errorLogs.String()[logged:])
	}
}

// assertEnableChannelTreatsWriteFailureAsFailure 渠道状态写入失败时自动启用按失败处理：原因连同渠道名称
// 与主键记入系统错误日志，渠道保持停用，不发起通知；排除故障后启用成功并发起通知。
func assertEnableChannelTreatsWriteFailureAsFailure(t *testing.T) {
	t.Helper()

	const name = "status-enable-failure"
	channelID := seedProbeChannel(t, name, "default")
	arrangeChannelStatus(t, channelID, common.ChannelStatusAutoDisabled)
	errorLogs := captureDomainSysError(t)

	stop := failAbilityWrites(t)
	domainchannel.EnableChannel(channelID, "", name, "")
	stop()

	requireSysErrorLine(t, errorLogs, "自动启用失败", name, "#"+strconv.Itoa(channelID), errStatusWriteFailed.Error())
	if got := storedStatus(t, channelID); got != common.ChannelStatusAutoDisabled {
		t.Errorf("写入失败后渠道的状态 = %d, want 保持 %d", got, common.ChannelStatusAutoDisabled)
	}
	if strings.Contains(errorLogs.String(), rootUserLoadFailure) {
		t.Errorf("写入失败时仍发起了通知: %q", errorLogs.String())
	}

	domainchannel.EnableChannel(channelID, "", name, "")
	if got := storedStatus(t, channelID); got != common.ChannelStatusEnabled {
		t.Errorf("排除故障后自动启用，渠道的状态 = %d, want %d", got, common.ChannelStatusEnabled)
	}
	requireSysErrorLine(t, errorLogs, rootUserLoadFailure)
}

// assertAutoGroupSelectionReturnsPriorityCountError auto 分组开启跨分组重试时，选中渠道之后要统计该分组的
// 优先级档数：统计失败按错误返回，这次选渠道不成立。
func assertAutoGroupSelectionReturnsPriorityCountError(t *testing.T) {
	t.Helper()

	selectChannelsFromDatabase(t)
	useAutoGroups(t, "default", probeUserGroup)
	channelID := seedProbeChannel(t, "status-priority-count", "default")

	newCrossGroupParam := func() *domainchannel.RetryParam {
		param := newProbeRetryParam(probeModel)
		httpapi.SetContextKey(param.Ctx, common.ContextKeyTokenCrossGroupRetry, true)
		return param
	}
	channel, _, err := domainchannel.CacheGetRandomSatisfiedChannel(newCrossGroupParam())
	if err != nil || channel == nil || channel.Id != channelID {
		t.Fatalf("用例前提：跨分组重试时选渠道: channel = %v, err = %v, want 渠道 %d", channel, err, channelID)
	}

	stop := failAbilityCounts(t)
	channel, group, err := domainchannel.CacheGetRandomSatisfiedChannel(newCrossGroupParam())
	stop()
	if !errors.Is(err, errPriorityCountFailed) || channel != nil {
		t.Fatalf("优先级档数统计失败时选渠道: channel = %v, err = %v, want 空渠道与 %v", channel, err, errPriorityCountFailed)
	}
	if group != "auto" {
		t.Errorf("优先级档数统计失败时返回的分组 = %q, want auto", group)
	}
}

func TestChannelStatusCallersHandleStoreResult(t *testing.T) {
	gin.SetMode(gin.TestMode)
	openChannelSelectTestDB(t)

	assertDisableChannelTreatsWriteFailureAsFailure(t)
	assertDisableChannelNotifiesAfterStatusChange(t)
	assertEnableChannelTreatsWriteFailureAsFailure(t)
}

func TestCacheGetRandomSatisfiedChannelReturnsPriorityCountError(t *testing.T) {
	gin.SetMode(gin.TestMode)
	openChannelSelectTestDB(t)

	assertAutoGroupSelectionReturnsPriorityCountError(t)
}
