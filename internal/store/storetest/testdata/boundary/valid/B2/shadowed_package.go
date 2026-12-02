package sample

import (
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	"gorm.io/gorm/clause"
)

type row struct {
	ID int
}

// 同名的局部声明遮蔽包名时，声明自己的右值在它的生效范围之前，仍按包名解析：右值里的 dbstore
// 与 clause 是包。
func shadowedPackages(h *dbstore.Handle, id int) error {
	var rows []row
	dbstore := dbstore.Expr("id = ?", id)
	clause := clause.Eq{Column: clause.Column{Name: "id"}, Value: id}
	return h.Where(dbstore).Where(clause).Find(&rows).Error
}
