package sample

import (
	"context"

	dbstore "github.com/NookMux/NookMux/internal/store/db"
)

// ConnPool 是句柄内嵌的 GORM 连接提升到句柄上的连接池字段，与 Config.ConnPool 是同一个连接池。
// 写法上不带 Config，取到的连接同样不带方言；在它上面执行的 SQL 不经句柄的任何方法，B3 的文本
// 规则也看不到（下面的 IFNULL 与 || 属于此类）。资源包不得取得连接池。
func promotedConnPool(h *dbstore.Handle, ctx context.Context) error {
	pool := h.ConnPool // want B2
	_, err := pool.ExecContext(ctx, "UPDATE rows SET a = IFNULL(b, 1)")
	if err != nil {
		return err
	}
	_, err = h.ConnPool.ExecContext(ctx, "UPDATE rows SET a = IFNULL(b, 1)") // want B2
	if err != nil {
		return err
	}
	var rows []int
	tx := h.Find(&rows)
	_ = tx.ConnPool // want B2
	var n int
	row := h.ConnPool.QueryRowContext(ctx, "SELECT COUNT(*) FROM rows a JOIN rows b ON a.x || b.y") // want B2
	return row.Scan(&n)
}
