// path: internal/store/boundary_sample/queries_test.go
package sample

import (
	"testing"

	"github.com/NookMux/NookMux/internal/store/db"
	dbschema "github.com/NookMux/NookMux/internal/store/db/schema"
	"gorm.io/gorm/clause"
)

type row struct {
	ID int
}

type holder struct {
	handle *dbstore.Handle
}

func openRows(t *testing.T) (*dbstore.Handle, error) { return nil, nil }

// 测试文件里经句柄写出的 SQL 同样受检：句柄可以来自函数的结果、多值赋值、结构的字段与接口上声明的方法。
func readRows(t *testing.T, h *dbstore.Handle, ctx dbschema.Context, ids []int) error {
	var rows []row
	first, err := openRows(t)
	if err != nil {
		return err
	}
	named := holder{handle: h}
	if err := first.Model(&row{}).Where("? = ?", clause.Column{Name: "id"}, 1).Find(&rows).Error; err != nil {
		return err
	}
	if err := named.handle.Model(&row{}).Where(clause.Eq{Column: clause.Column{Name: "id"}, Value: 1}).Find(&rows).Error; err != nil {
		return err
	}
	return ctx.DB().Model(&row{}).Where("? IN ?", clause.Column{Name: "id"}, ids).Find(&rows).Error
}
