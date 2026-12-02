package sample

import (
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	"gorm.io/gorm/clause"
)

type row struct {
	ID int
}

// 同名的局部声明遮蔽了包名：声明生效后这个名字指向局部变量，它的选择器不再按包选择器放行；
// 声明自己的右值在生效范围之前，仍按包名解析。
func shadowedPackages() {
	var dbstore = dbstore.DB
	var rows []row
	dbstore.Exec("DELETE FROM rows")               // want B2
	dbstore.Raw("SELECT id FROM rows").Scan(&rows) // want B2
	tx := dbstore.Begin()                          // want B2
	tx.Commit()                                    // want B2
	clause := dbstore.Begin()                      // want B2
	clause.Commit()                                // want B2
	_ = dbstore.DB                                 // want B2
	_ = clause
}

// 短变量声明的右值同样按包名解析。
func shortDeclaration() {
	dbstore := dbstore.DB
	dbstore.Raw("SELECT 1") // want B2
	_ = dbstore
}

// 形参在整个函数体里生效。
func parameter(dbstore *dbstore.Handle) {
	_ = dbstore.DB // want B2
}

// 包名没有被遮蔽时照常解析：clause 子句与包选择器 dbstore.DB 放行。
func unshadowed(h *dbstore.Handle) error {
	var rows []row
	_ = dbstore.DB
	return h.Where(clause.Eq{Column: clause.Column{Name: "id"}, Value: 1}).Find(&rows).Error
}
