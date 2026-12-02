package dbstore_test

import (
	"errors"
	"strings"
	"testing"

	dbstore "github.com/NookMux/NookMux/internal/store/db"
	"github.com/NookMux/NookMux/internal/store/dialect"
	"gorm.io/gorm/clause"
)

// countAllHandleRows 返回 query 范围内句柄测试的行的行数。
func countAllHandleRows(t *testing.T, query *dbstore.Handle) int64 {
	t.Helper()
	var count int64
	if err := query.Count(&count).Error; err != nil {
		t.Fatalf("统计行数失败: %v", err)
	}
	return count
}

// TestLiveTruncate Truncate 清空模型对应的表，软删的行一并清掉；在事务句柄上，把 TRUNCATE 当作 DDL 的
// 数据库（MySQL、达梦）在执行前拒绝，其余数据库上它可以随事务回滚。
func TestLiveTruncate(t *testing.T) {
	handle := openLiveHandle(t, &handleRow{})
	all := func() int64 { return countAllHandleRows(t, handle.Unscoped().Model(&handleRow{})) }
	// 写三行并软删其中一行：表里可见两行，连软删的行一起数是三行。
	seed := func(t *testing.T) {
		t.Helper()
		clearHandleRows(t, handle)
		insertHandleRows(t, handle,
			map[string]any{"key": "a"},
			map[string]any{"key": "b"},
			map[string]any{"key": "c"},
		)
		if err := handle.Where(clause.Eq{Column: clause.Column{Name: "key"}, Value: "c"}).Delete(&handleRow{}).Error; err != nil {
			t.Fatalf("软删一行失败: %v", err)
		}
		if count := all(); count != 3 {
			t.Fatalf("准备数据之后表里（含软删）有 %d 行, want 3", count)
		}
	}

	t.Run("普通句柄上清空整张表", func(t *testing.T) {
		seed(t)
		if err := handle.Truncate(&handleRow{}); err != nil {
			t.Fatalf("Truncate 失败: %v", err)
		}
		if count := all(); count != 0 {
			t.Errorf("Truncate 之后表里（含软删）还有 %d 行, want 0", count)
		}
	})

	t.Run("事务句柄上", func(t *testing.T) {
		seed(t)
		errRollback := errors.New("调用方回滚")
		var inside int64
		err := handle.Transaction(func(tx *dbstore.Handle) error {
			if err := tx.Truncate(&handleRow{}); err != nil {
				return err
			}
			inside = countAllHandleRows(t, tx.Unscoped().Model(&handleRow{}))
			return errRollback
		})

		switch handle.Dialect.Family() {
		case dialect.FamilyMySQL, dialect.FamilyDameng:
			// TRUNCATE 是 DDL，会隐式提交事务：句柄在执行前拒绝，事务里已有的写入不受影响。
			if err == nil || !strings.Contains(err.Error(), "不能在事务里清空表") {
				t.Errorf("%s 上事务句柄的 Truncate 应报错并说明原因，得到 %v", handle.Kind(), err)
			}
			if count := all(); count != 3 {
				t.Errorf("被拒绝的 Truncate 不得执行，表里（含软删）应有 3 行，实际 %d", count)
			}
		default:
			if !errors.Is(err, errRollback) {
				t.Fatalf("%s 上事务句柄的 Truncate 的错误 = %v, want 调用方的错误", handle.Kind(), err)
			}
			if inside != 0 {
				t.Errorf("事务里 Truncate 之后表里（含软删）还有 %d 行, want 0", inside)
			}
			if count := all(); count != 3 {
				t.Errorf("回滚之后表里（含软删）应有 3 行，实际 %d", count)
			}
		}
	})

	t.Run("模型缺失或解析不了", func(t *testing.T) {
		if err := handle.Truncate(nil); err == nil || !strings.Contains(err.Error(), "需要一个模型") {
			t.Errorf("模型为空的 Truncate 的错误 = %v, want 指出需要一个模型", err)
		}
		if err := handle.Truncate(42); err == nil || !strings.Contains(err.Error(), "解析模型失败") {
			t.Errorf("模型解析不了的 Truncate 的错误 = %v, want 指出解析模型失败", err)
		}
		if count := all(); count != 3 {
			t.Errorf("报错的 Truncate 不得执行，表里（含软删）应有 3 行，实际 %d", count)
		}
	})
}
