package sample

import (
	. "gorm.io/gorm"
)

type model struct {
	DeletedAt
	Name string
}

// 点导入 gorm.io/gorm 的文件只用 DeletedAt；空白标识符不是来自点导入的引用。
func dotImported(row *model) error {
	_ = row.Name
	return nil
}
