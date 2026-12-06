package sample

import (
	"github.com/NookMux/NookMux/internal/store/db"
	"gorm.io/gorm/clause"
)

// 只收名字的方法接受单个普通名字（列名），由句柄按方言引用；Select 与 Distinct 的实参也可以是模型字段的
// Go 名字，语句带模型时由 GORM 按字段取列名。文本里只有 ?、关键字与数字的条件同样合规。
func names(h *dbstore.Handle, ids []int) error {
	var rows []row
	var priorities []int
	if err := h.Table("users").Select("id", "username").Distinct("tag").Group("model_name").Find(&rows).Error; err != nil {
		return err
	}
	if err := h.Model(&row{}).Select("ID", "Username").Find(&rows).Error; err != nil {
		return err
	}
	if err := h.Model(&row{}).Where("? IN ?", clause.Column{Name: "id"}, ids).Pluck("priority", &priorities).Error; err != nil {
		return err
	}
	return h.Model(&row{}).Where("1 = 1").Find(&rows).Error
}
