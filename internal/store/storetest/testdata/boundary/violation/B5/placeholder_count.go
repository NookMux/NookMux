// path: internal/store/db/boundary_sample/placeholder_count.go
package sample

import (
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// 片段里的每个 ? 对应跟在它后面的一个参数：字面量留在片段里时不再作为参数传入，? 的个数与参数个数一致。
func placeholderCount(tx *gorm.DB, maxID, high int) error {
	if err := tx.Where("? > ? AND ? <= ? AND ? <> ''", clause.Column{Name: "id"}, maxID, clause.Column{Name: "id"}, high, clause.Column{Name: "other"}, "").Limit(10).Error; err != nil { // want B5
		return err
	}
	if err := tx.Where("? = ? AND ? <> ''", clause.Column{Name: "access_token"}, "").Limit(1).Error; err != nil { // want B5
		return err
	}
	if err := tx.Raw("SELECT ? FROM ?", clause.Column{Name: "id"}, clause.Table{Name: "tokens"}, 1).Scan(&[]int{}).Error; err != nil { // want B5
		return err
	}
	_ = clause.Expr{SQL: "? = ?", Vars: []any{1}}      // want B5
	_ = clause.NamedExpr{SQL: "? = ?", Vars: []any{1}} // want B5
	return nil
}
