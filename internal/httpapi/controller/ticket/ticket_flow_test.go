package ticketcontroller_test

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/NookMux/NookMux/internal/common"
	"github.com/NookMux/NookMux/internal/httpapi/controller/testsupport"
	ticketcontroller "github.com/NookMux/NookMux/internal/httpapi/controller/ticket"
	"github.com/NookMux/NookMux/internal/i18n"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	ticketstore "github.com/NookMux/NookMux/internal/store/ticket"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// ticketActor 是发出工单请求的登录用户。
type ticketActor struct {
	id       int
	role     int
	username string
}

var (
	ticketOwner   = ticketActor{id: 11, role: common.RoleCommonUser, username: "owner"}
	ticketOther   = ticketActor{id: 12, role: common.RoleCommonUser, username: "other"}
	ticketCreator = ticketActor{id: 13, role: common.RoleCommonUser, username: "creator"}
	ticketAdmin   = ticketActor{id: 1, role: common.RoleAdminUser, username: "admin"}
)

// seedTicket 写入一张属于 userId 的工单，返回它的主键。
func seedTicket(t *testing.T, userId int, status int) int {
	t.Helper()

	now := common.GetTimestamp()
	row := map[string]any{
		"user_id":    userId,
		"title":      "流程验证",
		"type":       ticketstore.TicketTypeBug,
		"status":     status,
		"created_at": now,
		"updated_at": now,
	}
	if err := dbstore.DB.Model(&ticketstore.Ticket{}).Create(row).Error; err != nil {
		t.Fatalf("写入工单失败: %v", err)
	}
	var ids []int
	if err := dbstore.DB.Model(&ticketstore.Ticket{}).Where(clause.Eq{Column: clause.Column{Name: "user_id"}, Value: userId}).Pluck("id", &ids).Error; err != nil {
		t.Fatalf("读回工单主键失败: %v", err)
	}
	if len(ids) != 1 {
		t.Fatalf("用户 %d 的工单主键 = %v, want 恰好一个", userId, ids)
	}
	return ids[0]
}

// storedTicket 读回工单与它的全部条目。
func storedTicket(t *testing.T, ticketId int) (ticketstore.Ticket, []ticketstore.TicketEntry) {
	t.Helper()

	var ticket ticketstore.Ticket
	if err := dbstore.DB.First(&ticket, ticketId).Error; err != nil {
		t.Fatalf("读回工单失败: %v", err)
	}
	var entries []ticketstore.TicketEntry
	if err := dbstore.DB.Where(clause.Eq{Column: clause.Column{Name: "ticket_id"}, Value: ticketId}).Order(clause.OrderByColumn{Column: clause.Column{Name: "id"}}).Find(&entries).Error; err != nil {
		t.Fatalf("读回工单条目失败: %v", err)
	}
	return ticket, entries
}

// ticketRequest 以 actor 的身份对 ticketId 发起一次工单请求。
func ticketRequest(t *testing.T, handler gin.HandlerFunc, actor ticketActor, method, action string, ticketId int, body string) testsupport.APIResponse {
	t.Helper()

	target, pattern := "/api/ticket/", "/api/ticket/"
	if ticketId > 0 {
		target = fmt.Sprintf("/api/ticket/%d%s", ticketId, action)
		pattern = "/api/ticket/:id" + action
	}
	return testsupport.Call(t, handler, testsupport.Request{
		Method:  method,
		Pattern: pattern,
		Target:  target,
		Body:    body,
		Values: map[string]any{
			"id":       actor.id,
			"role":     actor.role,
			"username": actor.username,
		},
	})
}

// ticketDetail 是工单详情接口 data 里与写入结果有关的字段。
type ticketDetail struct {
	Status   string `json:"status"`
	ClosedAt int64  `json:"closed_at"`
	Messages []struct {
		Type    string `json:"type"`
		Role    string `json:"role"`
		Content string `json:"content"`
		Value   string `json:"value"`
	} `json:"messages"`
}

// loadDetail 请求工单详情并解析 data。
func loadDetail(t *testing.T, actor ticketActor, ticketId int) ticketDetail {
	t.Helper()

	shown := ticketRequest(t, ticketcontroller.GetTicketDetail, actor, http.MethodGet, "", ticketId, "")
	testsupport.AssertAPISuccess(t, shown)
	var detail ticketDetail
	testsupport.DecodeData(t, shown, &detail)
	return detail
}

// skipTicketUpdateRows 让接下来对 tickets 表的第一条更新语句报告「没有命中行」，
// 返回撤销挂载的函数。
func skipTicketUpdateRows(t *testing.T) func() {
	t.Helper()

	const callback = "test:skip_ticket_update_rows"
	if err := dbstore.DB.Callback().Update().After("gorm:update").Register(callback, func(tx *gorm.DB) {
		if tx.Statement.Table == "tickets" {
			tx.RowsAffected = 0
		}
	}); err != nil {
		t.Fatalf("注册更新语句回调失败: %v", err)
	}
	return func() {
		if err := dbstore.DB.Callback().Update().Remove(callback); err != nil {
			t.Errorf("移除更新语句回调失败: %v", err)
		}
	}
}

// assertTicketFlowResponses 回复、关闭与改状态经存储层的事务完成，对外回应与写入前的判定一致。
func assertTicketFlowResponses(t *testing.T) {
	t.Helper()

	// 新建：工单与首条消息一起写入。
	created := ticketRequest(t, ticketcontroller.CreateTicket, ticketCreator, http.MethodPost, "", 0, `{"title":"流程验证","type":"bug","content":"请协助"}`)
	testsupport.AssertAPISuccess(t, created)
	var createdDetail ticketDetail
	testsupport.DecodeData(t, created, &createdDetail)
	if len(createdDetail.Messages) != 1 || createdDetail.Messages[0].Content != "请协助" {
		t.Fatalf("新建后的工单详情 = %+v, want 一条首条消息", createdDetail.Messages)
	}
	ticketId := seedTicket(t, ticketOwner.id, ticketstore.TicketStatusPending)

	// 回复：多一条消息。
	testsupport.AssertAPISuccess(t, ticketRequest(t, ticketcontroller.ReplyTicket, ticketOwner, http.MethodPost, "/reply", ticketId, `{"content":"补充说明"}`))
	if _, entries := storedTicket(t, ticketId); len(entries) != 1 || entries[0].EntryType != ticketstore.TicketEntryTypeMessage ||
		entries[0].Content != "补充说明" || entries[0].SenderUserId != ticketOwner.id || entries[0].TicketId != ticketId {
		t.Errorf("回复之后工单条目 = %+v, want owner 的一条消息「补充说明」", entries)
	}

	// 关闭：状态变成已解决，写入 closed_at，多一条状态变化记录。
	testsupport.AssertAPISuccess(t, ticketRequest(t, ticketcontroller.CloseTicket, ticketOwner, http.MethodPost, "/close", ticketId, ""))
	closed, entries := storedTicket(t, ticketId)
	if closed.Status != ticketstore.TicketStatusCompleted || closed.ClosedAt == 0 || closed.UpdatedAt != closed.ClosedAt {
		t.Errorf("关闭之后工单 = %+v, want 已解决且写入 closed_at", closed)
	}
	if len(entries) != 2 || entries[1].EntryType != ticketstore.TicketEntryTypeStatusChange ||
		entries[1].FromStatus != ticketstore.TicketStatusPending || entries[1].ToStatus != ticketstore.TicketStatusCompleted {
		t.Errorf("关闭之后工单条目 = %+v, want 多一条「待处理 → 已解决」的状态变化记录", entries)
	}
	if detail := loadDetail(t, ticketOwner, ticketId); detail.Status != "completed" ||
		len(detail.Messages) != 2 || detail.Messages[1].Type != "status" || detail.Messages[1].Value != "completed" {
		t.Errorf("关闭之后的工单详情 = %+v, want 已解决并以状态变化记录结尾", detail)
	}

	// 状态相同：回应成功，不写入任何内容。
	testsupport.AssertAPISuccess(t, ticketRequest(t, ticketcontroller.CloseTicket, ticketOwner, http.MethodPost, "/close", ticketId, ""))
	if same, sameEntries := storedTicket(t, ticketId); same.UpdatedAt != closed.UpdatedAt || len(sameEntries) != 2 {
		t.Errorf("状态相同再次关闭之后工单 = %+v、条目数 = %d, want 没有写入", same, len(sameEntries))
	}

	// 无权访问：不写入任何内容。
	testsupport.AssertAPIFailure(t, ticketRequest(t, ticketcontroller.ReplyTicket, ticketOther, http.MethodPost, "/reply", ticketId, `{"content":"越权回复"}`), i18n.MsgTicketAccessDenied)
	testsupport.AssertAPIFailure(t, ticketRequest(t, ticketcontroller.CloseTicket, ticketOther, http.MethodPost, "/close", ticketId, ""), i18n.MsgTicketAccessDenied)
	if _, entries := storedTicket(t, ticketId); len(entries) != 2 {
		t.Errorf("无权访问的请求之后工单条目数 = %d, want 2", len(entries))
	}

	// 管理员改状态：重新打开后 closed_at 置 0。普通用户没有改状态的权限。
	testsupport.AssertAPIFailure(t, ticketRequest(t, ticketcontroller.UpdateTicketStatus, ticketOwner, http.MethodPost, "/status", ticketId, `{"status":"processing"}`), i18n.MsgTicketNoPermission)
	testsupport.AssertAPISuccess(t, ticketRequest(t, ticketcontroller.UpdateTicketStatus, ticketAdmin, http.MethodPost, "/status", ticketId, `{"status":"processing"}`))
	reopened, entries := storedTicket(t, ticketId)
	if reopened.Status != ticketstore.TicketStatusProcessing || reopened.ClosedAt != 0 {
		t.Errorf("重新打开之后工单 = %+v, want 处理中且 closed_at 为 0", reopened)
	}
	if len(entries) != 3 || entries[2].FromStatus != ticketstore.TicketStatusCompleted ||
		entries[2].ToStatus != ticketstore.TicketStatusProcessing || entries[2].SenderName != ticketAdmin.username {
		t.Errorf("重新打开之后工单条目 = %+v, want 多一条管理员留下的「已解决 → 处理中」记录", entries)
	}

	// 工单不存在。
	const missingId = 99999
	testsupport.AssertAPIFailure(t, ticketRequest(t, ticketcontroller.ReplyTicket, ticketOwner, http.MethodPost, "/reply", missingId, `{"content":"回复"}`), i18n.MsgTicketNotFound)
	testsupport.AssertAPIFailure(t, ticketRequest(t, ticketcontroller.CloseTicket, ticketOwner, http.MethodPost, "/close", missingId, ""), i18n.MsgTicketNotFound)

	// 读取工单失败：回应数据库错误，不按写入失败处理。
	stop := testsupport.FailReads(t, testsupport.TableOf("tickets"))
	testsupport.AssertAPIFailure(t, ticketRequest(t, ticketcontroller.ReplyTicket, ticketOwner, http.MethodPost, "/reply", ticketId, `{"content":"回复"}`), i18n.MsgDatabaseError)
	testsupport.AssertAPIFailure(t, ticketRequest(t, ticketcontroller.UpdateTicketStatus, ticketAdmin, http.MethodPost, "/status", ticketId, `{"status":"pending"}`), i18n.MsgDatabaseError)
	stop()
	if _, entries := storedTicket(t, ticketId); len(entries) != 3 {
		t.Errorf("读取失败之后工单条目数 = %d, want 3", len(entries))
	}

	// 回复的写入失败：回应回复失败的提示。
	stop = testsupport.FailCreates(t, testsupport.TableOf("ticket_entries"))
	testsupport.AssertAPIFailure(t, ticketRequest(t, ticketcontroller.ReplyTicket, ticketOwner, http.MethodPost, "/reply", ticketId, `{"content":"回复"}`), i18n.MsgTicketReplyFailed)
	// 改状态的第二步写入失败：回应状态更新失败的提示，第一步的更新随事务回滚。
	testsupport.AssertAPIFailure(t, ticketRequest(t, ticketcontroller.UpdateTicketStatus, ticketAdmin, http.MethodPost, "/status", ticketId, `{"status":"pending"}`), i18n.MsgTicketStatusUpdateFailed)
	stop()
	if afterFailure, entries := storedTicket(t, ticketId); afterFailure.Status != ticketstore.TicketStatusProcessing || len(entries) != 3 {
		t.Errorf("写入失败之后工单 = %+v、条目数 = %d, want 状态与条目都没有变化", afterFailure, len(entries))
	}

	// 改状态的第一步写入失败。
	stop = testsupport.FailUpdates(t, testsupport.TableOf("tickets"))
	testsupport.AssertAPIFailure(t, ticketRequest(t, ticketcontroller.UpdateTicketStatus, ticketAdmin, http.MethodPost, "/status", ticketId, `{"status":"pending"}`), i18n.MsgTicketStatusUpdateFailed)
	stop()

	// 条件更新没有命中行：回应状态冲突的提示，不留下状态变化记录。
	stopSkip := skipTicketUpdateRows(t)
	testsupport.AssertAPIFailure(t, ticketRequest(t, ticketcontroller.UpdateTicketStatus, ticketAdmin, http.MethodPost, "/status", ticketId, `{"status":"pending"}`), i18n.MsgTicketStatusConflict)
	stopSkip()
	if afterConflict, entries := storedTicket(t, ticketId); afterConflict.Status != ticketstore.TicketStatusProcessing || len(entries) != 3 {
		t.Errorf("状态冲突之后工单 = %+v、条目数 = %d, want 没有写入", afterConflict, len(entries))
	}

	// 新建时首条消息写入失败：工单随事务回滚，回应创建失败的提示。
	before := countTickets(t)
	stop = testsupport.FailCreates(t, testsupport.TableOf("ticket_entries"))
	testsupport.AssertAPIFailure(t, ticketRequest(t, ticketcontroller.CreateTicket, ticketOwner, http.MethodPost, "", 0, `{"title":"不会建成","type":"bug","content":"请协助"}`), i18n.MsgTicketCreateFailed)
	stop()
	if got := countTickets(t); got != before {
		t.Errorf("首条消息写入失败之后工单数 = %d, want 仍为 %d", got, before)
	}
}

// countTickets 数出工单总数。
func countTickets(t *testing.T) int64 {
	t.Helper()

	var count int64
	if err := dbstore.DB.Model(&ticketstore.Ticket{}).Count(&count).Error; err != nil {
		t.Fatalf("统计工单失败: %v", err)
	}
	return count
}

func TestTicketFlowResponses(t *testing.T) {
	testsupport.OpenTestDB(t)
	assertTicketFlowResponses(t)
}
