package dbcleanup

import (
	"database/sql"
	"slices"
	"strings"
	"testing"

	"gorm.io/gorm"
)

// 本文件验证带一次性迁移标记的清理在标记出错时的行为：标记读取失败时清理不执行，直接返回
// 错误——读取失败不代表没有做过，照常执行会把只该完整跑一次的清理再跑一遍；标记落库失败
// 同样返回错误，由调用方终止迁移。两种情况都不输出 SysError。
// marker_failure_live_test.go 在真实库上验证同样的行为，并共用这里的故障注入。

// failQueries 让 match 命中的读取语句在执行前失败，其余语句不受影响。
func failQueries(t *testing.T, handle *gorm.DB, match func(*gorm.DB) bool) (stop func()) {
	t.Helper()

	queries := handle.Callback().Query()
	return injectFault(t, callbackSlot{add: queries.Before("gorm:query").Register, remove: queries.Remove}, match)
}

// failCreates 让 match 命中的插入语句在执行前失败，其余语句不受影响。
func failCreates(t *testing.T, handle *gorm.DB, match func(*gorm.DB) bool) (stop func()) {
	t.Helper()

	creates := handle.Callback().Create()
	return injectFault(t, callbackSlot{add: creates.Before("gorm:create").Register, remove: creates.Remove}, match)
}

// statementsOnTable 判定一条语句作用在 table 上。
func statementsOnTable(table string) func(*gorm.DB) bool {
	return func(tx *gorm.DB) bool {
		return tx.Statement.Table == table
	}
}

// assertMarkerRowAbsent 断言 options 表里没有 marker 这一行。
func assertMarkerRowAbsent(t *testing.T, marker string) {
	t.Helper()

	if _, ok := loadOptionRows(t)[marker]; ok {
		t.Errorf("options 表里不应有标记 %s", marker)
	}
}

// assertMarkerRowPresent 断言 options 表里有 marker 这一行。
func assertMarkerRowPresent(t *testing.T, marker string) {
	t.Helper()

	if _, ok := loadOptionRows(t)[marker]; !ok {
		t.Errorf("options 表里缺少标记 %s", marker)
	}
}

// loadText 读回 table 里 whereColumn 等于 matched 的那一行的 column 列，按文本返回。各库驱动
// 把文本列读出来的类型不同（字符串或字节切片），这里统一成字符串，内存库与真实库读法一致。
func loadText(t *testing.T, handle *gorm.DB, table, column, whereColumn string, matched any) string {
	t.Helper()

	var value sql.NullString
	if err := handle.Table(table).Select(column).Where(whereColumn+" = ?", matched).Row().Scan(&value); err != nil {
		t.Fatalf("读回表 %s 里 %s = %v 的 %s 列失败: %v", table, whereColumn, matched, column, err)
	}
	return value.String
}

// assertSidebarModulesKept 断言用户 with-sidebar 的 setting 仍带着 sidebar_modules。
func assertSidebarModulesKept(t *testing.T, handle *gorm.DB) {
	t.Helper()

	setting := loadText(t, handle, "users", "setting", "username", "with-sidebar")
	if !strings.Contains(setting, "sidebar_modules") {
		t.Errorf("用户 with-sidebar 的 setting 被改成了 %s, want 仍带着 sidebar_modules", setting)
	}
}

// TestCleanupRemovedChatPlaygroundDataStopsWhenMarkerReadFails 标记读取失败时聊天广场的清理不
// 执行：返回带着注入错误与标记名的错误，下线功能的配置行与用户 setting 都原样不动，也不输出
// SysError；排除故障后再执行，清理走完并落下标记。
func TestCleanupRemovedChatPlaygroundDataStopsWhenMarkerReadFails(t *testing.T) {
	handle := openChatPlaygroundCleanupDB(t)
	logs := captureSysError(t)
	stop := failQueries(t, handle, statementsOnTable("options"))

	requireFaultError(t, CleanupRemovedChatPlaygroundData(), markerRemovedChatPlayground)
	assertSidebarModulesKept(t, handle)
	assertNoSysError(t, logs)

	stop()
	// 标记读取失败的那一次执行没有动任何一行：三个配置行都还在，也没有落下标记。
	assertOptionRows(t, append(slices.Clone(removedChatPlaygroundOptionKeys), "Notice"))
	assertMarkerRowAbsent(t, markerRemovedChatPlayground)
	if err := CleanupRemovedChatPlaygroundData(); err != nil {
		t.Fatalf("故障解除后 CleanupRemovedChatPlaygroundData 失败: %v", err)
	}
	assertChatPlaygroundCleaned(t, handle)
	assertNoSysError(t, logs)
}

// TestCleanupRemovedChatPlaygroundDataReturnsMarkerWriteError 标记落库失败时清理返回带着注入错误
// 与标记名的错误：这次执行里配置行已删除、用户 setting 已清理，标记没有落下，也不输出
// SysError；排除故障后再执行，清理跑完并留下标记。
func TestCleanupRemovedChatPlaygroundDataReturnsMarkerWriteError(t *testing.T) {
	handle := openChatPlaygroundCleanupDB(t)
	logs := captureSysError(t)
	stop := failCreates(t, handle, statementsOnTable("options"))

	requireFaultError(t, CleanupRemovedChatPlaygroundData(), markerRemovedChatPlayground)
	assertOptionRows(t, []string{"Notice"})
	if setting := loadText(t, handle, "users", "setting", "username", "with-sidebar"); strings.Contains(setting, "sidebar_modules") {
		t.Errorf("标记落库之前用户 setting 应已清理，仍带着 sidebar_modules: %s", setting)
	}
	assertMarkerRowAbsent(t, markerRemovedChatPlayground)
	assertNoSysError(t, logs)

	stop()
	if err := CleanupRemovedChatPlaygroundData(); err != nil {
		t.Fatalf("故障解除后 CleanupRemovedChatPlaygroundData 失败: %v", err)
	}
	assertChatPlaygroundCleaned(t, handle)
	assertNoSysError(t, logs)
}

// TestCleanupRemovedMultimodalTextModeStopsWhenMarkerReadFails 标记读取失败时第三方多模态转文本
// 的清理不执行：返回带着注入错误与标记名的错误，下线功能的配置行与渠道 settings 都原样不动，
// 也不输出 SysError；排除故障后再执行，清理走完并落下标记。
func TestCleanupRemovedMultimodalTextModeStopsWhenMarkerReadFails(t *testing.T) {
	handle := openMultimodalCleanupDB(t)
	logs := captureSysError(t)
	stop := failQueries(t, handle, statementsOnTable("options"))

	requireFaultError(t, CleanupRemovedMultimodalTextMode(), markerRemovedMultimodalTextMode)
	if settings := channelSettings(t, handle); settings["image_auto_convert_to_url"] != true {
		t.Errorf("标记读取失败时不应清理渠道 settings，被改成了 %v", settings)
	}
	assertNoSysError(t, logs)

	stop()
	// 标记读取失败的那一次执行没有动任何一行：两个配置行都还在，也没有落下标记。
	assertOptionRows(t, append(slices.Clone(removedThirdPartyMultimodalOptionKeys[:2]), "Notice"))
	assertMarkerRowAbsent(t, markerRemovedMultimodalTextMode)
	if err := CleanupRemovedMultimodalTextMode(); err != nil {
		t.Fatalf("故障解除后 CleanupRemovedMultimodalTextMode 失败: %v", err)
	}
	assertMultimodalCleaned(t, handle)
	assertNoSysError(t, logs)
}

// TestCleanupRemovedMultimodalTextModeReturnsMarkerWriteError 标记落库失败时清理返回带着注入错误
// 与标记名的错误：这次执行里配置行已删除、渠道 settings 已归一，标记没有落下，也不输出
// SysError；排除故障后再执行，清理跑完并留下标记。
func TestCleanupRemovedMultimodalTextModeReturnsMarkerWriteError(t *testing.T) {
	handle := openMultimodalCleanupDB(t)
	logs := captureSysError(t)
	stop := failCreates(t, handle, statementsOnTable("options"))

	requireFaultError(t, CleanupRemovedMultimodalTextMode(), markerRemovedMultimodalTextMode)
	assertOptionRows(t, []string{"Notice"})
	if settings := channelSettings(t, handle); settings["image_auto_convert_to_url"] == true {
		t.Errorf("标记落库之前渠道 settings 应已归一，仍带着旧开关: %v", settings)
	}
	assertMarkerRowAbsent(t, markerRemovedMultimodalTextMode)
	assertNoSysError(t, logs)

	stop()
	if err := CleanupRemovedMultimodalTextMode(); err != nil {
		t.Fatalf("故障解除后 CleanupRemovedMultimodalTextMode 失败: %v", err)
	}
	assertMultimodalCleaned(t, handle)
	assertNoSysError(t, logs)
}
