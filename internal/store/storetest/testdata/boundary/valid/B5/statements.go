// path: internal/store/db/boundary_sample/statements.go
package sample

import (
	"github.com/NookMux/NookMux/internal/store/db"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// 语句里的类型名与各库的固定写法是关键字；表名与列名一律经 ? 传入。
func statements(tx *gorm.DB, table, column string) error {
	if err := tx.Exec("CREATE TABLE ? (? INTEGER PRIMARY KEY, ? text)", clause.Table{Name: table}, clause.Column{Name: "id"}, clause.Column{Name: column}).Error; err != nil {
		return err
	}
	if err := tx.Exec("ALTER TABLE ? ALTER COLUMN ? TYPE text USING ?::text", clause.Table{Name: table}, clause.Column{Name: column}, clause.Column{Name: column}).Error; err != nil {
		return err
	}
	if err := tx.Exec("SELECT setval(?::regclass, ?, ?)", "seq", 1, 1).Error; err != nil {
		return err
	}
	_ = dbstore.Expr("? LIKE ? ESCAPE '!'", clause.Column{Name: "name"}, "a!")
	_ = clause.Expr{SQL: "? = ?", Vars: []any{clause.Column{Name: "id"}, 1}}
	_ = clause.NamedExpr{SQL: "? = ?", Vars: []any{clause.Column{Name: "id"}, 1}}
	return tx.Raw("SELECT ? FROM ? ORDER BY ?", clause.Column{Name: "id"}, clause.Table{Name: table}, clause.Column{Name: column}).Error
}
