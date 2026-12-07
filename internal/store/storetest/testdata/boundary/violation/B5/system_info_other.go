// path: internal/store/db/identity.go
package sample

import (
	"github.com/NookMux/NookMux/internal/store/db"
	"gorm.io/gorm/clause"
)

// 登记只豁免查询数据库自身信息的语句：登记过的文件里，其它语句中的标识符照样报出；这类语句里直接写出的
// 应用的表名、索引名也报出，语句经 ? 引用应用的表时，直接写出的应用列名同样报出。
func otherStatement(h *dbstore.Handle, username string) error {
	var ids []int
	if err := h.Model(&struct{ Username string }{}).Where("username = ?", username).Pluck("id", &ids).Error; err != nil { // want B5
		return err
	}
	var count int
	if err := h.Raw("SELECT COUNT(*) FROM information_schema.tables WHERE table_name = users.name").Scan(&count).Error; err != nil { // want B5
		return err
	}
	if err := h.Raw("SELECT COUNT(*) FROM pg_tables WHERE tablename = tokens.name OR users.id = 1").Scan(&count).Error; err != nil { // want B5
		return err
	}
	if err := h.Raw("SELECT indexname FROM pg_indexes WHERE indexname = idx_users_username").Scan(&count).Error; err != nil { // want B5
		return err
	}
	return h.Raw("SELECT indexname FROM pg_indexes JOIN ? AS u ON pg_indexes.tablename = u.name", clause.Table{Name: "channels"}).Scan(&count).Error // want B5
}
