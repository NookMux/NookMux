package ticketstore_test

import (
	"fmt"
	"strconv"
	"testing"

	dbstore "github.com/NookMux/NookMux/internal/store/db"
	"github.com/NookMux/NookMux/internal/store/dialect"
	"github.com/NookMux/NookMux/internal/store/storetest"
	ticketstore "github.com/NookMux/NookMux/internal/store/ticket"
	"github.com/glebarez/sqlite"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	gormlogger "gorm.io/gorm/logger"
)

// keywordTicketUserId 是关键字搜索用例里各工单所属的用户。
const keywordTicketUserId = 7

// openTicketQueryTestDB 用内存 SQLite 建出工单表，测试结束后复原 dbstore.DB。
func openTicketQueryTestDB(t *testing.T) {
	t.Helper()

	oldDB := dbstore.DB
	db, err := gorm.Open(sqlite.Open(fmt.Sprintf("file:%s?mode=memory&cache=shared", t.Name())), &gorm.Config{
		Logger: gormlogger.Discard,
	})
	if err != nil {
		t.Fatalf("打开 SQLite 失败: %v", err)
	}
	if err := db.AutoMigrate(&ticketstore.Ticket{}); err != nil {
		t.Fatalf("建工单表失败: %v", err)
	}
	dbstore.DB = dbstore.NewHandle(db, dialect.SQLite)
	t.Cleanup(func() {
		if sqlDB, err := db.DB(); err == nil {
			_ = sqlDB.Close()
		}
		dbstore.DB = oldDB
	})
}

// keywordTicketTitles 是关键字搜索用例里各工单的标题：每个标题都含有 ticket，标题里的 %、_ 与 !
// 都是普通字符，标题里没有数字。
var keywordTicketTitles = []string{
	"plain ticket",
	"percent%ticket",
	"under_ticket",
	"underxticket",
	"bang!ticket",
	"both%and_ticket",
}

// seedKeywordTickets 写入关键字搜索用例的工单，返回每个标题对应的工单主键。
func seedKeywordTickets(t *testing.T) map[string]int {
	t.Helper()

	for i, title := range keywordTicketTitles {
		createdAt := int64(101 + i)
		storetest.InsertRows(t, dbstore.DB, &ticketstore.Ticket{}, []map[string]any{{
			"user_id":    keywordTicketUserId,
			"title":      title,
			"type":       ticketstore.TicketTypeBug,
			"status":     ticketstore.TicketStatusPending,
			"created_at": createdAt,
			"updated_at": createdAt,
		}})
	}
	var stored []*ticketstore.Ticket
	require.NoError(t, dbstore.DB.Where(clause.Eq{Column: clause.Column{Name: "user_id"}, Value: keywordTicketUserId}).Find(&stored).Error)
	ids := make(map[string]int, len(stored))
	for _, ticket := range stored {
		ids[ticket.Title] = ticket.Id
	}
	return ids
}

// assertTicketListMatchesKeywordLiterally 断言工单的用户列表与管理员列表对每个关键字的匹配结果：
// 关键字里的 %、_ 与 ! 只匹配标题含有这个字面子串的工单，关键字是数字时主键等于它的工单同样命中，
// 关键字两端的空白不计入；总数与返回的条目一致。ids 是 seedKeywordTickets 返回的标题与主键。
func assertTicketListMatchesKeywordLiterally(t *testing.T, ids map[string]int) {
	t.Helper()

	plainId := ids["plain ticket"]
	require.Positive(t, plainId, "标题 plain ticket 的工单主键")

	lists := []struct {
		name string
		list func(ticketstore.TicketListFilter) ([]*ticketstore.Ticket, int64, error)
	}{
		{name: "用户列表", list: ticketstore.ListUserTickets},
		{name: "管理员列表", list: ticketstore.ListAdminTickets},
	}
	for _, entry := range lists {
		for _, tc := range []struct {
			keyword string
			want    []string
		}{
			{keyword: "", want: keywordTicketTitles},
			{keyword: "ticket", want: keywordTicketTitles},
			{keyword: "%", want: []string{"percent%ticket", "both%and_ticket"}},
			{keyword: "_", want: []string{"under_ticket", "both%and_ticket"}},
			{keyword: "!", want: []string{"bang!ticket"}},
			{keyword: "under_ticket", want: []string{"under_ticket"}},
			{keyword: "underxticket", want: []string{"underxticket"}},
			{keyword: "percent%ticket", want: []string{"percent%ticket"}},
			{keyword: "bang!ticket", want: []string{"bang!ticket"}},
			{keyword: "%and_", want: []string{"both%and_ticket"}},
			{keyword: "  %  ", want: []string{"percent%ticket", "both%and_ticket"}},
			{keyword: "absent", want: nil},
			// 关键字是数字：主键等于它的工单命中。
			{keyword: strconv.Itoa(plainId), want: []string{"plain ticket"}},
		} {
			tickets, total, err := entry.list(ticketstore.TicketListFilter{
				UserId:  keywordTicketUserId,
				Keyword: tc.keyword,
				Offset:  0,
				Limit:   100,
			})
			require.NoError(t, err)
			titles := make([]string, 0, len(tickets))
			for _, ticket := range tickets {
				titles = append(titles, ticket.Title)
			}
			assert.ElementsMatch(t, tc.want, titles, "%s里关键字 %q 命中的工单", entry.name, tc.keyword)
			assert.Equal(t, int64(len(tc.want)), total, "%s里关键字 %q 命中的总数", entry.name, tc.keyword)
		}
	}
}

// TestTicketListMatchesKeywordLiterally 工单列表的关键字按字面匹配。
func TestTicketListMatchesKeywordLiterally(t *testing.T) {
	openTicketQueryTestDB(t)
	ids := seedKeywordTickets(t)
	assertTicketListMatchesKeywordLiterally(t, ids)
}
