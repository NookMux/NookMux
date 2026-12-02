package sample

import (
	dbstore "github.com/NookMux/NookMux/internal/store/db"
)

type options struct {
	Dialect string
}

// Dialect 是句柄的导出字段：方言实现只经句柄的方法使用，资源包不得读取它。这个选择器按名字一律
// 检查，不看接收者。
func dialectField(h *dbstore.Handle, opts options) {
	_ = h.Dialect              // want B2
	_ = h.Dialect.Kind()       // want B2
	_ = dbstore.DB.Dialect     // want B2
	_ = dbstore.LOG_DB.Dialect // want B2
	_ = opts.Dialect           // want B2
}
