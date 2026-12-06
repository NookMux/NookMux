package sample

import "github.com/NookMux/NookMux/internal/store/db"

type row struct {
	ID int
}

// 连接的表、列与表别名直接写在片段里。
func joinsAndTable(h *dbstore.Handle) error {
	var rows []row
	if err := h.Model(&row{}).Joins("INNER JOIN tokens ON tokens.user_id = users.id").Find(&rows).Error; err != nil { // want B5
		return err
	}
	return h.Table("users u").Find(&rows).Error // want B5
}
