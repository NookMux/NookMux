// path: internal/store/db/boundary_sample/raw.go
package sample

import (
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// Raw 的语句里每个带表名的列占了一个 ?，渲染出来是四个带引号的名字连在一起：一个带表名的列只对应
// 一个 ?。
func raw(tx *gorm.DB) error {
	var rows []int
	return tx.Raw("SELECT ?.? FROM ? AS ? INNER JOIN ? AS ? ON ?.? = ?.?", clause.Column{Table: "u", Name: "id"}, clause.Table{Name: "users"}, clause.Table{Name: "u"}, clause.Table{Name: "tokens"}, clause.Table{Name: "t"}, clause.Column{Table: "t", Name: "user_id"}, clause.Column{Table: "u", Name: "id"}).Scan(&rows).Error // want B5
}
