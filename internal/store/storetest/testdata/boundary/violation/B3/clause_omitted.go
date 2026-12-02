package sample

import (
	"gorm.io/gorm/clause"
)

// 省略类型的 clause 字面量按外层切片、数组与 map 为它确定的类型受检，与写全类型的字面量一样。
func omittedTypes(sql string) {
	_ = []clause.Expr{{SQL: "IFNULL(id, 0) > ?"}}                  // want B3
	_ = []*clause.Expr{{SQL: "age > 1 || age < 0"}}                // want B3
	_ = []clause.NamedExpr{{SQL: sql}}                             // want B3
	_ = map[string]clause.Expr{"a": {SQL: "IFNULL(a, b)"}}         // want B3
	_ = [2]clause.Expr{{SQL: "id = ?"}, {SQL: "IFNULL(a, b) > 1"}} // want B3
	_ = [][]clause.Expr{{{SQL: "IFNULL(a, b)"}}}                   // want B3
	_ = []clause.Column{{Name: "id", Raw: true}}                   // want B3
	_ = map[string]*clause.Column{"a": {Name: "id", Raw: true}}    // want B3
	_ = []clause.Column{{"", "id", "", false}}                     // want B3
}
