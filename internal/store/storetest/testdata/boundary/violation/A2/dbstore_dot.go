package sample

import (
	. "github.com/NookMux/NookMux/internal/store/db"
)

// 点导入：标识符不带包名，导出的名字按名字归属到 dbstore。
func dotted() {
	_ = DB                    // want A2
	_ = LOG_DB                // want A2
	_, _ = Open("sqlite", "") // want A2
	_, _ = NewHandle(nil, "") // want A2
	_ = MaxInListItems        // want A2
	if PingDB() != nil {
		_ = ErrNotFound
	}
}

// 同名的局部声明遮蔽点导入的名字：这里的 DB 是参数。
func shadowed(DB int) int {
	return DB
}
