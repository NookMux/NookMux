package sample

import (
	"github.com/NookMux/NookMux/internal/store/db"
	"gorm.io/gorm/clause"
)

// clause.Insert、clause.Update、clause.Delete 的 Modifier 原样写进语句，只在部分数据库上可用：不得
// 书写。字符串字面量、包级常量、变量、形参一律报错；按位置书写时同样报错（此时必须写全每个字段）。
const ignore = "IGNORE"

var lowPriority = "LOW_PRIORITY"

type row struct {
	ID   int
	Name string
}

func modifiers(h *dbstore.Handle, mod string, rows *[]row) error {
	err := h.Clauses(clause.Insert{Modifier: "IGNORE"}).Create(rows).Error // want B3
	if err != nil {
		return err
	}
	err = h.Clauses(clause.Update{Modifier: lowPriority}).Where("id = ?", 1).Model(&row{}).Update("name", "x").Error // want B3
	if err != nil {
		return err
	}
	err = h.Clauses(clause.Delete{Modifier: mod}).Where("id = ?", 1).Delete(rows).Error // want B3
	if err != nil {
		return err
	}
	_ = clause.Insert{Modifier: ignore}                                      // want B3
	_ = clause.Insert{Table: clause.Table{Name: "rows"}, Modifier: "IGNORE"} // want B3
	_ = clause.Insert{clause.Table{Name: "rows"}, "IGNORE"}                  // want B3
	_ = clause.Insert{
		clause.Table{Name: "rows"},
		"IGNORE", // want B3
	}
	_ = clause.Update{"LOW_PRIORITY IGNORE", clause.Table{Name: "rows"}} // want B3
	_ = clause.Delete{"QUICK"}                                           // want B3
	_ = []clause.Insert{{Modifier: "IGNORE"}}                            // want B3
	_ = map[string]clause.Update{"u": {Modifier: "LOW_PRIORITY"}}        // want B3
	_ = h.Clauses(clause.Insert{Modifier: "OR IGNORE"}).Create(rows)     // want B3
	return err
}
