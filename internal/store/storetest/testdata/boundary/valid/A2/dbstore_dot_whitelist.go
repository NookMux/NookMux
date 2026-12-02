package sample

import (
	. "github.com/NookMux/NookMux/internal/store/db"
)

// 点导入下白名单里的标识符照常引用。
func dotWhitelist() error {
	if PingDB() != nil {
		return ErrDatabase
	}
	if MainKind() == "" {
		return ErrNotFound
	}
	return nil
}
