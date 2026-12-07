// path: internal/store/db/identity.go
package sample

import "gorm.io/gorm"

// 查询数据库自身信息的语句（R6）里的系统对象名字按各个库上存储的原样书写；这样的语句只在例外清单
// 登记了 B5 的文件里豁免。
func systemInfo(tx *gorm.DB) (string, error) {
	var identifier string
	err := tx.Raw("SELECT system_identifier FROM pg_control_system()").Scan(&identifier).Error
	return identifier, err
}
