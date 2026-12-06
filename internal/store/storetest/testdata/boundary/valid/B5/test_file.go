// path: internal/store/boundary_sample/queries_test.go
package sample

import (
	"testing"

	"github.com/NookMux/NookMux/internal/store/db"
	"gorm.io/gorm/clause"
)

type row struct {
	ID int
}

type holder struct {
	handle *dbstore.Handle
}

func openRows(t *testing.T) (*dbstore.Handle, error) { return nil, nil }

// 测试文件里经句柄写出的 SQL 同样受检：句柄可以来自函数的结果、多值赋值与结构的字段。
func readRows(t *testing.T, h *dbstore.Handle) error {
	var rows []row
	first, err := openRows(t)
	if err != nil {
		return err
	}
	named := holder{handle: h}
	if err := first.Model(&row{}).Where("? = ?", clause.Column{Name: "id"}, 1).Find(&rows).Error; err != nil {
		return err
	}
	return named.handle.Model(&row{}).Where(clause.Eq{Column: clause.Column{Name: "id"}, Value: 1}).Find(&rows).Error
}
