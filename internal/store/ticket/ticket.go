package ticketstore

import (
	"errors"
	"github.com/NookMux/NookMux/internal/common"
	"github.com/NookMux/NookMux/internal/i18n"
	"github.com/NookMux/NookMux/internal/store/db"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"strconv"
	"strings"
)

const (
	TicketTypeBug = 1 + iota
	TicketTypeFeature
	TicketTypeQuestion
	TicketTypeOther
)

const (
	TicketStatusPending = 1 + iota
	TicketStatusProcessing
	TicketStatusCompleted
)

const (
	TicketEntryTypeMessage = 1 + iota
	TicketEntryTypeStatusChange
)

var ErrTicketNotFound = i18n.NewError(i18n.MsgTicketNotFound)

// ErrTicketStatusConflict 表示改状态时工单的状态已经不是加锁读到的状态，这次改动没有写入。
var ErrTicketStatusConflict = errors.New("ticket status changed since it was read")

var ticketTypeToName = map[int]string{
	TicketTypeBug:      "bug",
	TicketTypeFeature:  "feature",
	TicketTypeQuestion: "question",
	TicketTypeOther:    "other",
}

var ticketStatusToName = map[int]string{
	TicketStatusPending:    "pending",
	TicketStatusProcessing: "processing",
	TicketStatusCompleted:  "completed",
}

var ticketNameToType = map[string]int{
	"bug":      TicketTypeBug,
	"feature":  TicketTypeFeature,
	"question": TicketTypeQuestion,
	"other":    TicketTypeOther,
}

var ticketNameToStatus = map[string]int{
	"pending":    TicketStatusPending,
	"processing": TicketStatusProcessing,
	"completed":  TicketStatusCompleted,
}

type Ticket struct {
	Id        int            `json:"id" gorm:"index:idx_ticket_updated_at_id,priority:2;index:idx_ticket_user_updated_id,priority:3;index:idx_ticket_status_updated_id,priority:3"`
	UserId    int            `json:"user_id" gorm:"index;index:idx_ticket_user_updated_id,priority:1"`
	Title     string         `json:"title" gorm:"type:varchar(255);not null"`
	Type      int            `json:"type" gorm:"type:int;default:1"`
	Status    int            `json:"status" gorm:"type:int;default:1;index:idx_ticket_status_updated_id,priority:1"`
	CreatedAt int64          `json:"created_at" gorm:"bigint;index"`
	UpdatedAt int64          `json:"updated_at" gorm:"bigint;index:idx_ticket_updated_at_id,priority:1;index:idx_ticket_user_updated_id,priority:2;index:idx_ticket_status_updated_id,priority:2"`
	ClosedAt  int64          `json:"closed_at" gorm:"bigint;default:0"`
	DeletedAt gorm.DeletedAt `json:"-" gorm:"index"`
}

type TicketEntry struct {
	Id           int    `json:"id" gorm:"index:idx_ticket_entry_ticket_id_id,priority:2"`
	TicketId     int    `json:"ticket_id" gorm:"index;index:idx_ticket_entry_ticket_id_id,priority:1"`
	EntryType    int    `json:"entry_type" gorm:"type:int;default:1"`
	SenderUserId int    `json:"sender_user_id" gorm:"index"`
	SenderName   string `json:"sender_name" gorm:"type:varchar(64);not null"`
	SenderRole   int    `json:"sender_role" gorm:"type:int;default:1"`
	Content      string `json:"content" gorm:"type:text"`
	FromStatus   int    `json:"from_status" gorm:"type:int;default:0"`
	ToStatus     int    `json:"to_status" gorm:"type:int;default:0"`
	CreatedAt    int64  `json:"created_at" gorm:"bigint;index"`
}

type TicketListFilter struct {
	UserId int
	Status int

	Keyword string
	Offset  int
	Limit   int
}

func TicketTypeName(ticketType int) string {
	if name, ok := ticketTypeToName[ticketType]; ok {
		return name
	}
	return "other"
}

func TicketStatusName(status int) string {
	if name, ok := ticketStatusToName[status]; ok {
		return name
	}
	return "pending"
}

func ParseTicketType(value string) (int, error) {
	ticketType, ok := ticketNameToType[strings.TrimSpace(value)]
	if !ok {
		return 0, i18n.NewError(i18n.MsgTicketInvalidType)
	}
	return ticketType, nil
}

func ParseTicketStatus(value string) (int, error) {
	status, ok := ticketNameToStatus[strings.TrimSpace(value)]
	if !ok {
		return 0, i18n.NewError(i18n.MsgTicketInvalidStatus)
	}
	return status, nil
}

func ListUserTickets(filter TicketListFilter) ([]*Ticket, int64, error) {
	if filter.UserId <= 0 {
		return nil, 0, i18n.NewError(i18n.MsgTicketInvalidUser)
	}
	query := buildTicketListQuery(dbstore.DB.Model(&Ticket{}).Where(clause.Eq{Column: clause.Column{Name: "user_id"}, Value: filter.UserId}), filter)
	return listTickets(query, filter)
}

func ListAdminTickets(filter TicketListFilter) ([]*Ticket, int64, error) {
	query := buildTicketListQuery(dbstore.DB.Model(&Ticket{}), filter)
	return listTickets(query, filter)
}

func buildTicketListQuery(query *dbstore.Handle, filter TicketListFilter) *dbstore.Handle {
	if filter.Status > 0 {
		query = query.Where(clause.Eq{Column: clause.Column{Name: "status"}, Value: filter.Status})
	}

	keyword := strings.TrimSpace(filter.Keyword)
	if keyword != "" {
		pattern := "%" + dbstore.EscapeLike(keyword) + "%"
		if id, err := strconv.Atoi(keyword); err == nil {
			query = query.Where("(? = ? OR ? LIKE ? ESCAPE '!')", clause.Column{Name: "id"}, id, clause.Column{Name: "title"}, pattern)
		} else {
			query = query.Where("? LIKE ? ESCAPE '!'", clause.Column{Name: "title"}, pattern)
		}
	}

	return query
}

func listTickets(query *dbstore.Handle, filter TicketListFilter) ([]*Ticket, int64, error) {
	var total int64
	if err := query.Count(&total).Error; err != nil {
		return nil, 0, errors.New("查询工单失败")
	}

	var tickets []*Ticket
	if err := query.Order(clause.OrderByColumn{Column: clause.Column{Name: "updated_at"}, Desc: true}).Order(clause.OrderByColumn{Column: clause.Column{Name: "id"}, Desc: true}).Limit(filter.Limit).Offset(filter.Offset).Find(&tickets).Error; err != nil {
		return nil, 0, errors.New("查询工单失败")
	}
	return tickets, total, nil
}

func GetTicketByID(id int) (*Ticket, error) {
	var ticket Ticket
	if err := dbstore.DB.Where(clause.Eq{Column: clause.PrimaryColumn, Value: id}).First(&ticket).Error; err != nil {
		if errors.Is(err, dbstore.ErrNotFound) {
			return nil, ErrTicketNotFound
		}
		return nil, err
	}
	return &ticket, nil
}

// getTicketByIDForUpdateTx 在事务 tx 里加锁读取工单，行锁持有到 tx 提交或回滚：
// 其它事务对同一工单的加锁读取要等到那时才返回，读到的是 tx 结束后的状态。
// SQLite 不支持行锁，加锁子句被忽略，那里由写事务的串行化保证先后顺序。
// 工单不存在时返回 ErrTicketNotFound。
func getTicketByIDForUpdateTx(tx *dbstore.Handle, id int) (*Ticket, error) {
	var ticket Ticket
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where(clause.Eq{Column: clause.PrimaryColumn, Value: id}).First(&ticket).Error; err != nil {
		if errors.Is(err, dbstore.ErrNotFound) {
			return nil, ErrTicketNotFound
		}
		return nil, err
	}
	return &ticket, nil
}

func GetTicketEntries(ticketId int) ([]*TicketEntry, error) {
	var entries []*TicketEntry
	if err := dbstore.DB.Where(clause.Eq{Column: clause.Column{Name: "ticket_id"}, Value: ticketId}).Order(clause.OrderByColumn{Column: clause.Column{Name: "id"}}).Find(&entries).Error; err != nil {
		return nil, errors.New("查询工单详情失败")
	}
	return entries, nil
}

// CreateTicket 新建工单并写入它的第一条工单条目，两条写入在同一个事务里。
// entry 给出首条条目的发送者与内容，它所属的工单由本函数按新建工单填上。
func CreateTicket(ticket *Ticket, entry *TicketEntry) error {
	return dbstore.DB.Transaction(func(tx *dbstore.Handle) error {
		if err := createTicketTx(tx, ticket); err != nil {
			return err
		}
		entry.TicketId = ticket.Id
		return createTicketEntryTx(tx, entry)
	})
}

// ReplyTicket 在工单下写入一条回复，并把工单的 updated_at 更新成这条回复的时间。
//
// 事务里先加锁读出工单，再调用 cb 做写入前的判定：cb 返回错误时错误原样返回，不写入任何内容；
// cb 通过后依次插入条目 entry、更新工单的 updated_at。entry 给出回复的发送者与内容，
// 它所属的工单与时间由本函数填上。
func ReplyTicket(ticketId int, entry *TicketEntry, cb func(*Ticket) error) error {
	return dbstore.DB.Transaction(func(tx *dbstore.Handle) error {
		ticket, err := getTicketByIDForUpdateTx(tx, ticketId)
		if err != nil {
			return err
		}
		if err := cb(ticket); err != nil {
			return err
		}
		now := common.GetTimestamp()
		entry.TicketId = ticket.Id
		entry.CreatedAt = now
		if err := createTicketEntryTx(tx, entry); err != nil {
			return err
		}
		return updateTicketFieldsTx(tx, ticket.Id, map[string]any{"updated_at": now})
	})
}

// ChangeTicketStatus 把工单的状态改为 newStatus。
//
// 事务里先加锁读出工单，再调用 cb 做写入前的判定：cb 返回错误时错误原样返回，不写入任何内容；
// cb 通过后依次执行两步写入：
//   - 以读到的状态为条件更新工单：写入新的状态与 updated_at，新的状态是「已解决」时同时写入
//     closed_at，其余状态把 closed_at 置 0；
//   - 插入一条状态变化条目 entry，entry 给出发送者，它所属的工单、起止状态与时间由本函数填上。
//
// 条件更新没有命中行，即工单的状态已经不是读到的状态时，返回 ErrTicketStatusConflict。
func ChangeTicketStatus(ticketId int, newStatus int, entry *TicketEntry, cb func(*Ticket) error) error {
	return dbstore.DB.Transaction(func(tx *dbstore.Handle) error {
		ticket, err := getTicketByIDForUpdateTx(tx, ticketId)
		if err != nil {
			return err
		}
		if err := cb(ticket); err != nil {
			return err
		}
		now := common.GetTimestamp()
		values := map[string]any{
			"status":     newStatus,
			"updated_at": now,
			"closed_at":  int64(0),
		}
		if newStatus == TicketStatusCompleted {
			values["closed_at"] = now
		}
		updated, err := updateTicketStatusTx(tx, ticket.Id, ticket.Status, values)
		if err != nil {
			return err
		}
		if !updated {
			return ErrTicketStatusConflict
		}
		entry.TicketId = ticket.Id
		entry.EntryType = TicketEntryTypeStatusChange
		entry.FromStatus = ticket.Status
		entry.ToStatus = newStatus
		entry.CreatedAt = now
		return createTicketEntryTx(tx, entry)
	})
}

func createTicketTx(tx *dbstore.Handle, ticket *Ticket) error {
	return tx.Create(ticket).Error
}

func createTicketEntryTx(tx *dbstore.Handle, entry *TicketEntry) error {
	return tx.Create(entry).Error
}

func updateTicketFieldsTx(tx *dbstore.Handle, ticketId int, values map[string]any) error {
	return tx.Model(&Ticket{}).Where(clause.Eq{Column: clause.Column{Name: "id"}, Value: ticketId}).Updates(values).Error
}

// updateTicketStatusTx 以工单当前的状态是 fromStatus 为条件更新工单，返回是否命中了行。
func updateTicketStatusTx(tx *dbstore.Handle, ticketId int, fromStatus int, values map[string]any) (bool, error) {
	result := tx.Model(&Ticket{}).Where("? = ? AND ? = ?", clause.Column{Name: "id"}, ticketId, clause.Column{Name: "status"}, fromStatus).Updates(values)
	if result.Error != nil {
		return false, result.Error
	}
	return result.RowsAffected > 0, nil
}

func NewTicket(title string, userId int, ticketType int) *Ticket {
	now := common.GetTimestamp()
	return &Ticket{
		UserId:    userId,
		Title:     title,
		Type:      ticketType,
		Status:    TicketStatusPending,
		CreatedAt: now,
		UpdatedAt: now,
	}
}
