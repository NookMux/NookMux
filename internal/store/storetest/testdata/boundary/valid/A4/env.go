// path: internal/app/env.go
package sample

import (
	infradb "github.com/NookMux/NookMux/internal/infra/db"
)

// internal/app/env.go 读取 SQLite 库文件路径。
func loadEnv(path string) {
	infradb.SQLitePath = path
}
