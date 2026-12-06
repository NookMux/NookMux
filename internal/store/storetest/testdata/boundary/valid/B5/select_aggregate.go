package sample

import (
	"github.com/NookMux/NookMux/internal/store/db"
	"gorm.io/gorm/clause"
)

// 输出别名与聚合：输出别名和聚合函数里的列都经 ? 传入。
func selectAggregate(h *dbstore.Handle) error {
	var rows []row
	if err := h.Table("? AS ?", clause.Table{Name: "users"}, clause.Table{Name: "u"}).
		Select("COUNT(*) AS ?, SUM(?) AS ?", clause.Column{Name: "cnt"}, clause.Column{Table: "u", Name: "id"}, clause.Column{Name: "total"}).
		Find(&rows).Error; err != nil {
		return err
	}
	return h.Model(&row{}).Select("COUNT(DISTINCT ?)", clause.Column{Name: "model_name"}).Find(&rows).Error
}
