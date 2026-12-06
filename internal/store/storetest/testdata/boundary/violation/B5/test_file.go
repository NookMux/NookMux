// path: internal/httpapi/controller/boundary_sample/rows_test.go
package sample

import (
	"github.com/NookMux/NookMux/internal/store/db"
	"gorm.io/gorm/clause"
)

// 测试文件里经句柄写出的 SQL 同样受检。
func readRows(name string) error {
	var ids []int
	if err := dbstore.DB.Model(&struct{ Name string }{}).Where("name = ?", name).Pluck("id", &ids).Error; err != nil { // want B5
		return err
	}
	return dbstore.LOG_DB.Table("logs l").Where(clause.Eq{Column: clause.Column{Name: "id"}, Value: 1}).Pluck("id", &ids).Error // want B5
}
