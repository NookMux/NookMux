package sample

import (
	"github.com/NookMux/NookMux/internal/store/db"
	"gorm.io/gorm/clause"
)

// 排序只用 clause.OrderByColumn，每一项调用一次 Order。
func order(h *dbstore.Handle) error {
	var rows []row
	return h.Model(&row{}).
		Order(clause.OrderByColumn{Column: clause.Column{Name: "created_at"}, Desc: true}).
		Order(clause.OrderByColumn{Column: clause.Column{Name: "id"}}).
		Find(&rows).Error
}
