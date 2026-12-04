package dbmigrate

import (
	"bytes"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/NookMux/NookMux/internal/store/channel"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	"github.com/NookMux/NookMux/internal/store/dialect"
	"github.com/NookMux/NookMux/internal/store/option"
	"github.com/NookMux/NookMux/internal/store/user"
	"github.com/NookMux/NookMux/pkg/jsonx"
	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// 本文件验证聊天广场与第三方多模态转文本两项数据版本里按键删配置行的这一步：下线功能的
// 配置行被删除并记下日志，在用的配置行不动；删除失败时带着配置键返回错误，排在它后面的
// 步骤不再执行；清理完整跑完一次之后留下标记，之后的启动不再触碰数据。本文件还放着这两个
// 数据版本的用例共用的准备与断言。

// errFaultInjected 是故障注入让语句失败时返回的错误。
var errFaultInjected = errors.New("注入的数据库错误")

var faultSequence atomic.Int64

// callbackSlot 是某一类语句的回调挂载点。
type callbackSlot struct {
	add    func(name string, fn func(*gorm.DB)) error
	remove func(name string) error
}

// injectFault 让 match 命中的语句在执行前即以 errFaultInjected 失败，返回的函数撤销注入，
// 测试结束时也会撤销。
func injectFault(t *testing.T, slot callbackSlot, match func(*gorm.DB) bool) (stop func()) {
	t.Helper()

	name := fmt.Sprintf("test:fault_%d", faultSequence.Add(1))
	if err := slot.add(name, func(tx *gorm.DB) {
		if match(tx) {
			_ = tx.AddError(errFaultInjected)
		}
	}); err != nil {
		t.Fatalf("注册故障注入回调失败: %v", err)
	}
	var once sync.Once
	stop = func() {
		once.Do(func() {
			if err := slot.remove(name); err != nil {
				t.Errorf("移除故障注入回调失败: %v", err)
			}
		})
	}
	t.Cleanup(stop)
	return stop
}

// failDeletes 让 match 命中的删除语句在执行前失败，其余语句不受影响。
func failDeletes(t *testing.T, handle *gorm.DB, match func(*gorm.DB) bool) (stop func()) {
	t.Helper()

	deletes := handle.Callback().Delete()
	return injectFault(t, callbackSlot{add: deletes.Before("gorm:delete").Register, remove: deletes.Remove}, match)
}

// deleteOfOptionRow 判定一条删除语句删的是配置键 key 所在的行（按键逐行删除的写法）。
func deleteOfOptionRow(key string) func(*gorm.DB) bool {
	return func(tx *gorm.DB) bool {
		return whereEqualsOptionKey(tx, key)
	}
}

// whereEqualsOptionKey 判定一条语句的条件是 options 表里 key 等于 key 的那一行：写成 key 列的
// 等值比较，或者写成只含这一个键的 IN 列表（optionstore.DeleteOptionsTx 按键删除的写法）。
func whereEqualsOptionKey(tx *gorm.DB, key string) bool {
	if tx.Statement.Table != "options" {
		return false
	}
	where, ok := tx.Statement.Clauses["WHERE"].Expression.(clause.Where)
	if !ok || len(where.Exprs) != 1 {
		return false
	}
	switch condition := where.Exprs[0].(type) {
	case clause.Eq:
		return condition.Value == key
	case clause.IN:
		return len(condition.Values) == 1 && condition.Values[0] == key
	}
	return false
}

// countWrites 统计 handle 上发出的写语句：create、update、delete 三类回调与原生 Exec。
// 返回的函数给出到目前为止的计数。
func countWrites(t *testing.T, handle *gorm.DB) func() int64 {
	t.Helper()

	var count atomic.Int64
	callbacks := handle.Callback()
	slots := []callbackSlot{
		{add: callbacks.Raw().Before("gorm:raw").Register, remove: callbacks.Raw().Remove},
		{add: callbacks.Create().Before("gorm:create").Register, remove: callbacks.Create().Remove},
		{add: callbacks.Update().Before("gorm:update").Register, remove: callbacks.Update().Remove},
		{add: callbacks.Delete().Before("gorm:delete").Register, remove: callbacks.Delete().Remove},
	}
	for i, slot := range slots {
		name := fmt.Sprintf("test:count_%d_%d", faultSequence.Add(1), i)
		if err := slot.add(name, func(*gorm.DB) { count.Add(1) }); err != nil {
			t.Fatalf("注册语句计数回调失败: %v", err)
		}
		t.Cleanup(func() {
			if err := slot.remove(name); err != nil {
				t.Errorf("移除语句计数回调失败: %v", err)
			}
		})
	}
	return count.Load
}

// requireFaultError 断言 err 带着注入的数据库错误，并且提到了 mention 指出的配置键或迁移标记。
func requireFaultError(t *testing.T, err error, mention string) {
	t.Helper()

	if !errors.Is(err, errFaultInjected) {
		t.Fatalf("应返回带注入错误的错误，得到 %v", err)
	}
	if !strings.Contains(err.Error(), mention) {
		t.Errorf("错误 %q 应提到 %s", err.Error(), mention)
	}
}

// openOptionsTestDB 建一个内存 SQLite 库并让 dbstore.DB 指向它，测试结束后关闭并复原。
// migrateOptions 为真时建好 options 表。
func openOptionsTestDB(t *testing.T, migrateOptions bool) *gorm.DB {
	t.Helper()
	handle, err := gorm.Open(sqlite.Open(fmt.Sprintf("file:%s?mode=memory&cache=shared", t.Name())), &gorm.Config{})
	if err != nil {
		t.Fatalf("打开内存 SQLite 库失败: %v", err)
	}
	if migrateOptions {
		if err := handle.AutoMigrate(&optionstore.Option{}); err != nil {
			t.Fatalf("建 options 表失败: %v", err)
		}
	}
	previousDB := dbstore.DB
	dbstore.DB = dbstore.NewHandle(handle, dialect.SQLite)
	t.Cleanup(func() {
		if sqlDB, err := handle.DB(); err == nil {
			_ = sqlDB.Close()
		}
		dbstore.DB = previousDB
	})
	return handle
}

// createOptionRows 以 map 行写入 keys 列出的配置项，取值写成 value:<键>。
func createOptionRows(t *testing.T, handle *gorm.DB, keys ...string) {
	t.Helper()

	for _, key := range keys {
		createOptionRow(t, handle, key, "value:"+key)
	}
}

// loadOptionRows 读回 options 表的全部行。
func loadOptionRows(t *testing.T) map[string]string {
	t.Helper()
	return loadOptionValues(t)
}

// assertOptionRowsExact 断言 options 表里恰好是 want 列出的配置行（键 → 取值），没有别的行。
func assertOptionRowsExact(t *testing.T, want map[string]string) {
	t.Helper()

	got := loadOptionRows(t)
	if !maps.Equal(got, want) {
		t.Errorf("options 表的行 = %v, want %v", got, want)
	}
}

// assertOptionRows 断言 options 表里恰好是 wantKept 的全部行，取值为写入时的
// value:<键>。
func assertOptionRows(t *testing.T, wantKept []string) {
	t.Helper()

	got := loadOptionRows(t)
	for _, key := range wantKept {
		if value := got[key]; value != "value:"+key {
			t.Errorf("键 %s = %q, want %q", key, value, "value:"+key)
		}
	}
	if len(got) != len(wantKept) {
		t.Errorf("options 表共 %d 行, want %d 行", len(got), len(wantKept))
	}
}

// loadValue 读回 table 里 whereColumn 等于 matched 的那一行的 column 列。
func loadValue(t *testing.T, handle *gorm.DB, table, column, whereColumn string, matched any) any {
	t.Helper()

	var values []any
	if err := handle.Table(table).Where(whereColumn+" = ?", matched).Pluck(column, &values).Error; err != nil {
		t.Fatalf("读回表 %s 的 %s 失败: %v", table, column, err)
	}
	if len(values) != 1 {
		t.Fatalf("表 %s 里 %s = %v 的行数 = %d, want 1", table, whereColumn, matched, len(values))
	}
	return values[0]
}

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
	insertLegacyRow(t, handle, "users", map[string]any{
		"username": "with-sidebar", "password": "placeholder",
		"setting": "{\"sidebar_modules\":[\"chat\"],\"quota_display_type\":\"tokens\"}",
	})
	insertLegacyRow(t, handle, "users", map[string]any{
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
	errors := captureMigrateSysError(t)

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
	errors := captureMigrateSysError(t)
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
	insertLegacyRow(t, handle, "channels", map[string]any{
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
	errors := captureMigrateSysError(t)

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
	errors := captureMigrateSysError(t)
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

// optionDeleteCondition 描述一条 options 表删除语句的条件：写成 key 列的等值比较或只含一个键的
// IN 列表时给出「写法:键」，其余形态记为 other。
func optionDeleteCondition(tx *gorm.DB) string {
	where, ok := tx.Statement.Clauses["WHERE"].Expression.(clause.Where)
	if !ok || len(where.Exprs) != 1 {
		return "other"
	}
	switch condition := where.Exprs[0].(type) {
	case clause.Eq:
		return "eq:" + fmt.Sprint(condition.Value)
	case clause.IN:
		if len(condition.Values) != 1 {
			return "other"
		}
		return "in:" + fmt.Sprint(condition.Values[0])
	}
	return "other"
}

// recordOptionKeyDeletes 记录 handle 上对 options 表发出的每一条删除语句及其条件写法。
func recordOptionKeyDeletes(t *testing.T, handle *gorm.DB) func() []string {
	t.Helper()

	var conditions []string
	name := fmt.Sprintf("test:record_option_deletes_%d", faultSequence.Add(1))
	if err := handle.Callback().Delete().Before("gorm:delete").Register(name, func(tx *gorm.DB) {
		if tx.Statement.Table == "options" {
			conditions = append(conditions, optionDeleteCondition(tx))
		}
	}); err != nil {
		t.Fatalf("注册删除语句记录回调失败: %v", err)
	}
	t.Cleanup(func() {
		if err := handle.Callback().Delete().Remove(name); err != nil {
			t.Errorf("移除删除语句记录回调失败: %v", err)
		}
	})
	return func() []string { return slices.Clone(conditions) }
}

// inListDeletes 给出 keys 各自经 optionstore.DeleteOptionsTx 删除时删除语句的条件写法，按键名排序。
func inListDeletes(keys []string) []string {
	conditions := make([]string, 0, len(keys))
	for _, key := range keys {
		conditions = append(conditions, "in:"+key)
	}
	slices.Sort(conditions)
	return conditions
}

// assertSortedConditions 断言 got 排序后等于 want。
func assertSortedConditions(t *testing.T, got, want []string) {
	t.Helper()

	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Errorf("options 表删除语句的条件 = %q, want %q", got, want)
	}
}

// TestCleanupDataVersionsDeleteOptionRowsByKey 聊天广场与第三方多模态转文本两个数据版本按键删除配置行时，
// 发出的删除语句都是 optionstore.DeleteOptionsTx 的写法：条件是 key 列的 IN 列表，只含目标键。
func TestCleanupDataVersionsDeleteOptionRowsByKey(t *testing.T) {
	t.Run("聊天广场数据版本", func(t *testing.T) {
		handle := openChatPlaygroundCleanupDB(t)
		conditions := recordOptionKeyDeletes(t, handle)

		if err := CleanupRemovedChatPlaygroundData(); err != nil {
			t.Fatalf("CleanupRemovedChatPlaygroundData 失败: %v", err)
		}
		assertSortedConditions(t, conditions(), inListDeletes(removedChatPlaygroundOptionKeys))
	})

	t.Run("第三方多模态转文本数据版本", func(t *testing.T) {
		handle := openMultimodalCleanupDB(t)
		createOptionRows(t, handle, removedThirdPartyMultimodalOptionKeys[2:]...)
		conditions := recordOptionKeyDeletes(t, handle)

		if err := CleanupRemovedMultimodalTextMode(); err != nil {
			t.Fatalf("CleanupRemovedMultimodalTextMode 失败: %v", err)
		}
		assertSortedConditions(t, conditions(), inListDeletes(removedThirdPartyMultimodalOptionKeys))
	})
}

// withoutMainDatabase 让 dbstore.DB 处于主库连接尚未建立的状态，测试结束后复原。
func withoutMainDatabase(t *testing.T) {
	t.Helper()

	previous := dbstore.DB
	dbstore.DB = nil
	t.Cleanup(func() { dbstore.DB = previous })
}

// TestCleanupDataVersionsRequireMainDatabase 主库连接尚未建立时，聊天广场与第三方多模态转文本两个数据版本
// 在启动路径上都返回写明主库未连接的错误：清理没有执行，不能报告成清理完成。
func TestCleanupDataVersionsRequireMainDatabase(t *testing.T) {
	withoutMainDatabase(t)

	cleanups := []struct {
		name string
		call func() error
	}{
		{"CleanupRemovedChatPlaygroundData", CleanupRemovedChatPlaygroundData},
		{"CleanupRemovedMultimodalTextMode", CleanupRemovedMultimodalTextMode},
	}
	for _, tc := range cleanups {
		err := tc.call()
		if err == nil {
			t.Errorf("没有主库连接时 %s 没有返回错误", tc.name)
			continue
		}
		if !strings.Contains(err.Error(), "main database is not connected") {
			t.Errorf("没有主库连接时 %s 返回 %q, want 写明主库未连接的错误", tc.name, err)
		}
	}
}
