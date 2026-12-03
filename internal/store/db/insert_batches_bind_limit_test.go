package dbstore_test

import (
	"slices"
	"testing"

	dbstore "github.com/NookMux/NookMux/internal/store/db"
	"github.com/NookMux/NookMux/internal/store/dialect"
	"github.com/NookMux/NookMux/internal/store/storetest"
	"gorm.io/gorm"
)

// smallBindDialect 是把绑定参数上限改成 1000 的方言：其余能力原样取自 SQLite 方言。
type smallBindDialect struct{ dialect.Dialect }

func (smallBindDialect) MaxBindParams() int { return 1000 }

// TestInsertBatchesHonorsDialectBindParams InsertBatches 的批大小同时受方言的 MaxBindParams() 约束：
// 65 列的模型，方言给 1000 个绑定时每批不超过 1000 ÷ 65 = 15 行。
func TestInsertBatchesHonorsDialectBindParams(t *testing.T) {
	const columns = 65
	base, _ := openSQLiteRecorded(t)
	sqliteDialect, err := dialect.For(dialect.SQLite)
	if err != nil {
		t.Fatalf("取 SQLite 方言失败: %v", err)
	}
	handle := &dbstore.Handle{DB: base.DB, Dialect: smallBindDialect{sqliteDialect}}
	if err := handle.AutoMigrate(&WideRow{}); err != nil {
		t.Fatalf("建表失败: %v", err)
	}
	recorded := storetest.RecordCreatedRows(t, handle, "dbstore_wide_rows")
	rows := make([]WideRow, 200)
	if err := handle.InsertBatches(&rows); err != nil {
		t.Fatalf("InsertBatches 失败: %v", err)
	}
	limit := min(dbstore.MaxInsertRows, handle.Dialect.MaxInsertRows(),
		min(dbstore.MaxBindParams, handle.Dialect.MaxBindParams())/columns)
	if got, want := recorded.Take(), insertBatchSizes(len(rows), limit); !slices.Equal(got, want) {
		t.Errorf("方言 MaxBindParams() = %d 时每条 INSERT 写入的行数 = %v, want %v",
			handle.Dialect.MaxBindParams(), got, want)
	}
}

// TestInsertBatchesHonorsSessionCreateBatchSize 会话的 CreateBatchSize 更小时，InsertBatches 按它切批。
// 不触库的测试里只有这一条盯住这条规则。
func TestInsertBatchesHonorsSessionCreateBatchSize(t *testing.T) {
	handle := openSQLiteHandle(t)
	if err := handle.AutoMigrate(&hookRow{}); err != nil {
		t.Fatalf("建表失败: %v", err)
	}
	recorded := storetest.RecordCreatedRows(t, handle, "dbstore_hook_rows")
	rows := hookRows(250)
	if err := handle.Session(&gorm.Session{CreateBatchSize: 40}).InsertBatches(&rows); err != nil {
		t.Fatalf("InsertBatches 失败: %v", err)
	}
	if got, want := recorded.Take(), []int64{40, 40, 40, 40, 40, 40, 10}; !slices.Equal(got, want) {
		t.Errorf("CreateBatchSize = 40 时每条 INSERT 写入的行数 = %v, want %v", got, want)
	}
}
