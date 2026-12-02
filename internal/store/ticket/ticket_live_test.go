package ticketstore_test

import (
	"errors"
	"sync"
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

// rowLockWait 是判断「第二个调用被行锁挡住」的观察窗口：窗口内没有返回即视为被阻塞。
// rowLockLimit 是等待另一个调用读出工单或完成写入的上限。
const (
	rowLockWait  = 500 * time.Millisecond
	rowLockLimit = 30 * time.Second
)

// allowChange 是放行一次改状态的回调。
func allowChange(*ticketstore.Ticket) error {
	return nil
}

// TestLiveChangeTicketStatusBlocksSecondTransaction 验证工单改状态在行锁下串行：两个调用先后
// 改同一张工单的状态，第一个调用在读出工单之后停在回调里、持有行锁，第二个调用要等第一个
// 调用提交之后才读出工单，它的回调读到的是第一个调用写入的状态，并在这个状态之上继续变更。
//
// SQLite 的事务在 BEGIN 时就取得库级写锁，第二个调用在开始处等待，「读取是否返回」
// 观察不到行锁；两个调用同样按先后顺序执行，只按串行化后的结果断言。
func TestLiveChangeTicketStatusBlocksSecondTransaction(t *testing.T) {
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

	// 第一个调用读出工单后停在回调里，直到测试放行：这段时间里它持有工单的行锁。
	entered := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	releaseFirst := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(releaseFirst)
	firstDone := make(chan error, 1)
	go func() {
		firstDone <- ticketstore.ChangeTicketStatus(ticketId, ticketstore.TicketStatusCompleted,
			&ticketstore.TicketEntry{SenderName: "first"}, func(*ticketstore.Ticket) error {
				close(entered)
				<-release
				return nil
			})
	}()
	select {
	case <-entered:
	case <-time.After(rowLockLimit):
		t.Fatal("第一个调用没有读出工单")
	}

	// 第二个调用读出工单后立即写入并提交，返回时刻即它取得行锁、完成写入的时刻。
	type statusChange struct {
		readStatus int
		err        error
	}
	secondDone := make(chan statusChange, 1)
	go func() {
		change := statusChange{readStatus: -1}
		change.err = ticketstore.ChangeTicketStatus(ticketId, ticketstore.TicketStatusPending,
			&ticketstore.TicketEntry{SenderName: "second"}, func(ticket *ticketstore.Ticket) error {
				change.readStatus = ticket.Status
				return nil
			})
		secondDone <- change
	}()

	var second statusChange
	received := false
	if kind != storetest.KindSQLite {
		select {
		case second = <-secondDone:
			received = true
			t.Error("第二个调用在第一个调用提交前就读出了工单，改状态没有持有行锁")
		case <-time.After(rowLockWait):
		}
	}

	// 放行第一个调用：它在行锁内把工单改成「已解决」并提交。
	releaseFirst()
	require.NoError(t, <-firstDone)

	if !received {
		select {
		case second = <-secondDone:
		case <-time.After(rowLockLimit):
			t.Fatal("第一个调用提交后第二个调用仍未完成")
		}
	}
	require.NoError(t, second.err)
	assert.Equal(t, ticketstore.TicketStatusCompleted, second.readStatus, "排队取得行锁后读到的是第一个调用提交后的状态")

	// 第二个调用在「已解决」之上把工单重新打开。
	var stored ticketstore.Ticket
	require.NoError(t, dbstore.DB.First(&stored, ticketId).Error)
	assert.Equal(t, ticketstore.TicketStatusPending, stored.Status)
	assert.Equal(t, int64(0), stored.ClosedAt)
}

// TestLiveTicketWritesFollowFixedSequence 回复与改状态按固定的写序列落库：回复插入一条消息
// 条目，并把工单的 updated_at 更新成这条回复的时间；改状态更新工单的状态，改成「已解决」时
// 写入 closed_at、改成其它状态时把 closed_at 置 0，并各插入一条记录起止状态的变化条目。
// 回调拒绝时不写入任何内容，回调的错误原样返回；工单不存在时返回 ErrTicketNotFound。
func TestLiveTicketWritesFollowFixedSequence(t *testing.T) {
	storetest.Boot(t)
	storetest.RunAsMaster(t)
	if err := dbmigrate.InitDB(); err != nil {
		t.Fatalf("InitDB 失败: %v", err)
	}

	createdAt := common.GetTimestamp() - 10
	insertRows(t, dbstore.DB, &ticketstore.Ticket{}, []map[string]any{{
		"user_id":    1,
		"title":      "写序列验证",
		"type":       ticketstore.TicketTypeBug,
		"status":     ticketstore.TicketStatusPending,
		"created_at": createdAt,
		"updated_at": createdAt,
	}})
	var created ticketstore.Ticket
	require.NoError(t, dbstore.DB.Where("user_id = ?", 1).First(&created).Error)
	ticketId := created.Id

	loadTicket := func() ticketstore.Ticket {
		t.Helper()
		var stored ticketstore.Ticket
		require.NoError(t, dbstore.DB.First(&stored, ticketId).Error)
		return stored
	}
	loadEntries := func() []*ticketstore.TicketEntry {
		t.Helper()
		entries, err := ticketstore.GetTicketEntries(ticketId)
		require.NoError(t, err)
		return entries
	}

	// 回复：一条消息条目，工单的 updated_at 是这条回复的时间。
	reply := &ticketstore.TicketEntry{
		EntryType:    ticketstore.TicketEntryTypeMessage,
		SenderUserId: 7,
		SenderName:   "reply-user",
		SenderRole:   1,
		Content:      "第一条回复",
	}
	require.NoError(t, ticketstore.ReplyTicket(ticketId, reply, allowChange))
	assert.Equal(t, ticketId, reply.TicketId)
	assert.Positive(t, reply.Id)
	stored := loadTicket()
	assert.GreaterOrEqual(t, reply.CreatedAt, createdAt)
	assert.Equal(t, reply.CreatedAt, stored.UpdatedAt)
	assert.Equal(t, ticketstore.TicketStatusPending, stored.Status)
	require.Len(t, loadEntries(), 1)

	// 回调拒绝：不写入任何内容，错误原样返回。
	denied := errors.New("无权操作")
	rejected := &ticketstore.TicketEntry{SenderName: "reply-user", Content: "被拒绝的回复"}
	require.ErrorIs(t, ticketstore.ReplyTicket(ticketId, rejected, func(*ticketstore.Ticket) error { return denied }), denied)
	require.Len(t, loadEntries(), 1)
	assert.Equal(t, stored.UpdatedAt, loadTicket().UpdatedAt)

	// 改成「已解决」：写入状态与 closed_at，并留下一条「待处理 → 已解决」的变化条目。
	closed := &ticketstore.TicketEntry{SenderUserId: 2, SenderName: "admin", SenderRole: 10}
	require.NoError(t, ticketstore.ChangeTicketStatus(ticketId, ticketstore.TicketStatusCompleted, closed, allowChange))
	stored = loadTicket()
	assert.Equal(t, ticketstore.TicketStatusCompleted, stored.Status)
	assert.Equal(t, closed.CreatedAt, stored.ClosedAt)
	assert.Equal(t, closed.CreatedAt, stored.UpdatedAt)
	entries := loadEntries()
	require.Len(t, entries, 2)
	change := entries[len(entries)-1]
	assert.Equal(t, ticketstore.TicketEntryTypeStatusChange, change.EntryType)
	assert.Equal(t, ticketstore.TicketStatusPending, change.FromStatus)
	assert.Equal(t, ticketstore.TicketStatusCompleted, change.ToStatus)
	assert.Equal(t, closed.CreatedAt, change.CreatedAt)
	assert.Equal(t, "admin", change.SenderName)

	// 重新打开：closed_at 置 0，并留下一条「已解决 → 待处理」的变化条目。
	reopened := &ticketstore.TicketEntry{SenderUserId: 2, SenderName: "admin", SenderRole: 10}
	require.NoError(t, ticketstore.ChangeTicketStatus(ticketId, ticketstore.TicketStatusPending, reopened, allowChange))
	stored = loadTicket()
	assert.Equal(t, ticketstore.TicketStatusPending, stored.Status)
	assert.Equal(t, int64(0), stored.ClosedAt)
	assert.Equal(t, reopened.CreatedAt, stored.UpdatedAt)
	entries = loadEntries()
	require.Len(t, entries, 3)
	change = entries[len(entries)-1]
	assert.Equal(t, ticketstore.TicketStatusCompleted, change.FromStatus)
	assert.Equal(t, ticketstore.TicketStatusPending, change.ToStatus)

	// 工单不存在：两个函数都返回 ErrTicketNotFound，不写入任何内容。
	var count int64
	require.NoError(t, dbstore.DB.Model(&ticketstore.Ticket{}).Count(&count).Error)
	missingId := int(count) + 1
	require.ErrorIs(t, ticketstore.ReplyTicket(missingId, &ticketstore.TicketEntry{Content: "回复"}, allowChange), ticketstore.ErrTicketNotFound)
	require.ErrorIs(t, ticketstore.ChangeTicketStatus(missingId, ticketstore.TicketStatusCompleted, &ticketstore.TicketEntry{}, allowChange), ticketstore.ErrTicketNotFound)
	require.Len(t, loadEntries(), 3)
}

// TestLiveTicketListMatchesKeywordLiterally 工单列表的关键字在真实数据库上按字面匹配。
func TestLiveTicketListMatchesKeywordLiterally(t *testing.T) {
	storetest.Boot(t)
	storetest.RunAsMaster(t)
	if err := dbmigrate.InitDB(); err != nil {
		t.Fatalf("InitDB 失败: %v", err)
	}
	ids := seedKeywordTickets(t)
	assertTicketListMatchesKeywordLiterally(t, ids)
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
