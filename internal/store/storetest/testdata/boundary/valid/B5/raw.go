// path: internal/store/db/boundary_sample/raw.go
package sample

import (
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// Raw 的语句里，列、表与条件里的列各经一个 ? 传入。
func raw(tx *gorm.DB, username string) error {
	var ids []int
	return tx.Raw("SELECT ? FROM ? WHERE ? = ?", clause.Column{Name: "id"}, clause.Table{Name: "users"}, clause.Column{Name: "username"}, username).Scan(&ids).Error
}
