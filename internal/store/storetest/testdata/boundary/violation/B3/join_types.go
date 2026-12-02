package sample

import (
	"gorm.io/gorm/clause"
	cl "gorm.io/gorm/clause"
)

func ownerJoin() cl.Join {
	return cl.Join{Type: cl.LeftJoin, Table: cl.Table{Name: "owners"}}
}

// 连接类型常量只认按导入表解析到 clause 包的选择器：同名的局部变量字段不是连接类型常量。
func structField() {
	opts := struct{ LeftJoin clause.JoinType }{LeftJoin: clause.LeftJoin}
	_ = clause.Join{Type: opts.LeftJoin, Table: clause.Table{Name: "owners"}} // want B3
}

// 与别名导入的包名同名的形参在整个函数体里遮蔽了包名：cl.LeftJoin 是形参的字段，不是连接类型常量。
func shadowedAlias(cl struct{ LeftJoin clause.JoinType }) {
	_ = clause.Join{Type: cl.LeftJoin, Table: clause.Table{Name: "owners"}} // want B3
}
