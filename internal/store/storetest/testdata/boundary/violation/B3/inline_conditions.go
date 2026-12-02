package sample

import (
	"fmt"

	dbstore "github.com/NookMux/NookMux/internal/store/db"
)

type row struct {
	ID int
}

// First、Take、Last、Find、FirstOrInit、FirstOrCreate、Delete 的内联条件是第一个实参之后的那个
// 实参，与 Where 的条件实参同一套判定；Pluck 的第一个实参是一列的 SQL 文本。
func inlineConditions(h *dbstore.Handle, id int, cond string, column string) error {
	var rows []row
	var first row
	var ids []int
	if err := h.Find(&rows, "IFNULL(id, 0) > ?", 1).Error; err != nil { // want B3
		return err
	}
	if err := h.First(&first, "IFNULL(a, b) > 1").Error; err != nil { // want B3
		return err
	}
	if err := h.Take(&first, cond, id).Error; err != nil { // want B3
		return err
	}
	if err := h.Last(&first, fmt.Sprintf("id = %d", id)).Error; err != nil { // want B3
		return err
	}
	if err := h.Find(&rows, []int{id, 2}).Error; err != nil { // want B3
		return err
	}
	if err := h.First(&first, id).Error; err != nil { // want B3
		return err
	}
	if err := h.FirstOrInit(&first, "IFNULL(id, 0) > 1").Error; err != nil { // want B3
		return err
	}
	if err := h.FirstOrCreate(&first, cond).Error; err != nil { // want B3
		return err
	}
	if err := h.Delete(&rows, "IFNULL(id, 0) > ?", 1).Error; err != nil { // want B3
		return err
	}
	if err := h.Delete(&rows, cond, id).Error; err != nil { // want B3
		return err
	}
	if err := h.Delete(&rows, fmt.Sprintf("id = %d", id)).Error; err != nil { // want B3
		return err
	}
	if err := h.Delete(&rows, id).Error; err != nil { // want B3
		return err
	}
	if err := h.Delete(&rows, column).Error; err != nil { // want B3
		return err
	}
	if err := h.Model(&row{}).Pluck("IFNULL(id, 0)", &ids).Error; err != nil { // want B3
		return err
	}
	return h.Model(&row{}).Pluck(column, &ids).Error // want B3
}
