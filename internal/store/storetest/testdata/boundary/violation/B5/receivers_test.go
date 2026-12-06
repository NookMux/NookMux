// path: internal/store/db/boundary_sample/receivers_test.go
package sample

import (
	"context"
	"testing"

	"github.com/NookMux/NookMux/internal/store/db"
	"gorm.io/gorm"
)

type rows struct {
	ID int
}

type withHandle struct {
	*dbstore.Handle
}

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
}
