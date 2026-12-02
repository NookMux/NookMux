package sample

import (
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	"gorm.io/gorm/clause"
)

type row struct {
	ID int
}

// Order 的实参类型只能是字符串与 clause.OrderByColumn；Group 的字符串实参必须是单个普通标识符。
func orderAndGroup(h *dbstore.Handle, age int) error {
	var count int64
	if err := h.Model(&row{}).Order(age).Count(&count).Error; err != nil { // want B3
		return err
	}
	if err := h.Model(&row{}).Order(clause.Eq{Column: clause.Column{Name: "age"}, Value: 1}).Count(&count).Error; err != nil { // want B3
		return err
	}
	if err := h.Model(&row{}).Group("model_name, created_time").Count(&count).Error; err != nil { // want B3
		return err
	}
	return h.Model(&row{}).Group("owner_id", "t.id").Count(&count).Error // want B3
}
