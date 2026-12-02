package sample

import (
	g "gorm.io/gorm"
)

type model struct {
	g.DeletedAt
}

// 别名导入的 GORM 根包：按导入表认出它，同样只能使用 DeletedAt。
var (
	_ = g.Expr("1 = 1") // want B2
	_ *g.DB             // want B2
)
