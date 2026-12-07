package sample

import (
	"github.com/NookMux/NookMux/internal/store/db"
	"gorm.io/gorm/clause"
)

type row struct {
	ID       int
	Username string
	Email    string
}

// 条件：列名经 ? 由 clause.Column 传入，等值条件也可以写成结构化的 clause.Eq。
func condition(h *dbstore.Handle, name, email string, owner int) error {
	var rows []row
	if err := h.Model(&row{}).Where("? = ? OR ? = ?", clause.Column{Name: "username"}, name, clause.Column{Name: "email"}, email).Find(&rows).Error; err != nil {
		return err
	}
	return h.Model(&row{}).Where(clause.Eq{Column: clause.Column{Name: "id"}, Value: owner}).Find(&rows).Error
}
