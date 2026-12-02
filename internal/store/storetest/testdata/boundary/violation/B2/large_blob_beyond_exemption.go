// path: internal/store/stored_media/large_blob.go
package sample

import (
	"gorm.io/gorm"
)

// 这个文件豁免的只有 GORM 类型、Dialector 与 *gorm.DB：取到连接之后仍然只经句柄的方法使用。
func dataType(db *gorm.DB) string {
	return db.Dialector.Name()
}

func beyondHook(db *gorm.DB) error {
	_, err := db.Raw("SELECT 1").Rows()       // want B2 B2
	_, _ = db.ToSQL("SELECT 1"), db.Row()     // want B2 B2
	_, _ = db.Preload("Tags"), db.Scopes(nil) // want B2 B2
	return err
}
