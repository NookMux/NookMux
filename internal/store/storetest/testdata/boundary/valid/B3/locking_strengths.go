package sample

import (
	"github.com/NookMux/NookMux/internal/store/db"
	"gorm.io/gorm/clause"
)

// clause.Locking 的 Strength 另允许 GORM clause 包的锁强度常量：GORM 在它后面写出锁定的表与选项。
func lockingStrengths(h *dbstore.Handle, out *[]int) error {
	update := clause.Locking{Strength: clause.LockingStrengthUpdate, Table: clause.Table{Name: "rows"}}
	share := clause.Locking{Strength: clause.LockingStrengthShare, Table: clause.Table{Name: "rows"}}
	if err := h.Clauses(update).Where("id = ?", 1).Find(out).Error; err != nil {
		return err
	}
	return h.Clauses(share).Where("id = ?", 1).Find(out).Error
}
