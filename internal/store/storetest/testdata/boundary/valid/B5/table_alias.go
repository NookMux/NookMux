package sample

import (
	"github.com/NookMux/NookMux/internal/store/db"
	"gorm.io/gorm/clause"
)

// 表别名：表名与别名各经一个 ? 由 clause.Table 传入。
func tableAlias(h *dbstore.Handle) error {
	var rows []row
	return h.Table("? AS ?", clause.Table{Name: "users"}, clause.Table{Name: "u"}).Find(&rows).Error
}
