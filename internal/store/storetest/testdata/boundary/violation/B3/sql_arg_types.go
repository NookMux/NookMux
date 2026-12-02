package sample

import (
	"fmt"

	dbstore "github.com/NookMux/NookMux/internal/store/db"
	"gorm.io/gorm/clause"
)

const byID = "id = ?"

// SQL 位置的实参做闭集判定：放行范围之外的写法一律报错。
func argTypes(h *dbstore.Handle, cond string, column string, age int) error {
	query := "age > ?"
	var count int64
	if err := h.Where(query, age).Count(&count).Error; err != nil { // want B3
		return err
	}
	if err := h.Where(cond, age).Count(&count).Error; err != nil { // want B3
		return err
	}
	if err := h.Where(fmt.Sprintf("%s > ?", column), age).Count(&count).Error; err != nil { // want B3
		return err
	}
	if err := h.Where("age > " + "1").Count(&count).Error; err != nil { // want B3
		return err
	}
	if err := h.Where(buildCondition(age)).Count(&count).Error; err != nil { // want B3
		return err
	}
	if err := h.Where(nil).Count(&count).Error; err != nil { // want B3
		return err
	}
	return h.Where(byID, age).Count(&count).Error
}

// 取地址不改变实参的归类：指向字符串的指针仍然不能放进 SQL 位置。
func addressed(h *dbstore.Handle, age int) error {
	query := "age > ?"
	var count int64
	return h.Where(&query, age).Count(&count).Error // want B3
}

func buildCondition(age int) string {
	return fmt.Sprintf("age > %d", age)
}

// 函数内的常量不在包级常量之列。
func localConst(h *dbstore.Handle) error {
	const q = "id = ?"
	var count int64
	return h.Where(q, 1).Count(&count).Error // want B3
}

// 变量放行的条件：类型是 clause 的子句，或是由句柄 TimeBucket 得到的 clause.Column。
func variables(h *dbstore.Handle) error {
	var count int64
	var cond clause.Expression
	conds := []clause.Expression{clause.Eq{Column: clause.Column{Name: "id"}, Value: 1}}
	eq := clause.Neq{Column: clause.Column{Name: "name"}, Value: ""}
	column := clause.Column{Name: "age"}
	bucket := h.TimeBucket(clause.Column{Name: "created_time"}, 86400, 0)
	var day clause.Column = h.TimeBucket(clause.Column{Name: "created_time"}, 86400, 0)
	if err := h.Where(cond).Where(conds).Where(eq).Group(bucket).Group(day).Count(&count).Error; err != nil {
		return err
	}
	return h.Select(column).Count(&count).Error // want B3
}

// range 得到的普通 clause.Column 变量与迭代键不在放行范围内。
func ranged(h *dbstore.Handle) error {
	var count int64
	for i, column := range []clause.Column{{Name: "age"}} {
		if err := h.Where(i).Count(&count).Error; err != nil { // want B3
			return err
		}
		if err := h.Select(column).Count(&count).Error; err != nil { // want B3
			return err
		}
	}
	return nil
}
