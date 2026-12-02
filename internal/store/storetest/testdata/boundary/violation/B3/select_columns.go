package sample

import (
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	"gorm.io/gorm/clause"
)

// Select 的每个字符串实参各成为 SELECT 的一列：第二个及之后的实参同样受闭集判定与文本规则约束。
func selectColumns(h *dbstore.Handle, column clause.Column) error {
	var rows []int
	if err := h.Select("id", "IFNULL(id, 0) AS id2").Find(&rows).Error; err != nil { // want B3
		return err
	}
	return h.Select("id", column).Find(&rows).Error // want B3
}

// 第二个及之后的实参与第一个实参同一套闭集判定：放行范围之外的写法同样报错。
func selectBindValue(h *dbstore.Handle, age int) error {
	var rows []int
	return h.Select("age > ?", age).Find(&rows).Error // want B3
}
