package sample

import (
	"github.com/NookMux/NookMux/internal/store/db"
	"github.com/samber/lo"
	"gorm.io/gorm/clause"
)

type row struct {
	ID int
}

// 包名限定的调用（lo.Find、lo.First、lo.Distinct）是别的包的函数，不是句柄与连接上的方法：它们
// 的实参不是 SQL 位置。
func packageCalls(h *dbstore.Handle, rows []row, ids []int) error {
	first, _ := lo.First(rows, func(r row) bool { return r.ID > 0 })
	_, _ = lo.Find(rows, func(r row) bool { return r.ID > 0 })
	_ = lo.Distinct(ids)
	return h.Model(&first).Where("id = ?", first.ID).Group(clause.Column{Name: "owner_id"}).Find(&rows).Error
}
