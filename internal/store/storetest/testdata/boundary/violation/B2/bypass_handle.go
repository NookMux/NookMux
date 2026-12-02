package sample

import (
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	"gorm.io/gorm"
)

type result struct {
	Rows int
}

// 句柄不提供的选择器只会出现在绕过句柄的 GORM 调用里。
func bypass(db *gorm.DB, h *dbstore.Handle) { // want B2
	_, _ = db.Raw("SELECT 1").Rows()                              // want B2 B2
	_, _ = db.Row(), db.Rows()                                    // want B2 B2
	tx := db.Begin()                                              // want B2
	tx.Exec("UPDATE t SET a = 1")                                 // want B2
	tx.SavePoint("sp")                                            // want B2
	tx.RollbackTo("sp")                                           // want B2
	_, _ = tx.Statement, db.Connection                            // want B2 B2
	_, _ = db.Set("k", 1), db.FindInBatches(&result{}, 10, nil)   // want B2 B2
	_, _ = db.CreateInBatches(result{}, 10), db.ToSQL("SELECT 1") // want B2 B2
	tx.Rollback()                                                 // want B2
	tx.Commit()                                                   // want B2
	_ = db.Dialector.Name()                                       // want B2
	_ = db.DB()                                                   // want B2
	_ = h.DB                                                      // want B2
}

// 句柄没有遮蔽的 GORM 方法：它们的结果是不带方言的 GORM 连接。
func unshadowed(h *dbstore.Handle) {
	_, _ = h.Preload("Tags")  // want B2
	_, _ = h.Attrs(result{})  // want B2
	_, _ = h.Assign(result{}) // want B2
	_, _ = h.Scopes(nil)      // want B2
	_, _ = h.InnerJoins("t")  // want B2
	_, _ = h.MapColumns(nil)  // want B2
	_ = result{Rows: 1}.Rows  // want B2
}
