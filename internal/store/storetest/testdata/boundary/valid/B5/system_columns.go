// path: internal/store/db/legacy_unique_constraints_test.go
package sample

import "gorm.io/gorm"

// 查询数据库自身信息的语句里没有应用的表时，与应用的列名同名的单词是数据库自身对象的列（sqlite_master 的
// name、type）：这样的语句在登记了 B5 例外的文件里豁免。
func systemColumns(tx *gorm.DB, table string) error {
	var names []string
	return tx.Raw("SELECT name FROM sqlite_master WHERE type = 'index' AND tbl_name = ? AND name NOT LIKE 'sqlite_%'", table).Scan(&names).Error
}
