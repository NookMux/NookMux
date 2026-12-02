package sample

import (
	handle "github.com/NookMux/NookMux/internal/store/db"
)

// 别名导入：本地名是别名。
func aliased() {
	_ = handle.DB                    // want A2
	_ = handle.LOG_DB                // want A2
	_, _ = handle.Open("sqlite", "") // want A2
	_, _ = handle.NewHandle(nil, "") // want A2
	_ = handle.MaxInListItems        // want A2
	if handle.PingDB() != nil {
		_ = handle.ErrNotFound
	}
}
