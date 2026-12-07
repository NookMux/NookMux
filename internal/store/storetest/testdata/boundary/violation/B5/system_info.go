// path: internal/store/db/boundary_sample/system_info.go
package sample

import "gorm.io/gorm"

// 查询数据库自身信息的语句只在没有登记的文件里报出：登记按文件进行，这个文件不在例外清单里。
func systemInfo(tx *gorm.DB, table string) error {
	var count int
	return tx.Raw("SELECT COUNT(*) FROM information_schema.tables WHERE table_name = ?", table).Scan(&count).Error // want B5
}
