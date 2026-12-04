package dbmigrate

import (
	"slices"
	"strings"
	"testing"

	"github.com/NookMux/NookMux/internal/common"
	"github.com/NookMux/NookMux/internal/store/channel"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	"github.com/NookMux/NookMux/internal/store/option"
	"github.com/NookMux/NookMux/internal/store/storetest"
	"github.com/NookMux/NookMux/internal/store/user"
	"github.com/NookMux/NookMux/pkg/jsonx"
	"gorm.io/gorm"
)

// 本文件在真实库上验证聊天广场与第三方多模态转文本两个数据版本在启动路径上的一次性迁移标记出错时的行为，
// 共用 cleanup_marker_failure_test.go 的断言：标记读取失败时清理不执行，直接返回错误；标记落库失败同样返回
// 错误。两种情况都不输出 SysError，排除故障后再执行即可完成。

// openCleanupLiveDB 让接下来的清理面对一个空的真实库：按生产方式打开当前库，建出 options、
// users、channels 三张表并交给 dbstore.DB。测试结束时关闭并复原。
func openCleanupLiveDB(t *testing.T) *gorm.DB {
	t.Helper()

	storetest.Boot(t)
	handle, err := dbstore.ChooseDB("SQL_DSN", false)
	if err != nil {
		t.Fatalf("按生产方式打开主库失败: %v", err)
	}
	previous := dbstore.DB
	dbstore.DB = handle
	t.Cleanup(func() {
		if sqlDB, err := handle.SQLDB(); err == nil {
			if err := sqlDB.Close(); err != nil {
				t.Errorf("关闭主库连接失败: %v", err)
			}
		}
		dbstore.DB = previous
	})
	if err := handle.AutoMigrate(&optionstore.Option{}, &userstore.User{}, &channelstore.Channel{}); err != nil {
		t.Fatalf("建出 options、users、channels 表失败: %v", err)
	}
	return handle.DB
}

// markerDependentCleanup 描述一项带一次性迁移标记的清理，以及观察它有没有执行的位置。
type markerDependentCleanup struct {
	name   string
	marker string
	// seed 按下线功能还在时的样子准备库。
	seed func(t *testing.T, handle *gorm.DB)
	// keptRows 是清理之前的全部配置行：下线功能的配置行与一行在用配置。
	keptRows []string
	run      func() error
	// assertWorkIntact 断言配置行之外该由清理改动的数据还没有被改动。
	assertWorkIntact func(t *testing.T, handle *gorm.DB)
	// assertWorkDone 断言清理的工作已经做完：下线功能的配置行删除、其余数据归一。不看标记，
	// 标记在工作做完之后才写。
	assertWorkDone func(t *testing.T, handle *gorm.DB)
}

// seedChatPlaygroundCleanup 写入聊天广场的三个配置键、一行在用配置，以及两个用户：一个的
// setting 里带 sidebar_modules，另一个不带。
func seedChatPlaygroundCleanup(t *testing.T, handle *gorm.DB) {
	t.Helper()

	createOptionRows(t, handle, append(slices.Clone(removedChatPlaygroundOptionKeys), "Notice")...)
	insertLegacyRow(t, handle, "users", map[string]any{
		"username": "with-sidebar", "password": "placeholder",
		"setting": `{"sidebar_modules":["chat"],"quota_display_type":"tokens"}`,
	})
	insertLegacyRow(t, handle, "users", map[string]any{
		"username": "without-sidebar", "password": "placeholder",
		"setting": `{"quota_display_type":"tokens"}`,
	})
}

// assertObsoleteOptionsRemoved 断言 obsolete 列出的配置行都已删除，在用配置行 Notice 连同取值
// 原样保留。表里是否有别处的行（例如一次性迁移标记）不在此断言。
func assertObsoleteOptionsRemoved(t *testing.T, obsolete []string) {
	t.Helper()

	rows := loadOptionRows(t)
	for _, key := range obsolete {
		if _, ok := rows[key]; ok {
			t.Errorf("清理之后下线功能的配置行 %s 仍在 options 表里", key)
		}
	}
	if rows["Notice"] != "value:Notice" {
		t.Errorf("清理之后在用配置行 Notice = %q, want 原样 value:Notice", rows["Notice"])
	}
}

// assertChatPlaygroundWorkDone 断言聊天广场的三个配置行已删除、在用配置行不动、两个用户的
// setting 里都不再带 sidebar_modules。
func assertChatPlaygroundWorkDone(t *testing.T, handle *gorm.DB) {
	t.Helper()

	assertObsoleteOptionsRemoved(t, removedChatPlaygroundOptionKeys)
	for _, username := range []string{"with-sidebar", "without-sidebar"} {
		setting := loadText(t, handle, "users", "setting", "username", username)
		if strings.Contains(setting, "sidebar_modules") {
			t.Errorf("清理之后用户 %s 的 setting 仍带着 sidebar_modules: %s", username, setting)
		}
	}
}

// seedMultimodalCleanup 写入第三方多模态转文本的七个配置键、一行在用配置，以及一个 settings 里
// 还带着旧开关的渠道。
func seedMultimodalCleanup(t *testing.T, handle *gorm.DB) {
	t.Helper()

	createOptionRows(t, handle, append(slices.Clone(removedThirdPartyMultimodalOptionKeys), "Notice")...)
	insertLegacyRow(t, handle, "channels", map[string]any{
		"type": 1, "key": "sk-legacy-multimodal", "name": "legacy-multimodal", "status": common.ChannelStatusEnabled,
		"models": "gpt-4o", "group": "default", "priority": 0, "weight": 1, "base_url": "http://127.0.0.1:1",
		"settings": `{"image_auto_convert_to_url":true,"keep":1}`,
	})
}

// liveChannelSettings 读回 id 为 1 的渠道的 settings 并解析成对象。
func liveChannelSettings(t *testing.T, handle *gorm.DB) map[string]any {
	t.Helper()

	var settings map[string]any
	if err := jsonx.Unmarshal([]byte(loadText(t, handle, "channels", "settings", "id", int64(1))), &settings); err != nil {
		t.Fatalf("解析渠道 settings 失败: %v", err)
	}
	return settings
}

// assertMultimodalWorkDone 断言第三方多模态转文本的七个配置行已删除、在用配置行不动，渠道
// settings 里的旧开关换成了 MCP URL 模式。
func assertMultimodalWorkDone(t *testing.T, handle *gorm.DB) {
	t.Helper()

	assertObsoleteOptionsRemoved(t, removedThirdPartyMultimodalOptionKeys)
	settings := liveChannelSettings(t, handle)
	if _, kept := settings["image_auto_convert_to_url"]; kept || settings["image_auto_convert_to_url_mode"] != "mcp" {
		t.Errorf("清理之后渠道的 settings = %v, want 旧开关换成 MCP URL 模式", settings)
	}
}

// markerDependentCleanups 列出聊天广场与第三方多模态转文本两个带一次性迁移标记的数据版本。
func markerDependentCleanups() []markerDependentCleanup {
	chatPlayground := markerDependentCleanup{
		name:     "聊天广场清理",
		marker:   markerRemovedChatPlayground,
		keptRows: append(slices.Clone(removedChatPlaygroundOptionKeys), "Notice"),
		run:      CleanupRemovedChatPlaygroundData,
		seed:     seedChatPlaygroundCleanup,
		assertWorkIntact: func(t *testing.T, handle *gorm.DB) {
			t.Helper()

			assertSidebarModulesKept(t, handle)
		},
		assertWorkDone: assertChatPlaygroundWorkDone,
	}
	multimodal := markerDependentCleanup{
		name:     "第三方多模态转文本清理",
		marker:   markerRemovedMultimodalTextMode,
		keptRows: append(slices.Clone(removedThirdPartyMultimodalOptionKeys), "Notice"),
		run:      CleanupRemovedMultimodalTextMode,
		seed:     seedMultimodalCleanup,
		assertWorkIntact: func(t *testing.T, handle *gorm.DB) {
			t.Helper()

			if settings := liveChannelSettings(t, handle); settings["image_auto_convert_to_url"] != true {
				t.Errorf("清理没有执行时渠道 settings 被改成了 %v", settings)
			}
		},
		assertWorkDone: assertMultimodalWorkDone,
	}
	return []markerDependentCleanup{chatPlayground, multimodal}
}

// TestLiveCleanupStopsWhenMarkerReadFails 标记读取失败时清理不执行：返回带着注入错误与标记名的
// 错误，下线功能的配置行与该由清理改动的数据都原样不动，也不输出 SysError；排除故障后再执行，
// 清理跑完并留下标记。
func TestLiveCleanupStopsWhenMarkerReadFails(t *testing.T) {
	for _, cleanup := range markerDependentCleanups() {
		t.Run(cleanup.name, func(t *testing.T) {
			handle := openCleanupLiveDB(t)
			cleanup.seed(t, handle)
			logs := captureMigrateSysError(t)
			stop := failQueriesOfTable(t, handle, "options", errFaultInjected)

			requireFaultError(t, cleanup.run(), cleanup.marker)
			cleanup.assertWorkIntact(t, handle)
			assertNoSysError(t, logs)

			stop()
			// 标记读取失败的那一次执行没有删除任何配置行，也没有落下标记。
			assertOptionRows(t, cleanup.keptRows)
			assertMarkerRowAbsent(t, cleanup.marker)

			if err := cleanup.run(); err != nil {
				t.Fatalf("故障解除后清理失败: %v", err)
			}
			cleanup.assertWorkDone(t, handle)
			assertMarkerRowPresent(t, cleanup.marker)
			assertNoSysError(t, logs)
		})
	}
}

// TestLiveCleanupReturnsMarkerWriteError 标记落库失败时清理返回带着注入错误与标记名的错误：这次
// 执行里配置行已删除、其余数据已归一，标记没有落下，也不输出 SysError；排除故障后再执行，清理
// 跑完并留下标记。
func TestLiveCleanupReturnsMarkerWriteError(t *testing.T) {
	for _, cleanup := range markerDependentCleanups() {
		t.Run(cleanup.name, func(t *testing.T) {
			handle := openCleanupLiveDB(t)
			cleanup.seed(t, handle)
			logs := captureMigrateSysError(t)
			stop := failCreatesOfTable(t, handle, "options", errFaultInjected)

			requireFaultError(t, cleanup.run(), cleanup.marker)
			cleanup.assertWorkDone(t, handle)
			assertMarkerRowAbsent(t, cleanup.marker)
			assertNoSysError(t, logs)

			stop()
			if err := cleanup.run(); err != nil {
				t.Fatalf("故障解除后清理失败: %v", err)
			}
			cleanup.assertWorkDone(t, handle)
			assertMarkerRowPresent(t, cleanup.marker)
			assertNoSysError(t, logs)
		})
	}
}
