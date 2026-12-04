// ticket.go 是工单模型（Ticket、TicketEntry）的结构副本，取阶段 2 发布时的结构，之后不再随模型改动。

package frozenmodels

import (
	"gorm.io/gorm"
)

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
