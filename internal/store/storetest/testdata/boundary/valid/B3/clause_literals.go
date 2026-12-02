package sample

import (
	"github.com/NookMux/NookMux/internal/store/db"
	"gorm.io/gorm/clause"
)

const forUpdate = "UPDATE"

// clause.Column 的字面量写字段名，Raw 不写或为字面量 false；clause.Table 的 Raw 同样如此。
// clause.Join 的 Type、clause.Locking 的 Strength 与 Options 是原样写出的 SQL 文本：字符串字面量
// 与包级字符串常量按文本规则检查。GORM 在 Join 的 Type 后面写出 JOIN 与表名。
func literals(h *dbstore.Handle) error {
	var rows []int
	_ = clause.Column{Name: "owner_id"}
	_ = clause.Column{Name: "owner_id", Raw: false}
	_ = clause.Column{}
	_ = []clause.Column{{Name: "owner_id"}, {Name: "status", Raw: false}, {}}
	_ = clause.Table{Name: "rows", Alias: "r", Raw: false}
	_ = []clause.Table{{Name: "rows"}, {Name: "owners"}}
	join := clause.Join{Type: "LEFT OUTER", Table: clause.Table{Name: "owners"}}
	if err := h.Clauses(join).Where("r.owner_id = owners.id").Find(&rows).Error; err != nil {
		return err
	}
	lock := clause.Locking{Strength: forUpdate, Table: clause.Table{Name: "rows"}, Options: "NOWAIT"}
	return h.Clauses(lock).Find(&rows).Error
}
