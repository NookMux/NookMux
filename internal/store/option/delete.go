package optionstore

import (
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	"github.com/samber/lo"
)

// DeleteOptions 删除主库上 keys 列出的配置项，返回删除的行数；keys 为空时不触库。
func DeleteOptions(keys []string) (int64, error) {
	return DeleteOptionsTx(dbstore.DB, keys)
}

// DeleteOptionsTx 删除 handle 所连数据库上 keys 列出的配置项，返回删除的行数；keys 为空时不触库。
// key 是保留字列，条件以 map 给出，列名由 GORM 按 handle 所连数据库的方言引用。IN 列表按
// dbstore.MaxInListItems 分块删除，出错时返回此前已删除的行数与错误。handle 带事务时各块都在该事务里执行。
func DeleteOptionsTx(handle *dbstore.Handle, keys []string) (int64, error) {
	var deleted int64
	for _, chunk := range lo.Chunk(keys, dbstore.MaxInListItems) {
		result := handle.Where(map[string]any{"key": chunk}).Delete(&Option{})
		if result.Error != nil {
			return deleted, result.Error
		}
		deleted += result.RowsAffected
	}
	return deleted, nil
}
