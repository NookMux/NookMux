package sample

import (
	"github.com/NookMux/NookMux/internal/store/db"
	cl "gorm.io/gorm/clause"
)

// 别名导入的 clause：连接类型常量是按导入表解析到 clause 包的选择器，同样放行。
func aliasedJoinTypes(h *dbstore.Handle, out *[]int) error {
	joins := []cl.Join{
		{Type: cl.LeftJoin, Table: cl.Table{Name: "owners"}},
		{Type: cl.RightJoin, Table: cl.Table{Name: "owners"}},
		{Type: cl.InnerJoin, Table: cl.Table{Name: "owners"}},
		{Type: cl.CrossJoin, Table: cl.Table{Name: "owners"}},
	}
	return h.Clauses(cl.From{Joins: joins}).Find(out).Error
}
