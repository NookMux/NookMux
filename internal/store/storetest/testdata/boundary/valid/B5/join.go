package sample

import (
	"github.com/NookMux/NookMux/internal/store/db"
	"gorm.io/gorm/clause"
)

// 连接：连接的表、别名与两边的列都经 ? 传入，带表名的列是一个 clause.Column。
func join(h *dbstore.Handle) error {
	var rows []row
	return h.Table("? AS ?", clause.Table{Name: "users"}, clause.Table{Name: "u"}).
		Joins("INNER JOIN ? AS ? ON ? = ?", clause.Table{Name: "tokens"}, clause.Table{Name: "t"}, clause.Column{Table: "t", Name: "user_id"}, clause.Column{Table: "u", Name: "id"}).
		Find(&rows).Error
}
