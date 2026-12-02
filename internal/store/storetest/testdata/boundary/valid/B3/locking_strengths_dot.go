package sample

import (
	"github.com/NookMux/NookMux/internal/store/db"
	. "gorm.io/gorm/clause"
)

// 点导入的 clause：锁强度常量不带包名，按名字归属到 clause 包，同样放行。
func dotLockingStrengths(h *dbstore.Handle, out *[]int) error {
	update := Locking{Strength: LockingStrengthUpdate, Table: Table{Name: "rows"}}
	share := Locking{Strength: LockingStrengthShare, Table: Table{Name: "rows"}}
	if err := h.Clauses(update).Where("id = ?", 1).Find(out).Error; err != nil {
		return err
	}
	return h.Clauses(share).Where("id = ?", 1).Find(out).Error
}
