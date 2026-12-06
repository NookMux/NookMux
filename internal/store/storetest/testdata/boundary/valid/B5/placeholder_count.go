// path: internal/store/db/boundary_sample/placeholder_count.go
package sample

import (
	"database/sql"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// 片段里的每个 ? 对应跟在它后面的一个参数。参数以省略号展开时个数在写法上确定不了；片段里带 @ 时参数按
// 名字绑定。这两种写法不按个数判定。
func placeholderCount(tx *gorm.DB, ids []int) error {
	if err := tx.Where("? IN ?", clause.Column{Name: "id"}, ids...).Find(&[]int{}).Error; err != nil {
		return err
	}
	if err := tx.Exec("UPDATE ? SET ? = @name WHERE ? = @id", clause.Table{Name: "users"}, clause.Column{Name: "username"}, clause.Column{Name: "id"}, sql.Named("name", "ada"), sql.Named("id", 1)).Error; err != nil {
		return err
	}
	_ = clause.NamedExpr{SQL: "? = @id", Vars: []any{clause.Column{Name: "id"}, sql.Named("id", 1)}}
	return nil
}
