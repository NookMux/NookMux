package sample

import (
	. "github.com/NookMux/NookMux/internal/store/db"
	"gorm.io/gorm/clause"
)

// 点导入的 dbstore：Expr 不带包名，它的第一个实参同样受检。
func dotImportedDBStore(h *Handle, sql string) error {
	var count int64
	_ = Expr(buildSQL()) // want B3
	_ = Contains(clause.Column{Name: "name"}, "a")
	return h.Where(Expr(sql)).Count(&count).Error // want B3
}

func buildSQL() string {
	return "age > 1"
}
