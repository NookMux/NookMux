package sample

import (
	"context"

	dbstore "github.com/NookMux/NookMux/internal/store/db"
)

// 经句柄的 SQLDB 取出的连接池、经 CommonDB 取出的连接接口都不带方言，在它们上面执行 SQL 同样是
// 绕过句柄。
func rawAccess(h *dbstore.Handle, ctx context.Context) error {
	raw, err := h.SQLDB() // want B2
	if err != nil {
		return err
	}
	_, err = raw.Query("SELECT IFNULL(id, 0) FROM rows") // want B2
	if err != nil {
		return err
	}
	_ = raw.QueryRow("SELECT IFNULL(id, 0) FROM rows")         // want B2
	_, err = raw.Prepare("UPDATE rows SET id = IFNULL(id, 0)") // want B2
	if err != nil {
		return err
	}
	_, err = h.CommonDB() // want B2
	return err
}
