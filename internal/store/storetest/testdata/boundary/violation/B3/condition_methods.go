package sample

import (
	"fmt"

	"github.com/NookMux/NookMux/internal/store/db"
	"gorm.io/gorm/clause"
)

type row struct {
	ID int
}

// Not、Or、Table 的第一个实参与 Where 的条件实参同一套判定：闭集判定与文本规则。
func conditionMethods(h *dbstore.Handle, cond string, column clause.Column) error {
	var rows []row
	if err := h.Not(cond).Find(&rows).Error; err != nil { // want B3
		return err
	}
	if err := h.Or(fmt.Sprintf("id = %d", 1)).Find(&rows).Error; err != nil { // want B3
		return err
	}
	if err := h.Table(cond).Find(&rows).Error; err != nil { // want B3
		return err
	}
	if err := h.Not("IFNULL(id, 0) > 1").Find(&rows).Error; err != nil { // want B3
		return err
	}
	if err := h.Or("name LIKE ?").Find(&rows).Error; err != nil { // want B3
		return err
	}
	return h.Not(column).Find(&rows).Error // want B3
}
