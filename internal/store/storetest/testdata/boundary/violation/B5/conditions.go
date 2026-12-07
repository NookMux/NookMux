package sample

import "github.com/NookMux/NookMux/internal/store/db"

type row struct {
	ID       int
	Username string
	Email    string
}

// 条件与内联条件里写了列名，或一个字符串里写了带表名的列。
func conditions(h *dbstore.Handle, name, email, affCode string, enabled bool) error {
	var rows []row
	var first row
	if err := h.Model(&row{}).Where("username = ?", name).Find(&rows).Error; err != nil { // want B5
		return err
	}
	if err := h.Model(&row{}).Where("username = ? OR email = ?", name, email).Find(&rows).Error; err != nil { // want B5
		return err
	}
	if err := h.Model(&row{}).Where("logs.model_name = ?", name).Find(&rows).Error; err != nil { // want B5
		return err
	}
	if err := h.First(&first, "aff_code = ?", affCode).Error; err != nil { // want B5
		return err
	}
	return h.Find(&rows, "enabled = ?", enabled).Error // want B5
}
