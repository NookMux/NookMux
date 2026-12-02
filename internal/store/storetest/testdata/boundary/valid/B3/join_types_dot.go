package sample

import (
	"github.com/NookMux/NookMux/internal/store/db"
	. "gorm.io/gorm/clause"
)

// 点导入的 clause：连接类型常量不带包名，按名字归属到 clause 包，同样放行。
func dotJoinTypes(h *dbstore.Handle, out *[]int) error {
	joins := []Join{
		{Type: LeftJoin, Table: Table{Name: "owners"}},
		{Type: RightJoin, Table: Table{Name: "owners"}},
		{Type: InnerJoin, Table: Table{Name: "owners"}},
		{Type: CrossJoin, Table: Table{Name: "owners"}},
	}
	return h.Clauses(From{Joins: joins}).Find(out).Error
}
