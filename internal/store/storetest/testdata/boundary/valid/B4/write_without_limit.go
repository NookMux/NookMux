package sample

import (
	"github.com/NookMux/NookMux/internal/store/db"
)

type row struct {
	ID int
}

// 链上没有 Limit 或 Offset 的写入，以及带 Limit 或 Offset 的查询。
func writes(h *dbstore.Handle) error {
	if err := h.Model(&row{}).Where("id = ?", 1).Delete(&row{}).Error; err != nil {
		return err
	}
	var rows []row
	if err := h.Model(&row{}).Where("id = ?", 1).Limit(10).Find(&rows).Error; err != nil {
		return err
	}
	return h.Model(&row{}).Where("id > ?", 1).
		Updates(map[string]any{"name": "x"}).
		Limit(10).
		Find(&rows).Error
}
