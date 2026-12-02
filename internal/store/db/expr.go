package dbstore

import "gorm.io/gorm/clause"

// Expr 等同于 gorm.Expr：带绑定参数的 SQL 片段。列名用 clause.Column 传入，会被正确引用；
// 句柄作子查询传入时取出它的 GORM 连接。
func Expr(sql string, vars ...any) clause.Expr {
	return clause.Expr{SQL: sql, Vars: unwrap(vars)}
}
