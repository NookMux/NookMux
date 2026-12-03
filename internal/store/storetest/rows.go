package storetest

import (
	"sync"
	"testing"

	dbstore "github.com/NookMux/NookMux/internal/store/db"
	"gorm.io/gorm"
)

// InsertRows 把 rows 逐行以 map 行写入 handle 上 model 所指的表。不用结构体 Create：GORM 会把
// 结构体里带 default 标签的零值替换成默认值，写入的数据会失真。也不走 CreateInBatches：
// 模型带默认值列、数据库支持 RETURNING 时，它把回填的主键行追加进批次切片，覆盖调用方
// 切片里下一批的数据。
func InsertRows(t testing.TB, handle *dbstore.Handle, model any, rows []map[string]any) {
	t.Helper()
	for i, row := range rows {
		if err := handle.Model(model).Create(row).Error; err != nil {
			t.Fatalf("写入 %T 第 %d 行失败: %v", model, i+1, err)
		}
	}
}

// StatementRows 按执行顺序记录同一张表上每条语句影响的行数。
type StatementRows struct {
	mu   sync.Mutex
	rows []int64
}

// Take 返回到目前为止记录到的各行数，并清空记录。
func (r *StatementRows) Take() []int64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	rows := r.rows
	r.rows = nil
	return rows
}

// record 是登记在回调里的记录函数：记下 table 这张表上没有出错的语句影响的行数。
func (r *StatementRows) record(table string) func(tx *gorm.DB) {
	return func(tx *gorm.DB) {
		if tx.Error != nil || tx.Statement.Table != table {
			return
		}
		r.mu.Lock()
		r.rows = append(r.rows, tx.RowsAffected)
		r.mu.Unlock()
	}
}

// RecordStatementRows 在 handle 上记录针对 table 的每条 DELETE / UPDATE 语句影响的行数，
// 供断言单条语句影响的行数不超过批大小（软删除模型的删除是一条 UPDATE）。同一个句柄上对同一张表
// 再次登记时替换前一次登记。
func RecordStatementRows(t testing.TB, handle *dbstore.Handle, table string) *StatementRows {
	t.Helper()
	recorded := &StatementRows{}
	record := recorded.record(table)
	callback := "storetest:record_statement_rows:" + table
	if err := handle.Callback().Delete().After("gorm:delete").Register(callback, record); err != nil {
		t.Fatalf("注册 DELETE 语句记录回调失败: %v", err)
	}
	if err := handle.Callback().Update().After("gorm:update").Register(callback, record); err != nil {
		t.Fatalf("注册 UPDATE 语句记录回调失败: %v", err)
	}
	return recorded
}

// RecordCreatedRows 在 handle 上记录针对 table 的每条 INSERT 语句写入的行数。
func RecordCreatedRows(t testing.TB, handle *dbstore.Handle, table string) *StatementRows {
	t.Helper()
	recorded := &StatementRows{}
	callback := "storetest:record_created_rows:" + table
	if err := handle.Callback().Create().After("gorm:create").Register(callback, recorded.record(table)); err != nil {
		t.Fatalf("注册 INSERT 语句记录回调失败: %v", err)
	}
	return recorded
}
