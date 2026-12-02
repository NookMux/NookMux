package sample

import (
	"github.com/NookMux/NookMux/internal/store/db"
	cl "gorm.io/gorm/clause"
)

// 别名导入的 clause：锁强度常量是按导入表解析到 clause 包的选择器，同样放行。
func aliasedLockingStrengths(h *dbstore.Handle, out *[]int) error {
	update := cl.Locking{Strength: cl.LockingStrengthUpdate, Table: cl.Table{Name: "rows"}}
	share := cl.Locking{Strength: cl.LockingStrengthShare, Table: cl.Table{Name: "rows"}}
	if err := h.Clauses(update).Where("id = ?", 1).Find(out).Error; err != nil {
		return err
	}
	return h.Clauses(share).Where("id = ?", 1).Find(out).Error
}
