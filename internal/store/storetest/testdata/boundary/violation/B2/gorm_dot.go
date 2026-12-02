package sample

import (
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	. "gorm.io/gorm"
)

type model struct {
	DeletedAt
}

// 点导入 gorm.io/gorm：不带限定名的引用都来自它，只能使用 DeletedAt。
func dotImported(h *dbstore.Handle) error {
	var rows []model
	return DB.Where("id = ?", 1).Find(&rows).Error // want B2
}
