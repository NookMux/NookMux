package sample

import (
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	"gorm.io/gorm/clause"
)

// 原始列只来自句柄的 TimeBucket：clause.Column 的字面量写字段名，Raw 只能不写或为字面量 false。
// clause.Expr 的 SQL 同样受文本规则约束；Like 与 OnConflict 不得使用。
const rawColumn = true

var rawColumnByDefault = true

func literals(h *dbstore.Handle, sql string, raw bool) error {
	var count int64
	_ = clause.Column{Name: "created_time", Raw: true}                           // want B3
	_ = clause.Column{"", "created_time", "", true}                              // want B3
	_ = clause.Column{Name: "created_time", Raw: rawColumn}                      // want B3
	_ = clause.Column{Name: "created_time", Raw: rawColumnByDefault}             // want B3
	_ = clause.Column{Name: "created_time", Raw: raw}                            // want B3
	_ = clause.Column{Name: "created_time", Raw: !raw}                           // want B3
	err := h.Clauses(clause.Expr{SQL: "age > 1 || age < 0"}).Count(&count).Error // want B3
	if err != nil {
		return err
	}
	err = h.Clauses(clause.NamedExpr{SQL: sql, Vars: []any{1}}).Count(&count).Error // want B3
	if err != nil {
		return err
	}
	err = h.Clauses(clause.Expr{SQL: buildSQL()}).Count(&count).Error // want B3
	if err != nil {
		return err
	}
	_ = dbstore.Expr(buildSQL())                                       // want B3
	_ = clause.Like{Column: clause.Column{Name: "name"}, Value: "%a%"} // want B3
	_ = clause.OnConflict{DoNothing: true}                             // want B3
	return err
}

func buildSQL() string {
	return "age > 1"
}
