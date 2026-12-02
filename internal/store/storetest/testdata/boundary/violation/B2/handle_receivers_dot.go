package sample

import (
	. "github.com/NookMux/NookMux/internal/store/db"
)

// 点导入 dbstore：全局句柄与类型名不带包名，按名字归属到点导入的包，同样受检。
func dotImportedReceivers(h *Handle, value any) {
	_, _ = h.Get("k")         // want B2
	_ = DB.Name()             // want B2
	_, _ = LOG_DB.Get("k")    // want B2
	_ = h.Model(value).Name() // want B2
}
