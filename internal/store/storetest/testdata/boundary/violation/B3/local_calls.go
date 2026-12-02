package sample

import (
	"fmt"

	dbstore "github.com/NookMux/NookMux/internal/store/db"
	"gorm.io/gorm/clause"
)

type row struct {
	ID int
}

type queries struct {
	owner int
}

// 本包声明的函数或方法：结果的名额不是一个，或者结果类型不是 clause.Expression、[]clause.Expression
// 时，调用的结果不能放进 SQL 位置。
func localCalls(h *dbstore.Handle, age int) error {
	var rows []row
	if err := h.Where(textCondition(age)).Find(&rows).Error; err != nil { // want B3
		return err
	}
	if err := h.Where(columnCondition()).Find(&rows).Error; err != nil { // want B3
		return err
	}
	if err := h.Where(twoConditions(age)).Find(&rows).Error; err != nil { // want B3
		return err
	}
	if err := h.Where(nothing(age)).Find(&rows).Error; err != nil { // want B3
		return err
	}
	if err := h.Where(queries{}.methodCondition()).Find(&rows).Error; err != nil { // want B3
		return err
	}
	condition := textCondition
	if err := h.Where(condition(age)).Find(&rows).Error; err != nil { // want B3
		return err
	}
	return h.Order(textOrder()).Find(&rows).Error // want B3
}

// 别的包的函数不是本包声明的函数；名字被同名的局部声明遮蔽时，调用的也不是本包声明的函数。
func externalCall(h *dbstore.Handle, age int) error {
	var rows []row
	return h.Where(fmt.Sprintf("age > %d", age)).Find(&rows).Error // want B3
}

func shadowedCall(h *dbstore.Handle, cond func() clause.Expression) error {
	var rows []row
	return h.Where(cond()).Find(&rows).Error // want B3
}

func textCondition(age int) string         { return "age > 1" }
func columnCondition() clause.Column       { return clause.Column{Name: "age"} }
func twoConditions(age int) (string, int)  { return "age > ?", age }
func nothing(age int)                      {}
func (queries) methodCondition() clause.Eq { return clause.Eq{Column: "age", Value: 1} }
func textOrder() string                    { return "age DESC" }
