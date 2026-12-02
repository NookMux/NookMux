package sample

import (
	"github.com/NookMux/NookMux/internal/store/db"
)

// 包名 dbstore 与目录名 db 不一致：按导入表取包名，不按目录名。
func refs() {
	_ = dbstore.DB                    // want A2
	_ = dbstore.LOG_DB                // want A2
	_, _ = dbstore.Open("sqlite", "") // want A2
	_ = dbstore.NewHandle             // want A2
	_ = dbstore.MaxInListItems        // want A2
}
