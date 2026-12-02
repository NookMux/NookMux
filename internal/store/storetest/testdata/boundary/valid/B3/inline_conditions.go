package sample

import (
	"github.com/NookMux/NookMux/internal/store/db"
	"gorm.io/gorm/clause"
)

type row struct {
	ID int
}

// First、Take、Last、Find、FirstOrInit、FirstOrCreate、Delete 的内联条件放行的写法与 Where 的条件
// 实参相同，内联条件之后的实参是绑定值；Pluck 的列是字符串字面量时按文本规则检查。
func inlineConditions(h *dbstore.Handle, owner int, ids []int) error {
	var rows []row
	var first row
	conditions := []clause.Expression{clause.Eq{Column: clause.Column{Name: "owner_id"}, Value: owner}}
	if err := h.Find(&rows).Error; err != nil {
		return err
	}
	if err := h.Find(&rows, "owner_id IN ?", ids).Error; err != nil {
		return err
	}
	if err := h.Find(&rows, map[string]any{"owner_id": owner}).Error; err != nil {
		return err
	}
	if err := h.Find(&rows, &row{ID: owner}).Error; err != nil {
		return err
	}
	if err := h.Find(&rows, conditions).Error; err != nil {
		return err
	}
	if err := h.First(&first, "owner_id = ?", owner).Error; err != nil {
		return err
	}
	if err := h.Take(&first, clause.Neq{Column: clause.Column{Name: "status"}, Value: 0}).Error; err != nil {
		return err
	}
	if err := h.Last(&first, "owner_id = ?", owner).Error; err != nil {
		return err
	}
	if err := h.FirstOrInit(&first, "owner_id = ?", owner).Error; err != nil {
		return err
	}
	if err := h.FirstOrCreate(&first, row{ID: owner}).Error; err != nil {
		return err
	}
	if err := h.Where("owner_id = ?", owner).Delete(&rows).Error; err != nil {
		return err
	}
	if err := h.Delete(&rows, "owner_id IN ?", ids).Error; err != nil {
		return err
	}
	if err := h.Delete(&rows, map[string]any{"owner_id": owner}).Error; err != nil {
		return err
	}
	if err := h.Delete(&rows, clause.Neq{Column: clause.Column{Name: "status"}, Value: 0}).Error; err != nil {
		return err
	}
	if err := h.Delete(&rows, conditions).Error; err != nil {
		return err
	}
	return h.Model(&row{}).Pluck("owner_id", &ids).Error
}
