package sample

import (
	"github.com/NookMux/NookMux/internal/store/db"
	"gorm.io/gorm/clause"
)

type row struct {
	ID       int
	Username string
}

// B3 的文本规则继续有效：LIKE 没有配 ESCAPE、片段里手写引用符、clause.Column 写 Raw。手写引用符里的
// 名字同时是 B5 的标识符。
func textRules(h *dbstore.Handle, name, keyword string) error {
	var rows []row
	if err := h.Model(&row{}).Where("? LIKE ?", clause.Column{Name: "name"}, keyword).Find(&rows).Error; err != nil { // want B3
		return err
	}
	if err := h.Model(&row{}).Where("`username` = ?", name).Find(&rows).Error; err != nil { // want B3 B5
		return err
	}
	if err := h.Model(&row{}).Where("\"username\" = ?", name).Find(&rows).Error; err != nil { // want B3 B5
		return err
	}
	_ = clause.Column{Name: "username", Raw: true} // want B3
	return h.Model(&row{}).Find(&rows).Error
}
