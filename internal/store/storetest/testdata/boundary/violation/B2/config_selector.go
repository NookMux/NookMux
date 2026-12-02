package sample

import (
	"context"

	dbstore "github.com/NookMux/NookMux/internal/store/db"
)

// 句柄内嵌的 Config 取得到的是不带方言的连接池与连接：资源包不得经它绕过句柄，取连接池只在
// 资源包之外经句柄的 SQLDB 进行。
func embeddedConfig(h *dbstore.Handle, ctx context.Context) error {
	_ = h.Config                                                          // want B2
	_, err := h.Config.ConnPool.ExecContext(ctx, "UPDATE rows SET a = 1") // want B2 B2
	if err != nil {
		return err
	}
	handle := h
	_ = handle.Config                                               // want B2
	return h.Config.ConnPool.QueryRowContext(ctx, "SELECT 1").Err() // want B2 B2
}
