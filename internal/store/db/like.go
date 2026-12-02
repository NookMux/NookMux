package dbstore

import (
	"strings"

	"gorm.io/gorm/clause"
)

// EscapeLike 转义 LIKE 模式里的 !、%、_，转义字符是 !。转义后的模式只按字面匹配，
// 所在的 LIKE 须带 ESCAPE '!'。
func EscapeLike(s string) string {
	s = strings.ReplaceAll(s, "!", "!!")
	s = strings.ReplaceAll(s, "%", "!%")
	return strings.ReplaceAll(s, "_", "!_")
}

// Contains 返回「column 包含 keyword」的条件：keyword 经 EscapeLike 转义后两侧加 %，
// 语句带 ESCAPE '!'，只匹配字面子串。
func Contains(column clause.Column, keyword string) clause.Expression {
	return clause.Expr{SQL: "? LIKE ? ESCAPE '!'", Vars: []any{column, "%" + EscapeLike(keyword) + "%"}}
}
