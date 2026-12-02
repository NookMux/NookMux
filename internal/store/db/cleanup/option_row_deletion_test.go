package dbcleanup

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// 本文件固定包里按键删除配置行的写法：各处按键删除配置行都经 optionstore.DeleteOptions 发出，
// 删除语句的条件是 key 列的 IN 列表，并且只含目标键。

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

// TestOptionRowDeletionsGoThroughDeleteOptions 按键删除配置行的五个入口发出的删除语句都是
// optionstore.DeleteOptions 的写法：条件是 key 列的 IN 列表，只含目标键。
func TestOptionRowDeletionsGoThroughDeleteOptions(t *testing.T) {
	t.Run("Telegram 登录与 Discord OAuth 下线清理", func(t *testing.T) {
		handle := openLegacyOAuthDB(t)
		conditions := recordOptionKeyDeletes(t, handle)

		if err := CleanupRemovedOAuth(); err != nil {
			t.Fatalf("CleanupRemovedOAuth 失败: %v", err)
		}
		assertSortedConditions(t, conditions(), inListDeletes(removedOAuthOptionKeys))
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

	t.Run("聊天广场清理", func(t *testing.T) {
		handle := openChatPlaygroundCleanupDB(t)
		conditions := recordOptionKeyDeletes(t, handle)

		if err := CleanupRemovedChatPlaygroundData(); err != nil {
			t.Fatalf("CleanupRemovedChatPlaygroundData 失败: %v", err)
		}
		assertSortedConditions(t, conditions(), inListDeletes(removedChatPlaygroundOptionKeys))
	})

	t.Run("第三方多模态转文本清理", func(t *testing.T) {
		handle := openMultimodalCleanupDB(t)
		createOptionRows(t, handle, removedThirdPartyMultimodalOptionKeys[2:]...)
		conditions := recordOptionKeyDeletes(t, handle)

		if err := CleanupRemovedMultimodalTextMode(); err != nil {
			t.Fatalf("CleanupRemovedMultimodalTextMode 失败: %v", err)
		}
		assertSortedConditions(t, conditions(), inListDeletes(removedThirdPartyMultimodalOptionKeys))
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
