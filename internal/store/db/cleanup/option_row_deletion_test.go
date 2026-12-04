package dbcleanup

import (
	"bytes"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// 本文件固定包里按键删除配置行的写法：各处按键删除配置行都经 optionstore.DeleteOptions 发出，
// 删除语句的条件是 key 列的 IN 列表，并且只含目标键。

// optionDeleteConditions 描述一条 options 表删除语句的条件：写成 key 列的等值比较时给出一个
// 「eq:键」，写成 IN 列表时列表里的每个键各给出一个「in:键」，其余形态记为 other。
func optionDeleteConditions(tx *gorm.DB) []string {
	where, ok := tx.Statement.Clauses["WHERE"].Expression.(clause.Where)
	if !ok || len(where.Exprs) != 1 {
		return []string{"other"}
	}
	switch condition := where.Exprs[0].(type) {
	case clause.Eq:
		return []string{"eq:" + fmt.Sprint(condition.Value)}
	case clause.IN:
		conditions := make([]string, 0, len(condition.Values))
		for _, value := range condition.Values {
			conditions = append(conditions, "in:"+fmt.Sprint(value))
		}
		return conditions
	}
	return []string{"other"}
}

// recordOptionKeyDeletes 记录 handle 上对 options 表发出的每一条删除语句及其条件写法。
func recordOptionKeyDeletes(t *testing.T, handle *gorm.DB) func() []string {
	t.Helper()

	var conditions []string
	name := fmt.Sprintf("test:record_option_deletes_%d", faultSequence.Add(1))
	if err := handle.Callback().Delete().Before("gorm:delete").Register(name, func(tx *gorm.DB) {
		if tx.Statement.Table == "options" {
			conditions = append(conditions, optionDeleteConditions(tx)...)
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

// inListDeletes 给出 keys 各自经 DeleteOptions 删除时删除语句的条件写法，按键名排序。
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

// TestOptionRowDeletionsGoThroughDeleteOptions 按键删除配置行的入口发出的删除语句都是
// optionstore.DeleteOptions 的写法：条件是 key 列的 IN 列表，只含目标键。
func TestOptionRowDeletionsGoThroughDeleteOptions(t *testing.T) {
	t.Run("已下线功能的配置行清理", func(t *testing.T) {
		handle := openOptionsTestDB(t, true)
		createOptionRows(t, handle, "TelegramOAuthEnabled", "discord.client_secret", "WeChatServerToken", "Notice")
		conditions := recordOptionKeyDeletes(t, handle)

		if err := CleanupRemovedOptions(); err != nil {
			t.Fatalf("CleanupRemovedOptions 失败: %v", err)
		}
		assertSortedConditions(t, conditions(), inListDeletes([]string{"WeChatServerToken", "TelegramOAuthEnabled", "discord.client_secret"}))
	})

	t.Run("token_setting 清理", func(t *testing.T) {
		handle := openOptionsTestDB(t, true)
		createOptionRow(t, handle, "token_setting.max_user_tokens")
		conditions := recordOptionKeyDeletes(t, handle)

		if err := CleanupRemovedTokenSetting(); err != nil {
			t.Fatalf("CleanupRemovedTokenSetting 失败: %v", err)
		}
		assertSortedConditions(t, conditions(), inListDeletes([]string{"token_setting.max_user_tokens"}))
	})

	t.Run("在用键的旧写法归到规范键时删除旧写法的行", func(t *testing.T) {
		handle := openOptionsTestDB(t, true)
		createOptionRows(t, handle, "modelPrice", "ModelPrice")
		conditions := recordOptionKeyDeletes(t, handle)

		if err := NormalizeLegacyOptionKeys(); err != nil {
			t.Fatalf("NormalizeLegacyOptionKeys 失败: %v", err)
		}
		assertSortedConditions(t, conditions(), inListDeletes([]string{"modelPrice"}))
	})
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

// TestRemoveOptionRowIsQuietForAbsentKeys 要删的键已经不在时 removeOptionRow 不报错、不记日志。
func TestRemoveOptionRowIsQuietForAbsentKeys(t *testing.T) {
	openOptionsTestDB(t, true)
	logs := captureSysLog(t)

	if err := removeOptionRow("absent.key"); err != nil {
		t.Fatalf("键不在时 removeOptionRow 返回错误: %v", err)
	}
	if text := logs.String(); strings.Contains(text, "absent.key") {
		t.Errorf("键不在时不应记删除日志，得到: %q", text)
	}
}
