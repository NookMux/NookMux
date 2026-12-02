package sample

import (
	"github.com/NookMux/NookMux/internal/store/db"
	"gorm.io/gorm/clause"
)

type row struct {
	ID   int
	Name string
}

// clause.Insert、clause.Update、clause.Delete 的字面量不写 Modifier：修饰符没有六库通用的写法，
// 只插入语句用句柄的 InsertIgnore。
func modifiers(h *dbstore.Handle, rows *[]row) error {
	_ = clause.Insert{Table: clause.Table{Name: "rows"}}
	_ = clause.Update{Table: clause.Table{Name: "rows"}}
	_ = clause.Delete{}
	_ = []clause.Insert{{}, {Table: clause.Table{Name: "rows"}}}
	if err := h.Clauses(clause.Insert{Table: clause.Table{Name: "rows"}}).Create(rows).Error; err != nil {
		return err
	}
	return h.InsertIgnore(rows, []string{"id"})
}
