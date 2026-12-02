package sample

import (
	handle "github.com/NookMux/NookMux/internal/store/db"
	"gorm.io/gorm/clause"
)

type model struct {
	ID int
}

// Get 与 Name 是禁用的 GORM 方法，只对写法上能确认是句柄的接收者检查：全局句柄、类型写明为
// *dbstore.Handle 的变量与参数，以及它们经句柄的链式方法得到的结果。链式方法即 internal/store/db
// 下全部非测试 Go 文件里 *Handle 上声明的、结果仍是 *Handle 的方法。dbstore 按别名导入时同样按
// 导入表解析。
func handleReceivers(h *handle.Handle) {
	var q *handle.Handle
	_, _ = h.Get("k")                                                 // want B2
	_ = h.Name()                                                      // want B2
	_, _ = handle.DB.Get("k")                                         // want B2
	_ = handle.LOG_DB.Name()                                          // want B2
	_ = h.Model(&model{}).Name()                                      // want B2
	_ = h.Model(&model{}).Where("id = ?", 1).Limit(1).Name()          // want B2
	_ = h.NullsLast(clause.Column{Name: "created_time"}, true).Name() // want B2
	_, _ = q.Get("k")                                                 // want B2
}

func parameter(tx *handle.Handle) {
	_ = tx.Name() // want B2
}

// 事务回调拿到的 tx 类型写明为 *dbstore.Handle，同样受检。
func transaction(h *handle.Handle) error {
	return h.Transaction(func(tx *handle.Handle) error {
		_ = tx.Name() // want B2
		return nil
	})
}
