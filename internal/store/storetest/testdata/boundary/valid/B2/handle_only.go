package sample

import (
	"context"

	"github.com/NookMux/NookMux/internal/domain/shared"
	handle "github.com/NookMux/NookMux/internal/store/db"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type model struct {
	gorm.DeletedAt
	Name string
}

var (
	_ = handle.DB
	_ map[string]*shared.Set[string]
)

// 别名导入的 dbstore：handle.DB 是包级变量，不是句柄内嵌的字段；包名限定的选择器是别的包里的
// 标识符，不是连接上的方法。
func query(h *handle.Handle, ctx context.Context) error {
	var rows []model
	return h.WithContext(ctx).Model(&model{}).Where("id = ?", 1).Limit(10).Find(&rows).Error
}

func condition() clause.Expression {
	return clause.Eq{Column: clause.Column{Name: "id"}, Value: 1}
}

// 资源包不取连接池，也不在连接上直接执行 SQL：查询与事务都只经句柄的方法，事务回调拿到的仍是
// 带同一方言的句柄。
func transaction(h *handle.Handle, ctx context.Context) error {
	return h.WithContext(ctx).Transaction(func(tx *handle.Handle) error {
		return tx.Model(&model{}).Where("id = ?", 1).Update("name", "renamed").Error
	})
}
