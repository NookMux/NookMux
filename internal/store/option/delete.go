package optionstore

import "github.com/NookMux/NookMux/internal/store/db"

// DeleteOptions 删除 keys 列出的配置项，返回删除的行数；keys 为空时不触库。
// key 是保留字列，条件以 map 给出，列名由 GORM 按主库方言引用。
func DeleteOptions(keys []string) (int64, error) {
	if len(keys) == 0 {
		return 0, nil
	}
	result := dbstore.DB.Where(map[string]any{"key": keys}).Delete(&Option{})
	return result.RowsAffected, result.Error
}
