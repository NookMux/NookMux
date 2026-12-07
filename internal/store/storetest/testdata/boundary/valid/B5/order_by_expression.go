package sample

import (
	"github.com/NookMux/NookMux/internal/store/db"
	"gorm.io/gorm/clause"
)

// 按表达式排序：排序项是 clause.OrderBy 的表达式，表达式里的列经 ? 由 clause.Column 传入。
func orderByExpression(h *dbstore.Handle) error {
	var rows []row
	return h.Model(&row{}).
		Clauses(clause.OrderBy{Expression: dbstore.Expr("LOWER(?) ASC, ? ASC", clause.Column{Name: "name"}, clause.Column{Name: "id"})}).
		Find(&rows).Error
}
