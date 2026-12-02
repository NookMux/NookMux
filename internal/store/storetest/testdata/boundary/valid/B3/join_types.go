package sample

import (
	"github.com/NookMux/NookMux/internal/store/db"
	"gorm.io/gorm/clause"
)

// clause.Join 的 Type 另允许 GORM clause 包的连接类型常量：GORM 在它后面写出 JOIN 与表名。
func joinTypes(h *dbstore.Handle, out *[]int) error {
	joins := []clause.Join{
		{Type: clause.LeftJoin, Table: clause.Table{Name: "owners"}},
		{Type: clause.RightJoin, Table: clause.Table{Name: "owners"}},
		{Type: clause.InnerJoin, Table: clause.Table{Name: "owners"}},
		{Type: clause.CrossJoin, Table: clause.Table{Name: "owners"}},
	}
	if err := h.Clauses(clause.Join{Type: clause.LeftJoin, Table: clause.Table{Name: "owners"}}).Find(out).Error; err != nil {
		return err
	}
	return h.Clauses(clause.From{Joins: joins}).Find(out).Error
}
