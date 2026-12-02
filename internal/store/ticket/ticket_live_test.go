package ticketstore_test

import (
	"testing"
	"time"

	"github.com/NookMux/NookMux/internal/common"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	dbmigrate "github.com/NookMux/NookMux/internal/store/db/migrate"
	"github.com/NookMux/NookMux/internal/store/storetest"
	ticketstore "github.com/NookMux/NookMux/internal/store/ticket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// rowLockWait 是判断「第二个事务被行锁挡住」的观察窗口：窗口内没有返回即视为被阻塞。
// rowLockLimit 是第一个事务提交后等待第二个事务取得工单的上限。
const (
	rowLockWait  = 500 * time.Millisecond
	rowLockLimit = 30 * time.Second
)

// ticketRead 是第二个事务读取工单的结果。
type ticketRead struct {
	ticket *ticketstore.Ticket
	err    error
}

// TestLiveGetTicketByIDForUpdateBlocksSecondTransaction 验证工单的读后写在行锁下串行：
// 两个事务先后对同一工单调用 GetTicketByIDForUpdate，第二个事务要等第一个事务
// 提交后才取得工单，读到的是第一个事务提交后的状态，并在这个状态之上继续变更。
//
// SQLite 的事务在 BEGIN 时就取得库级写锁，第二个事务在开始处等待，「读取是否返回」
// 观察不到行锁；两个事务同样按先后顺序执行，只按串行化后的结果断言。
func TestLiveGetTicketByIDForUpdateBlocksSecondTransaction(t *testing.T) {
	kind := storetest.Boot(t).Kind
	storetest.RunAsMaster(t)
	if err := dbmigrate.InitDB(); err != nil {
		t.Fatalf("InitDB 失败: %v", err)
	}

	now := common.GetTimestamp()
	insertRows(t, dbstore.DB, &ticketstore.Ticket{}, []map[string]any{{
		"user_id":    1,
		"title":      "行锁验证",
		"type":       ticketstore.TicketTypeQuestion,
		"status":     ticketstore.TicketStatusProcessing,
		"created_at": now,
		"updated_at": now,
	}})
	var created ticketstore.Ticket
	require.NoError(t, dbstore.DB.Where("user_id = ?", 1).First(&created).Error)
	ticketId := created.Id

	first := dbstore.DB.Bind(dbstore.DB.Begin())
	require.NoError(t, first.Error)
	t.Cleanup(func() { _ = first.Rollback() })
	locked, err := ticketstore.GetTicketByIDForUpdate(first, ticketId)
	require.NoError(t, err)
	require.Equal(t, ticketstore.TicketStatusProcessing, locked.Status)

	// 第二个事务读完工单立即提交，返回时刻即取得行锁的时刻。
	secondDone := make(chan ticketRead, 1)
	go func() {
		second := dbstore.DB.Bind(dbstore.DB.Begin())
		var read *ticketstore.Ticket
		err := second.Error
		if err == nil {
			if read, err = ticketstore.GetTicketByIDForUpdate(second, ticketId); err == nil {
				err = second.Commit().Error
			} else {
				_ = second.Rollback()
			}
		}
		secondDone <- ticketRead{ticket: read, err: err}
	}()

	var second ticketRead
	received := false
	if kind != storetest.KindSQLite {
		select {
		case second = <-secondDone:
			received = true
			t.Error("第二个事务在第一个事务提交前就读到了工单，GetTicketByIDForUpdate 没有持有行锁")
		case <-time.After(rowLockWait):
		}
	}

	// 第一个事务在行锁内把工单推进到「已解决」并提交。
	updated, err := ticketstore.UpdateTicketStatusTx(first, ticketId, locked.Status, map[string]any{
		"status":     ticketstore.TicketStatusCompleted,
		"updated_at": now + 1,
		"closed_at":  now + 1,
	})
	require.NoError(t, err)
	require.True(t, updated)
	require.NoError(t, first.Commit().Error)

	if !received {
		select {
		case second = <-secondDone:
		case <-time.After(rowLockLimit):
			t.Fatal("第一个事务提交后第二个事务仍未取得工单")
		}
	}
	require.NoError(t, second.err)
	require.NotNil(t, second.ticket)
	assert.Equal(t, ticketstore.TicketStatusCompleted, second.ticket.Status, "排队取得行锁后读到的是第一个事务提交后的状态")

	// 后续事务以第二个事务读到的状态为起点重新打开工单。
	reopen := dbstore.DB.Bind(dbstore.DB.Begin())
	require.NoError(t, reopen.Error)
	t.Cleanup(func() { _ = reopen.Rollback() })
	latest, err := ticketstore.GetTicketByIDForUpdate(reopen, ticketId)
	require.NoError(t, err)
	require.Equal(t, second.ticket.Status, latest.Status)
	updated, err = ticketstore.UpdateTicketStatusTx(reopen, ticketId, latest.Status, map[string]any{
		"status":     ticketstore.TicketStatusProcessing,
		"updated_at": now + 2,
		"closed_at":  int64(0),
	})
	require.NoError(t, err)
	require.True(t, updated)
	require.NoError(t, reopen.Commit().Error)

	var stored ticketstore.Ticket
	require.NoError(t, dbstore.DB.First(&stored, ticketId).Error)
	assert.Equal(t, ticketstore.TicketStatusProcessing, stored.Status)
	assert.Equal(t, now+2, stored.UpdatedAt)
	assert.Equal(t, int64(0), stored.ClosedAt)
}

// insertRows 把 rows 逐行以 map 行写入 model 所指的表。不用结构体 Create：GORM 会把
// 结构体里带 default 标签的零值替换成默认值，写入的数据会失真。也不走 CreateInBatches：
// 模型带默认值列、数据库支持 RETURNING 时，它把回填的主键行追加进批次切片，覆盖调用方
// 切片里下一批的数据。
func insertRows(t *testing.T, handle *dbstore.Handle, model any, rows []map[string]any) {
	t.Helper()
	for i, row := range rows {
		if err := handle.Model(model).Create(row).Error; err != nil {
			t.Fatalf("写入 %T 第 %d 行失败: %v", model, i, err)
		}
	}
}
