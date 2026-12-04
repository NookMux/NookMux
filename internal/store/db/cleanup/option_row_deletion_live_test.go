package dbcleanup

import (
	"testing"

	"github.com/NookMux/NookMux/internal/store/channel"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	"github.com/NookMux/NookMux/internal/store/option"
	"github.com/NookMux/NookMux/internal/store/storetest"
	"github.com/NookMux/NookMux/internal/store/user"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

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

// TestLiveOptionRowDeletionGoesThroughDeleteOptions 真实库上按键删除配置行的入口发出的删除语句都是
// optionstore.DeleteOptions 的写法：条件是 key 列的 IN 列表，只含目标键。
func TestLiveOptionRowDeletionGoesThroughDeleteOptions(t *testing.T) {
	t.Run("token_setting 清理", func(t *testing.T) {
		handle := openCleanupLiveDB(t)
		createOptionRow(t, handle, "token_setting.max_user_tokens")
		conditions := recordOptionKeyDeletes(t, handle)

		if err := CleanupRemovedTokenSetting(); err != nil {
			t.Fatalf("CleanupRemovedTokenSetting 失败: %v", err)
		}
		assertSortedConditions(t, conditions(), inListDeletes([]string{"token_setting.max_user_tokens"}))
	})

	t.Run("在用键的旧写法归到规范键时删除旧写法的行", func(t *testing.T) {
		handle := openCleanupLiveDB(t)
		if optionKeyMatchesCaseInsensitively(t, handle) {
			t.Skip("不区分 key 的大小写：两种写法是同一行，没有要删除的旧写法的行")
		}
		createOptionRows(t, handle, "modelPrice", "ModelPrice")
		conditions := recordOptionKeyDeletes(t, handle)

		if err := NormalizeLegacyOptionKeys(); err != nil {
			t.Fatalf("NormalizeLegacyOptionKeys 失败: %v", err)
		}
		assertSortedConditions(t, conditions(), inListDeletes([]string{"modelPrice"}))
	})
}

// optionKeyMatchesCaseInsensitively 报告 handle 所指的库是否把仅大小写不同的两个 key 视作同一个
// 键：写入一行后按只差大小写的写法去数，由库自己对 key 列的等值比较给出答案。探测用的行在返回
// 之前删除。
func optionKeyMatchesCaseInsensitively(t *testing.T, handle *gorm.DB) bool {
	t.Helper()

	const stored = "caseProbe.row"
	createOptionRow(t, handle, stored)
	var matched int64
	if err := handle.Model(&optionstore.Option{}).
		Where(clause.Eq{Column: clause.Column{Name: "key"}, Value: "CASEPROBE.ROW"}).Count(&matched).Error; err != nil {
		t.Fatalf("统计只差大小写的配置键失败: %v", err)
	}
	if _, err := optionstore.DeleteOptions([]string{stored}); err != nil {
		t.Fatalf("删除探测用的配置行失败: %v", err)
	}
	return matched > 0
}
