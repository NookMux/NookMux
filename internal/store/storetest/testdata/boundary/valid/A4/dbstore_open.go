// path: internal/store/db/open.go
package sample

import (
	"github.com/NookMux/NookMux/internal/infra/db"
)

// dbstore 目录下的文件依赖 internal/infra/db 的 DSN 函数与类型常量。
func sqliteDSN(dsn string) (string, error) {
	return db.NormalizeSQLiteDsn(dsn)
}
