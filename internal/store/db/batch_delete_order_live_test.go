package dbstore_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"

	dbstore "github.com/NookMux/NookMux/internal/store/db"
	"github.com/NookMux/NookMux/internal/store/storetest"
	ticketstore "github.com/NookMux/NookMux/internal/store/ticket"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// liveTicketUserID 是排序、Unscoped 与上下文取消用例划定的工单归属，与别的用例的数据互不相干。
const liveTicketUserID = 424242

// liveTicketRows 返回 count 张标题以 prefix 为前缀的工单行：created_at 依次取 0 到 count-1。
func liveTicketRows(prefix string, count int) []map[string]any {
	rows := make([]map[string]any, 0, count)
	for i := range count {
		rows = append(rows, map[string]any{
			"user_id":    liveTicketUserID,
			"title":      fmt.Sprintf("%s-%d", prefix, i),
			"type":       ticketstore.TicketTypeBug,
			"status":     ticketstore.TicketStatusPending,
			"created_at": i,
			"updated_at": i,
		})
	}
	return rows
}

// liveTicketTitles 返回用例工单的标题，按标题升序；includeDeleted 为真时连软删的行一起取。
func liveTicketTitles(t *testing.T, includeDeleted bool) []string {
	t.Helper()
	query := dbstore.DB.Model(&ticketstore.Ticket{}).Where(clause.Eq{Column: clause.Column{Name: "user_id"}, Value: liveTicketUserID})
	if includeDeleted {
		query = query.Unscoped()
	}
	var titles []string
	if err := query.Order(clause.OrderByColumn{Column: clause.Column{Name: "title"}}).Pluck("title", &titles).Error; err != nil {
		t.Fatalf("读回工单标题失败: %v", err)
	}
	return titles
}

// titlesLike 返回以 prefix- 开头的 count 个标题。
func titlesLike(prefix string, count int) []string {
	titles := make([]string, 0, count)
	for i := range count {
		titles = append(titles, fmt.Sprintf("%s-%d", prefix, i))
	}
	return titles
}

// TestLiveDeleteBatchOrderUnscopedAndCancel DeleteBatch 与 DeleteInBatches 的排序、Unscoped 与上下文取消：
// Order 决定这一批删哪些行；软删除模型的删除是软删除，查询带 Unscoped 时硬删除、连已软删的行一起删；
// 上下文在两批之间取消时循环停止，返回已删除的行数与取消错误。
func TestLiveDeleteBatchOrderUnscopedAndCancel(t *testing.T) {
	bootBatchDeleteStore(t)
	scope := func() *dbstore.Handle {
		return dbstore.DB.Model(&ticketstore.Ticket{}).Where(clause.Eq{Column: clause.Column{Name: "user_id"}, Value: liveTicketUserID})
	}
	// 每个用例从干净的用例数据开始：连前面用例软删的行一起清掉。
	reset := func(t *testing.T) {
		t.Helper()
		if err := scope().Unscoped().Delete(&ticketstore.Ticket{}).Error; err != nil {
			t.Fatalf("清空用例数据失败: %v", err)
		}
	}

	t.Run("Order 决定删哪一批", func(t *testing.T) {
		reset(t)
		storetest.InsertRows(t, dbstore.DB, &ticketstore.Ticket{}, liveTicketRows("ord", 7))
		if deleted, err := scope().Order(clause.OrderByColumn{Column: clause.Column{Name: "created_at"}, Desc: true}).DeleteBatch(3); err != nil || deleted != 3 {
			t.Fatalf("按 created_at 降序删一批：%d 行, %v, want 3, nil", deleted, err)
		}
		if got, want := liveTicketTitles(t, false), titlesLike("ord", 4); !slices.Equal(got, want) {
			t.Errorf("按 created_at 降序删一批之后 = %v, want %v（created_at 最大的三行被删）", got, want)
		}
		if deleted, err := scope().Order(clause.OrderByColumn{Column: clause.Column{Name: "created_at"}}).DeleteBatch(2); err != nil || deleted != 2 {
			t.Fatalf("按 created_at 升序删一批：%d 行, %v, want 2, nil", deleted, err)
		}
		if got, want := liveTicketTitles(t, false), []string{"ord-2", "ord-3"}; !slices.Equal(got, want) {
			t.Errorf("按 created_at 升序删一批之后 = %v, want %v", got, want)
		}
	})

	t.Run("Unscoped 连软删的行一起硬删", func(t *testing.T) {
		reset(t)
		storetest.InsertRows(t, dbstore.DB, &ticketstore.Ticket{}, liveTicketRows("soft", 6))
		if err := scope().Where("? < ?", clause.Column{Name: "created_at"}, 2).Delete(&ticketstore.Ticket{}).Error; err != nil {
			t.Fatalf("预先软删两行失败: %v", err)
		}

		// 不带 Unscoped：只有未软删的四行在范围内，删除是软删除，表里六行都还在。
		if deleted, err := scope().DeleteInBatches(3); err != nil || deleted != 4 {
			t.Fatalf("不带 Unscoped 的 DeleteInBatches：%d 行, %v, want 4, nil", deleted, err)
		}
		if got := liveTicketTitles(t, false); len(got) != 0 {
			t.Errorf("不带 Unscoped 删除之后未软删的行 = %v, want 空", got)
		}
		if got, want := liveTicketTitles(t, true), titlesLike("soft", 6); !slices.Equal(got, want) {
			t.Errorf("不带 Unscoped 删除是软删除，表里（含软删）的行 = %v, want %v", got, want)
		}

		// 带 Unscoped：硬删除，已软删的行也在范围内。
		if deleted, err := scope().Unscoped().DeleteInBatches(2); err != nil || deleted != 6 {
			t.Fatalf("带 Unscoped 的 DeleteInBatches：%d 行, %v, want 6, nil", deleted, err)
		}
		if got := liveTicketTitles(t, true); len(got) != 0 {
			t.Errorf("带 Unscoped 删除之后表里（含软删）的行 = %v, want 空", got)
		}
	})

	t.Run("上下文在两批之间取消", func(t *testing.T) {
		reset(t)
		storetest.InsertRows(t, dbstore.DB, &ticketstore.Ticket{}, liveTicketRows("cancel", 6))
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		const callback = "live_test:cancel_after_first_delete"
		if err := dbstore.DB.Callback().Delete().After("gorm:delete").Register(callback, func(tx *gorm.DB) {
			if tx.Error == nil && tx.Statement.Table == "tickets" {
				cancel()
			}
		}); err != nil {
			t.Fatalf("注册删除回调失败: %v", err)
		}
		t.Cleanup(func() {
			if err := dbstore.DB.Callback().Delete().Remove(callback); err != nil {
				t.Errorf("移除删除回调失败: %v", err)
			}
		})

		deleted, err := dbstore.DB.WithContext(ctx).Model(&ticketstore.Ticket{}).
			Where(clause.Eq{Column: clause.Column{Name: "user_id"}, Value: liveTicketUserID}).DeleteInBatches(2)
		if !errors.Is(err, context.Canceled) {
			t.Errorf("上下文取消之后的错误 = (%T) %v, want context.Canceled", err, err)
		}
		if deleted != 2 {
			t.Errorf("上下文取消时返回的删除行数 = %d, want 2（取消前提交的那一批）", deleted)
		}
		if got, want := liveTicketTitles(t, false), titlesLike("cancel", 6)[2:]; !slices.Equal(got, want) {
			t.Errorf("上下文取消之后的行 = %v, want %v", got, want)
		}
	})
}
