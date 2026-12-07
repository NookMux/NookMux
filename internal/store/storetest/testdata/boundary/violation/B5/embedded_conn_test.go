// path: internal/store/db/boundary_sample/embedded_conn_test.go
package sample

import "github.com/NookMux/NookMux/internal/store/db"

// 句柄里嵌入的 GORM 连接与在它上开启的事务同样是写出 SQL 的位置；连接的类型按声明句柄的文件解析，
// 这个文件自己不导入 gorm。
func embeddedConn(h *dbstore.Handle) {
	var ids []int
	tx := h.DB.Begin()
	_ = tx.Where("id = ?", 1).Find(&ids).Error           // want B5
	_ = h.DB.Raw("SELECT id FROM rows").Scan(&ids).Error // want B5

	// 函数内的字符串常量与字面量一样受检。
	const q = "SELECT id FROM rows WHERE id = ?"
	_ = h.DB.Raw(q, 1).Scan(&ids).Error // want B5
}
