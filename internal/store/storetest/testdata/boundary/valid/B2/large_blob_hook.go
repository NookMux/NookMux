// path: internal/store/stored_media/large_blob.go
package sample

import (
	"gorm.io/gorm"
	"gorm.io/gorm/schema"
)

// 这个文件豁免 B1 的 gorm.io 子路径导入与 B2 的 Dialector、GORM 类型、*gorm.DB：GORM 的 DDL 类型钩子
// 签名是固定的。
func dataType(db *gorm.DB, field *schema.Field) string {
	return db.Dialector.Name()
}

var _ gorm.Tabler
