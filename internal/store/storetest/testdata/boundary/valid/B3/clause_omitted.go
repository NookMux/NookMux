package sample

import (
	"github.com/NookMux/NookMux/internal/store/db"
	"gorm.io/gorm/clause"
)

// 省略类型的 clause 字面量与写全类型的字面量同一套判定：SQL 文本合规、clause.Column 写字段名且
// Raw 不写或为字面量 false 时放行。
func omittedTypes(h *dbstore.Handle, owner int) error {
	var rows []int
	conditions := []clause.Expr{{SQL: "owner_id = ?", Vars: []any{owner}}, {SQL: "status = ?", Vars: []any{1}}}
	keys := []clause.Column{{Name: "owner_id"}, {Name: "status", Raw: false}}
	byName := map[string]clause.Expr{"owner": {SQL: "owner_id = ?", Vars: []any{owner}}}
	_ = keys
	return h.Clauses(conditions[0], byName["owner"]).Find(&rows).Error
}
