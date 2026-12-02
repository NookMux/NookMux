package sample

import (
	"github.com/NookMux/NookMux/internal/store/db"
	"github.com/NookMux/NookMux/internal/store/dialect"
	"gorm.io/gorm/clause"
)

type row struct {
	ID   int
	Name string
}

// 方言实现只经句柄的方法使用：按数据库不同的写法都由句柄的方法带着方言完成，资源包不读取句柄的
// 导出字段 Dialect。
func dialectThroughHandle(h *dbstore.Handle, rows *[]row, keyword string) error {
	bucket := h.TimeBucket(clause.Column{Name: "created_time"}, 86400, 0)
	if err := h.Model(&row{}).
		Where(dbstore.Contains(clause.Column{Name: "name"}, keyword)).
		Group(bucket).
		Find(rows).Error; err != nil {
		return err
	}
	if err := h.NullsLast(bucket, true).Find(rows).Error; err != nil {
		return err
	}
	if err := h.InsertIgnore(rows, []string{"id"}); err != nil {
		return err
	}
	return h.Upsert(rows, dialect.UpsertSpec{Key: []string{"id"}, Overwrite: []string{"name"}})
}
