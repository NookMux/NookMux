// path: internal/store/stored_media/large_blob.go
package sample

import (
	"database/sql" // want B1
	"gorm.io/gorm"
	"gorm.io/gorm/schema"
)

// 这个文件只豁免 GORM 的 DDL 类型钩子签名用到的部分：gorm.io/gorm 的子包与 GORM 类型。
func dataType(db *gorm.DB, _ *schema.Field) string {
	return db.Dialector.Name()
}

var _ = sql.ErrNoRows
