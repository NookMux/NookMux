package sample

import (
	"github.com/NookMux/NookMux/internal/store/db"
	. "gorm.io/gorm/clause"
)

// 点导入的 clause：复合字面量的类型名不带包名，同样受检；省略类型的字面量按外层切片的元素类型受检。
func dotImportedClause(h *dbstore.Handle, sql string) error {
	var count int64
	_ = []Expr{{SQL: "IFNULL(id, 0) > ?"}}                                    // want B3
	_ = []Column{{Name: "id", Raw: true}}                                     // want B3
	_ = Column{Name: "created_time", Raw: true}                               // want B3
	_ = Like{Column: Column{Name: "name"}, Value: "%a%"}                      // want B3
	_ = OnConflict{DoNothing: true}                                           // want B3
	_ = NamedExpr{SQL: sql, Vars: []any{1}}                                   // want B3
	return h.Clauses(Expr{SQL: "a || b", Vars: []any{1}}).Count(&count).Error // want B3
}

// 连接类型常量 LeftJoin 被局部声明遮蔽时是局部变量，不是连接类型常量。
func shadowedDotJoin() {
	LeftJoin := JoinType("LEFT JOIN `owners`")
	_ = Join{Type: LeftJoin, Table: Table{Name: "owners"}} // want B3
}
