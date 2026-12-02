package sample

import (
	"github.com/NookMux/NookMux/internal/store/db"
)

type row struct {
	ID int
}

// 同一条调用链上出现 Limit 或 Offset 后，不得以 Delete 或 Update 类方法结尾。
func limitedWrites(h *dbstore.Handle) error {
	err := h.Model(&row{}).Where("id = ?", 1).Limit(1).Delete(&row{}).Error // want B4
	if err != nil {
		return err
	}
	err = h.Model(&row{}).Where("id = ?", 1).Offset(10).Update("name", "x").Error // want B4
	if err != nil {
		return err
	}
	err = h.Model(&row{}).Where("id = ?", 1).Limit(1).UpdateColumn("name", "x").Error // want B4
	if err != nil {
		return err
	}
	err = h.Model(&row{}).
		Where("id = ?", 1).
		Offset(10).
		UpdateColumns(map[string]any{"name": "x"}).Error // want B4
	if err != nil {
		return err
	}
	return h.Model(&row{}).
		Where("id = ?", 1).
		Limit(1).
		Updates(map[string]any{"name": "x"}).Error // want B4
}
