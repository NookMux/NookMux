package sample

import (
	"github.com/NookMux/NookMux/internal/store/db"
	. "gorm.io/gorm/clause"
)

type row struct {
	ID int
}

type queries struct {
	owner int
}

// 本包声明的函数或方法只有一个结果、结果是 clause.Expression 或 []clause.Expression 时放行。结果
// 类型名按声明所在文件的导入表解析：这个文件点导入了 clause，类型名不带限定名。
func ownerCondition(owner int) Expression {
	return Eq{Column: Column{Name: "owner_id"}, Value: owner}
}

func (q queries) conditions() []Expression {
	return []Expression{Neq{Column: Column{Name: "status"}, Value: 0}}
}

func createdOrder() OrderByColumn {
	return OrderByColumn{Column: Column{Name: "created_time"}, Desc: true}
}

func localCalls(h *dbstore.Handle, owner int) error {
	var rows []row
	condition := ownerCondition(owner)
	return h.Where(ownerCondition(owner)).
		Where(queries{owner: owner}.conditions()).
		Where(condition).
		Order(createdOrder()).
		Find(&rows).Error
}
