package sample

import (
	"github.com/NookMux/NookMux/internal/store/db"
)

type row struct {
	Name string
}

// 文本规则约束的是 SQL 文本。绑定值里的分号是数据：Where 的第一个实参之后的实参是绑定值，不是
// SQL 文本。
func bindValues(h *dbstore.Handle, rows *[]row) error {
	return h.Where("name = ?", "a;b").Find(rows).Error
}
