package channelstore

import (
	"bytes"
	"errors"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/NookMux/NookMux/internal/common"
	"github.com/NookMux/NookMux/internal/domain/channel/constant"
	"github.com/NookMux/NookMux/internal/domain/shared"
	"github.com/NookMux/NookMux/internal/store/db"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// 本文件验证渠道的自愈写回出错时的行为。渠道的 setting、settings JSON 解析失败时，GetSetting
// 与 GetOtherSettings 改用默认值，并把重置后的空设置写回数据库；多 Key 渠道按轮询选 key 之后，
// 内存缓存关闭时把推进后的轮询游标写回数据库。这几处写入没有可以向调用方返回错误的出口：
// 出错时默认值与选中的 key 照常返回。JSON 解析失败与写回数据库失败都连同渠道主键与原因记进
// SysError。

// corruptSettingJSON 是无法解析成渠道设置的 JSON 文本。
const corruptSettingJSON = "{not json"

// captureChannelSysError 把 common.SysError 的输出接到返回的缓冲区，测试结束后复原。
func captureChannelSysError(t *testing.T) *bytes.Buffer {
	t.Helper()

	var buffer bytes.Buffer
	previous := gin.DefaultErrorWriter
	gin.DefaultErrorWriter = &buffer
	t.Cleanup(func() { gin.DefaultErrorWriter = previous })
	return &buffer
}

// captureChannelSysLog 把 common.SysLog 的输出接到返回的缓冲区，测试结束后复原。
func captureChannelSysLog(t *testing.T) *bytes.Buffer {
	t.Helper()

	var buffer bytes.Buffer
	previous := gin.DefaultWriter
	gin.DefaultWriter = &buffer
	t.Cleanup(func() { gin.DefaultWriter = previous })
	return &buffer
}

// failChannelUpdates 让 handle 上对 channels 表的每一条更新语句都带着 injected 失败，返回解除
// 注入的函数。
func failChannelUpdates(t *testing.T, handle *dbstore.Handle, injected error) func() {
	t.Helper()

	const callback = "test:fail_channel_updates"
	if err := handle.Callback().Update().Before("gorm:update").Register(callback, func(tx *gorm.DB) {
		if tx.Statement.Table == "channels" {
			_ = tx.AddError(injected)
		}
	}); err != nil {
		t.Fatalf("注册更新回调失败: %v", err)
	}
	return func() {
		if err := handle.Callback().Update().Remove(callback); err != nil {
			t.Errorf("移除更新回调失败: %v", err)
		}
	}
}

// useDatabaseChannelInfo 关闭内存缓存，让渠道信息从数据库读取，测试结束后复原开关。
func useDatabaseChannelInfo(t *testing.T) {
	t.Helper()

	previous := common.MemoryCacheEnabled
	common.MemoryCacheEnabled = false
	t.Cleanup(func() { common.MemoryCacheEnabled = previous })
}

// assertDefaultChannelSetting 断言 setting 是渠道设置的默认值。
func assertDefaultChannelSetting(t *testing.T, setting shared.ChannelSettings, where string) {
	t.Helper()

	if !setting.PassThroughHeadersEnabled || setting.OpenAIWireAPI != shared.OpenAIWireAPIBoth {
		t.Errorf("%s 得到的渠道设置 = %+v, want 默认值", where, setting)
	}
}

// storedChannelSetting 读回 id 这个渠道的 setting 列，列为空或 NULL 时返回空串。
func storedChannelSetting(t *testing.T, id int) string {
	t.Helper()

	var row struct {
		Setting *string `gorm:"column:setting"`
	}
	if err := dbstore.DB.Model(&Channel{}).Select("setting", "settings").Where(clause.Eq{Column: clause.Column{Name: "id"}, Value: id}).Find(&row).Error; err != nil {
		t.Fatalf("读回渠道 %d 的设置失败: %v", id, err)
	}
	if row.Setting == nil {
		return ""
	}
	return *row.Setting
}

// storedChannelOtherSettings 读回 id 这个渠道的 settings 列。
func storedChannelOtherSettings(t *testing.T, id int) string {
	t.Helper()

	var row struct {
		OtherSettings string `gorm:"column:settings"`
	}
	if err := dbstore.DB.Model(&Channel{}).Select("settings").Where(clause.Eq{Column: clause.Column{Name: "id"}, Value: id}).Find(&row).Error; err != nil {
		t.Fatalf("读回渠道 %d 的其它设置失败: %v", id, err)
	}
	return row.OtherSettings
}

// requireSysLogSilentAbout 断言 logs 里没有提到 want 的行。
func requireSysLogSilentAbout(t *testing.T, logs *bytes.Buffer, want string) {
	t.Helper()

	if strings.Contains(logs.String(), want) {
		t.Errorf("日志里不应提到 %q，得到: %q", want, logs.String())
	}
}

// requireSysLogMentioning 断言 logs 里的某一行同时提到 wants 里的每一段。
func requireSysLogMentioning(t *testing.T, logs *bytes.Buffer, wants ...string) {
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
	t.Errorf("日志里没有同时提到 %q 的一行，得到: %q", wants, logs.String())
}

// requireSysLogLineCount 断言 logs 里提到 want 的行恰有 wantCount 行。
func requireSysLogLineCount(t *testing.T, logs *bytes.Buffer, want string, wantCount int) {
	t.Helper()

	got := 0
	for _, line := range strings.Split(strings.TrimSpace(logs.String()), "\n") {
		if strings.Contains(line, want) {
			got++
		}
	}
	if got != wantCount {
		t.Errorf("日志里提到 %q 的行数 = %d, want %d，得到: %q", want, got, wantCount, logs.String())
	}
}

// TestGetSettingReportsResetSaveFailure 渠道的 setting JSON 解析失败时 GetSetting 返回默认值；把
// 重置后的空设置写回数据库失败时，失败连同渠道主键与原因记进系统错误日志，JSON 解析失败同样记进
// 系统错误日志，数据库里的 setting 原样不动。排除故障后再读，空设置写回成功，不记写回失败：
// 系统错误日志里提到写回失败的仍只有故障期间的那一行。
func TestGetSettingReportsResetSaveFailure(t *testing.T) {
	setupChannelCacheTestDB(t)
	channel := createChannelCacheTestChannel(t, Channel{Name: "corrupt-setting", Setting: channelCacheTestStringPtr(corruptSettingJSON)})
	logs := captureChannelSysLog(t)
	errorLogs := captureChannelSysError(t)
	injected := errors.New("注入的渠道写回失败")
	stop := failChannelUpdates(t, dbstore.DB, injected)

	assertDefaultChannelSetting(t, channel.GetSetting(), "setting 损坏且写回失败时")

	requireSysLogMentioning(t, errorLogs, "failed to unmarshal setting", "channel_id="+strconv.Itoa(channel.Id))
	requireSysLogMentioning(t, errorLogs, "failed to save reset setting", "channel_id="+strconv.Itoa(channel.Id), injected.Error())
	requireSysLogSilentAbout(t, logs, "failed to unmarshal setting")
	if got := storedChannelSetting(t, channel.Id); got != corruptSettingJSON {
		t.Errorf("写回失败后数据库里的 setting = %q, want 原样 %q", got, corruptSettingJSON)
	}

	stop()
	reloaded, err := GetChannelById(channel.Id, true)
	if err != nil {
		t.Fatalf("读回渠道失败: %v", err)
	}
	assertDefaultChannelSetting(t, reloaded.GetSetting(), "排除故障后")
	if got := storedChannelSetting(t, channel.Id); got != "" {
		t.Errorf("排除故障后数据库里的 setting = %q, want 空设置", got)
	}
	requireSysLogLineCount(t, errorLogs, "failed to save reset setting", 1)
}

// TestGetOtherSettingsReportsResetSaveFailure 渠道的 settings JSON 解析失败时 GetOtherSettings
// 返回零值设置；把重置后的空设置写回数据库失败时，失败连同渠道主键与原因记进系统错误日志，
// JSON 解析失败同样记进系统错误日志，数据库里的 settings 原样不动。排除故障后再读，空设置写回成功，
// 不记写回失败：系统错误日志里提到写回失败的仍只有故障期间的那一行。
func TestGetOtherSettingsReportsResetSaveFailure(t *testing.T) {
	setupChannelCacheTestDB(t)
	channel := createChannelCacheTestChannel(t, Channel{Name: "corrupt-other-settings", OtherSettings: corruptSettingJSON})
	logs := captureChannelSysLog(t)
	errorLogs := captureChannelSysError(t)
	injected := errors.New("注入的渠道写回失败")
	stop := failChannelUpdates(t, dbstore.DB, injected)

	if setting := channel.GetOtherSettings(); !reflect.DeepEqual(setting, shared.ChannelOtherSettings{}) {
		t.Errorf("settings 损坏时 GetOtherSettings = %+v, want 零值设置", setting)
	}

	requireSysLogMentioning(t, errorLogs, "failed to unmarshal setting", "channel_id="+strconv.Itoa(channel.Id))
	requireSysLogMentioning(t, errorLogs, "failed to save reset other settings", "channel_id="+strconv.Itoa(channel.Id), injected.Error())
	requireSysLogSilentAbout(t, logs, "failed to unmarshal setting")
	if got := storedChannelOtherSettings(t, channel.Id); got != corruptSettingJSON {
		t.Errorf("写回失败后数据库里的 settings = %q, want 原样 %q", got, corruptSettingJSON)
	}

	stop()
	reloaded, err := GetChannelById(channel.Id, true)
	if err != nil {
		t.Fatalf("读回渠道失败: %v", err)
	}
	_ = reloaded.GetOtherSettings()
	if got := storedChannelOtherSettings(t, channel.Id); got != "{}" {
		t.Errorf("排除故障后数据库里的 settings = %q, want {}", got)
	}
	requireSysLogLineCount(t, errorLogs, "failed to save reset other settings", 1)
}

// TestGetNextEnabledKeyReportsPollingIndexSaveFailure 多 Key 渠道按轮询选 key：内存缓存关闭时，
// 选 key 之后把推进后的轮询游标写回数据库；写回失败时选中的 key 照常返回，失败连同渠道主键
// 与原因记进系统错误日志。排除故障后再选，游标写回成功。
func TestGetNextEnabledKeyReportsPollingIndexSaveFailure(t *testing.T) {
	setupChannelCacheTestDB(t)
	useDatabaseChannelInfo(t)
	channel := createChannelCacheTestChannel(t, Channel{
		Name: "polling",
		Key:  "sk-first\nsk-second\nsk-third",
		ChannelInfo: ChannelInfo{
			IsMultiKey:   true,
			MultiKeyMode: constant.MultiKeyModePolling,
		},
	})
	logs := captureChannelSysError(t)
	injected := errors.New("注入的轮询游标写回失败")
	stop := failChannelUpdates(t, dbstore.DB, injected)

	key, index, apiErr := channel.GetNextEnabledKey()

	if apiErr != nil {
		t.Fatalf("游标写回失败时 GetNextEnabledKey 返回错误: %v", apiErr)
	}
	if key != "sk-first" || index != 0 {
		t.Errorf("游标写回失败时选中的 key = %q（下标 %d）, want sk-first（下标 0）", key, index)
	}
	requireSysLogMentioning(t, logs, "failed to save channel info", "channel_id="+strconv.Itoa(channel.Id), injected.Error())

	stop()
	reloaded, err := GetChannelById(channel.Id, true)
	if err != nil {
		t.Fatalf("读回渠道失败: %v", err)
	}
	if reloaded.ChannelInfo.MultiKeyPollingIndex != 0 {
		t.Fatalf("用例前提：数据库里的轮询游标 = %d, want 0", reloaded.ChannelInfo.MultiKeyPollingIndex)
	}
	if key, index, apiErr := reloaded.GetNextEnabledKey(); apiErr != nil || key != "sk-first" || index != 0 {
		t.Fatalf("排除故障后选中的 key = %q（下标 %d，错误 %v）, want sk-first（下标 0）", key, index, apiErr)
	}
	reloaded, err = GetChannelById(channel.Id, true)
	if err != nil {
		t.Fatalf("读回渠道失败: %v", err)
	}
	if got := reloaded.ChannelInfo.MultiKeyPollingIndex; got != 1 {
		t.Errorf("排除故障后数据库里的轮询游标 = %d, want 1", got)
	}
}
