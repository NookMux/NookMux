package sample

import (
	"github.com/NookMux/NookMux/internal/store/db"
	"gorm.io/gorm/clause"
)

const (
	byOwner = "owner_id = ?"
	byID
)

type row struct {
	ID   int
	Name string
}

// 受检位置上放行的写法：字符串字面量、包级字符串常量、clause 子句、dbstore.Expr 与
// dbstore.Contains 的结果、条件 map 与 struct。
func queries(h *dbstore.Handle, owner int, keyword string) error {
	var rows []row
	var cond clause.Expression
	conds := []clause.Expression{clause.Eq{Column: clause.Column{Name: "owner_id"}, Value: owner}}
	bucket := h.TimeBucket(clause.Column{Name: "created_time"}, 86400, 0)
	err := h.Model(&row{}).
		Where(byOwner, owner).
		Where(byID, owner).
		Where("created_time >= ?", 1).
		Where(map[string]any{"name": keyword}).
		Where(row{ID: owner}).
		Where(clause.Neq{Column: clause.Column{Name: "name"}, Value: ""}).
		Where(clause.Or(clause.Neq{Column: clause.Column{Name: "name"}, Value: ""}, clause.IN(clause.Column{Name: "id"}, []int{1}))).
		Where(cond).
		Where(conds).
		Where(dbstore.Contains(clause.Column{Name: "name"}, keyword)).
		Where(dbstore.Expr("age > ?", 1)).
		Select("id", "name").
		Distinct("name").
		Joins("JOIN owners ON owners.id = rows.owner_id").
		Having("count(*) > ?", 1).
		Group("owner_id").
		Group(bucket).
		Group("owner_id", bucket).
		Order("created_time DESC").
		Order(clause.OrderByColumn{Column: clause.Column{Name: "id"}, Desc: true}).
		Find(&rows).Error
	if err != nil {
		return err
	}
	var count int64
	return h.Clauses(clause.Expr{SQL: "age > ?", Vars: []any{1}}).Count(&count).Error
}

// map 与 struct 条件：字面量、取地址，以及声明为 map、struct 的变量都放行。
func structConditions(h *dbstore.Handle, owner int) error {
	var rows []row
	byID := row{ID: owner}
	var byName row
	filters := map[string]any{"name": "x"}
	return h.Model(&row{}).
		Where(row{ID: owner}).
		Where(&row{ID: owner}).
		Where(byID).
		Where(&byID).
		Where(byName).
		Where(&byName).
		Where(filters).
		Where(&filters).
		Where(map[string]any{"id": owner}).
		Where(struct{ ID int }{ID: owner}).
		Find(&rows).Error
}

// make、append 与 range 得到的变量按它们写法上的类型判定。
func accumulated(h *dbstore.Handle, ids []int) error {
	var rows []row
	conds := make([]clause.Expression, 0, len(ids))
	for _, id := range ids {
		conds = append(conds, clause.Eq{Column: clause.Column{Name: "owner_id"}, Value: id})
	}
	for _, cond := range conds {
		h = h.Where(cond)
	}
	more := append(conds, clause.Neq{Column: clause.Column{Name: "status"}, Value: 0})
	return h.Where(more).Find(&rows).Error
}
