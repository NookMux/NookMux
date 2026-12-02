package sample

import (
	handle "github.com/NookMux/NookMux/internal/store/db"
)

// 别名导入下白名单里的标识符照常引用。
func aliasWhitelist() error {
	if handle.PingDB() != nil {
		return handle.ErrDatabase
	}
	return nil
}
