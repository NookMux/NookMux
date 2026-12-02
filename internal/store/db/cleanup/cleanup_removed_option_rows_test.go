package dbcleanup

import (
	"bytes"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/NookMux/NookMux/internal/store/channel"
	"github.com/NookMux/NookMux/internal/store/user"
	"github.com/NookMux/NookMux/pkg/jsonx"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

// 本文件验证聊天广场与第三方多模态转文本两项下线清理里按键删配置行的这一步：下线功能的
// 配置行被删除并记下日志，在用的配置行不动；删除失败时带着配置键返回错误，排在它后面的
// 步骤不再执行；清理完整跑完一次之后留下标记，之后的启动不再触碰数据。

// removedChatPlaygroundOptionKeys 是聊天广场留在 options 表里的配置键。
var removedChatPlaygroundOptionKeys = []string{"Chats", "ChatLink", "ChatLink2"}

// captureSysLog 把 common.SysLog 的输出接到返回的缓冲区，测试结束后复原。
func captureSysLog(t *testing.T) *bytes.Buffer {
	t.Helper()

	var buffer bytes.Buffer
	previous := gin.DefaultWriter
	gin.DefaultWriter = &buffer
	t.Cleanup(func() { gin.DefaultWriter = previous })
	return &buffer
}

// openChatPlaygroundCleanupDB 建出 options 与 users 表，写入聊天广场的三个配置键、一行在用
// 配置，以及两个用户：一个的 setting 里带 sidebar_modules，另一个不带。
func openChatPlaygroundCleanupDB(t *testing.T) *gorm.DB {
	t.Helper()

	handle := openOptionsTestDB(t, true)
	if err := handle.AutoMigrate(&userstore.User{}); err != nil {
		t.Fatalf("建 users 表失败: %v", err)
	}
	createOptionRows(t, handle, append(slices.Clone(removedChatPlaygroundOptionKeys), "Notice")...)
	insertRow(t, handle, "users", map[string]any{
		"username": "with-sidebar", "password": "placeholder",
		"setting": "{\"sidebar_modules\":[\"chat\"],\"quota_display_type\":\"tokens\"}",
	})
	insertRow(t, handle, "users", map[string]any{
		"username": "without-sidebar", "password": "placeholder",
		"setting": "{\"quota_display_type\":\"tokens\"}",
	})
	return handle
}

// assertChatPlaygroundCleaned 断言聊天广场的配置行已删除、在用配置行不动、两个用户的 setting
// 都不再带 sidebar_modules，options 表里只留下在用配置行与一次性迁移标记。
func assertChatPlaygroundCleaned(t *testing.T, handle *gorm.DB) {
	t.Helper()

	assertOptionRowsExact(t, map[string]string{"Notice": "value:Notice", markerRemovedChatPlayground: "true"})
	for username, want := range map[string]string{
		"with-sidebar":    "{\"quota_display_type\":\"tokens\"}",
		"without-sidebar": "{\"quota_display_type\":\"tokens\"}",
	} {
		if got := loadValue(t, handle, "users", "setting", "username", username); got != want {
			t.Errorf("清理之后用户 %s 的 setting = %v, want %s", username, got, want)
		}
	}
}

// TestCleanupRemovedChatPlaygroundDataRemovesOptionRows 聊天广场的三个配置行被删除并逐个记下
// 日志，在用的配置行不动；用户的 sidebar_modules 同步清掉。清理完整跑完之后留下标记，再次
// 执行不发出任何写语句。成功路径不输出 SysError。
func TestCleanupRemovedChatPlaygroundDataRemovesOptionRows(t *testing.T) {
	handle := openChatPlaygroundCleanupDB(t)
	logs := captureSysLog(t)
	errors := captureSysError(t)

	if err := CleanupRemovedChatPlaygroundData(); err != nil {
		t.Fatalf("CleanupRemovedChatPlaygroundData 失败: %v", err)
	}
	assertChatPlaygroundCleaned(t, handle)
	for _, key := range removedChatPlaygroundOptionKeys {
		if !strings.Contains(logs.String(), "removed obsolete option: "+key+" ") {
			t.Errorf("删除配置行 %s 时没有记下日志，得到: %q", key, logs.String())
		}
	}

	writes := countWrites(t, handle)
	if err := CleanupRemovedChatPlaygroundData(); err != nil {
		t.Fatalf("标记已在时 CleanupRemovedChatPlaygroundData 失败: %v", err)
	}
	if got := writes(); got != 0 {
		t.Errorf("标记已在时清理发出了 %d 条写语句, want 0", got)
	}
	assertNoSysError(t, errors)
}

// TestCleanupRemovedChatPlaygroundDataReturnsDeleteError 删除配置行失败时清理返回带着配置键与
// 数据库错误本身的错误：排在它后面的配置行与用户 setting 的清理都没有执行，也不留下标记；
// 故障解除之后再执行即可完成。
func TestCleanupRemovedChatPlaygroundDataReturnsDeleteError(t *testing.T) {
	handle := openChatPlaygroundCleanupDB(t)
	errors := captureSysError(t)
	stop := failDeletes(t, handle, deleteOfOptionRow("ChatLink"))

	requireFaultError(t, CleanupRemovedChatPlaygroundData(), "ChatLink")
	// 出错即停：排在它前面的配置行已删，它自己与后面的都还在，用户 setting 没动。
	assertOptionRows(t, []string{"ChatLink", "ChatLink2", "Notice"})
	if got := loadValue(t, handle, "users", "setting", "username", "with-sidebar"); !strings.Contains(got.(string), "sidebar_modules") {
		t.Errorf("删除失败后用户 with-sidebar 的 setting 被改成了 %v", got)
	}
	if _, ok := loadOptionRows(t)[markerRemovedChatPlayground]; ok {
		t.Error("清理没有跑完却留下了标记")
	}
	assertNoSysError(t, errors)

	stop()
	if err := CleanupRemovedChatPlaygroundData(); err != nil {
		t.Fatalf("故障解除后 CleanupRemovedChatPlaygroundData 失败: %v", err)
	}
	assertChatPlaygroundCleaned(t, handle)
}

// openMultimodalCleanupDB 建出 options 与 channels 表，写入两个第三方多模态转文本的配置键、
// 一行在用配置，以及一个 settings 里还带着旧开关的渠道。
func openMultimodalCleanupDB(t *testing.T) *gorm.DB {
	t.Helper()

	handle := openOptionsTestDB(t, true)
	if err := handle.AutoMigrate(&channelstore.Channel{}); err != nil {
		t.Fatalf("建 channels 表失败: %v", err)
	}
	createOptionRows(t, handle, removedThirdPartyMultimodalOptionKeys[0], removedThirdPartyMultimodalOptionKeys[1], "Notice")
	insertRow(t, handle, "channels", map[string]any{
		"type": 1, "settings": "{\"image_auto_convert_to_url\":true,\"keep\":1}",
	})
	return handle
}

// channelSettings 读回 id 为 1 的渠道的 settings 并解析成对象。
func channelSettings(t *testing.T, handle *gorm.DB) map[string]any {
	t.Helper()

	var settings map[string]any
	if err := jsonx.Unmarshal([]byte(loadValue(t, handle, "channels", "settings", "id", int64(1)).(string)), &settings); err != nil {
		t.Fatalf("解析渠道 settings 失败: %v", err)
	}
	return settings
}

// assertMultimodalCleaned 断言第三方多模态转文本的配置行已删除、在用配置行不动，渠道 settings
// 里的旧开关换成了 MCP URL 模式，options 表里只留下在用配置行与一次性迁移标记。
func assertMultimodalCleaned(t *testing.T, handle *gorm.DB) {
	t.Helper()

	assertOptionRowsExact(t, map[string]string{"Notice": "value:Notice", markerRemovedMultimodalTextMode: "true"})
	if settings := channelSettings(t, handle); !maps.Equal(settings, map[string]any{"keep": float64(1), "image_auto_convert_to_url_mode": "mcp"}) {
		t.Errorf("清理之后渠道的 settings = %v", settings)
	}
}

// TestCleanupRemovedMultimodalTextModeRemovesOptionRows 第三方多模态转文本的配置行被删除并逐个
// 记下日志，在用的配置行不动；渠道 settings 归一到 MCP URL 模式。清理完整跑完之后留下标记，
// 再次执行不发出任何写语句。成功路径不输出 SysError。
func TestCleanupRemovedMultimodalTextModeRemovesOptionRows(t *testing.T) {
	handle := openMultimodalCleanupDB(t)
	logs := captureSysLog(t)
	errors := captureSysError(t)

	if err := CleanupRemovedMultimodalTextMode(); err != nil {
		t.Fatalf("CleanupRemovedMultimodalTextMode 失败: %v", err)
	}
	assertMultimodalCleaned(t, handle)
	for _, key := range removedThirdPartyMultimodalOptionKeys[:2] {
		if !strings.Contains(logs.String(), "removed obsolete option: "+key+" ") {
			t.Errorf("删除配置行 %s 时没有记下日志，得到: %q", key, logs.String())
		}
	}

	writes := countWrites(t, handle)
	if err := CleanupRemovedMultimodalTextMode(); err != nil {
		t.Fatalf("标记已在时 CleanupRemovedMultimodalTextMode 失败: %v", err)
	}
	if got := writes(); got != 0 {
		t.Errorf("标记已在时清理发出了 %d 条写语句, want 0", got)
	}
	assertNoSysError(t, errors)
}

// TestCleanupRemovedMultimodalTextModeReturnsDeleteError 删除配置行失败时清理返回带着配置键与
// 数据库错误本身的错误：排在它后面的配置行与渠道 settings 的归一都没有执行，也不留下标记；
// 故障解除之后再执行即可完成。
func TestCleanupRemovedMultimodalTextModeReturnsDeleteError(t *testing.T) {
	handle := openMultimodalCleanupDB(t)
	errors := captureSysError(t)
	removed := removedThirdPartyMultimodalOptionKeys
	stop := failDeletes(t, handle, deleteOfOptionRow(removed[1]))

	requireFaultError(t, CleanupRemovedMultimodalTextMode(), removed[1])
	// 出错即停：排在它前面的配置行已删，它自己、后面的配置行与渠道 settings 都没动。
	assertOptionRows(t, []string{removed[1], "Notice"})
	if settings := channelSettings(t, handle); settings["image_auto_convert_to_url"] != true {
		t.Errorf("删除失败后渠道的 settings 被改成了 %v", settings)
	}
	if _, ok := loadOptionRows(t)[markerRemovedMultimodalTextMode]; ok {
		t.Error("清理没有跑完却留下了标记")
	}
	assertNoSysError(t, errors)

	stop()
	if err := CleanupRemovedMultimodalTextMode(); err != nil {
		t.Fatalf("故障解除后 CleanupRemovedMultimodalTextMode 失败: %v", err)
	}
	assertMultimodalCleaned(t, handle)
}
