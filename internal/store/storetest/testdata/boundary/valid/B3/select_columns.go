package sample

import (
	"github.com/NookMux/NookMux/internal/store/db"
)

// Select 的每个字符串实参各成为 SELECT 的一列：都是字符串字面量时逐个按文本规则检查。
func selectColumns(h *dbstore.Handle) error {
	var rows []int
	return h.Select("id", "name", "owner_id").Find(&rows).Error
}
