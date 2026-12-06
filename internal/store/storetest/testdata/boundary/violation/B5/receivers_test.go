// path: internal/store/db/boundary_sample/receivers_test.go
package sample

import (
	"context"
	"testing"

	"github.com/NookMux/NookMux/internal/store/db"
	dbschema "github.com/NookMux/NookMux/internal/store/db/schema"
	"gorm.io/gorm"
)

type rows struct {
	ID int
}

type withHandle struct {
	*dbstore.Handle
}

// conn 是 GORM 连接的类型别名。
type conn = *gorm.DB

// newConn 的类型参数的约束是 GORM 连接。
func newConn[T *gorm.DB]() (tx T, err error) { return }

func openPair[M any](t *testing.T) (src *gorm.DB, dst *gorm.DB) { return nil, nil }

// 接收者按写法追溯到句柄或 GORM 连接：闭包变量的调用结果、嵌入了句柄的结构、带类型实参的函数调用的
// 结果、gorm.Open 的结果，以及句柄里嵌入的 GORM 连接上开启的事务。经句柄取到连接池之后直接用
// database/sql 执行的语句不经过 GORM，不在 B5 的范围内。
func receivers(t *testing.T, h *dbstore.Handle) {
	var out []rows
	scope := func() *dbstore.Handle { return h }
	_ = scope().Where("id = ?", 1).Find(&out).Error // want B5

	embedded := withHandle{Handle: h}
	_ = embedded.Where("id = ?", 1).Find(&out).Error // want B5

	src, dst := openPair[rows](t)
	_ = src.Where("id = ?", 1).Find(&out).Error         // want B5
	_ = dst.Exec("DELETE FROM rows WHERE id = 1").Error // want B5

	opened, err := gorm.Open(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	_ = opened.Where("id = ?", 1).Find(&out).Error // want B5

	_, _ = h.SQLDB().ExecContext(context.Background(), "SELECT id FROM rows")

	aliased, err := newConn[conn]()
	if err != nil {
		t.Fatal(err)
	}
	_ = aliased.Where("id = ?", 1).Find(&out).Error // want B5
}

// 接收者的类型是 GORM 连接的类型别名，或约束是 GORM 连接的类型参数时，同样追溯到 GORM 连接。
func viaAliasAndTypeParam(tx conn, other *gorm.DB) {
	var out []rows
	_ = tx.Where("id = ?", 1).Find(&out).Error // want B5
	typed := withTypeParam(other)
	_ = typed.Exec("DELETE FROM rows WHERE id = 1").Error // want B5
}

// withTypeParam 的参数类型是类型参数，约束里的 ~ 表示底层类型是 GORM 连接的类型都算。
func withTypeParam[T ~*gorm.DB](tx T) T { return tx }

// 句柄经接口上声明的方法取得时同样受检。
func viaInterface(ctx dbschema.Context) error {
	var out []rows
	return ctx.DB().Model(&rows{}).Where("id = ?", 1).Find(&out).Error // want B5
}
