package sample

import (
	"context"

	dbstore "github.com/NookMux/NookMux/internal/store/db"
	"gorm.io/gorm"
)

type model struct {
	gorm.DeletedAt
	Name string
}

var (
	_ gorm.Model           // want B2
	_ []*gorm.DB           // want B2
	_ map[string]*gorm.DB  // want B2
	_ = gorm.Expr("1 = 1") // want B2
)

// 签名里的 GORM 类型与 *gorm.DB。
func typed(db *gorm.DB, opts *gorm.SessionOptions) (*gorm.DB, error) { // want B2 B2 B2
	return db.Session(opts), nil
}

// 读取句柄内嵌的 GORM 字段就脱离了句柄。
func embedded(h *dbstore.Handle, ctx context.Context) {
	_ = h.DB.Where("id = ?", 1)       // want B2
	_ = h.DB.WithContext(ctx)         // want B2
	_ = h.DB.Session(&gorm.Session{}) // want B2 B2
}
