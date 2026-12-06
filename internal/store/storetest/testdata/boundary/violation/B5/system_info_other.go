// path: internal/store/db/identity.go
package sample

import "github.com/NookMux/NookMux/internal/store/db"

// 登记只豁免查询数据库自身信息的语句：登记过的文件里，其它语句中的标识符照样报出。
func otherStatement(h *dbstore.Handle, username string) error {
	var ids []int
	return h.Model(&struct{ Username string }{}).Where("username = ?", username).Pluck("id", &ids).Error // want B5
}
