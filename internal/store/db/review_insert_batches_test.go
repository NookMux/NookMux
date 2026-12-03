package dbstore_test

import (
	"slices"
	"sync"
	"testing"
	"time"

	dbstore "github.com/NookMux/NookMux/internal/store/db"
	"github.com/NookMux/NookMux/internal/store/dialect"
	"github.com/NookMux/NookMux/internal/store/storetest"
	"gorm.io/gorm"
)

// reviewSmallBindDialect 是把绑定参数上限改成 1000 的方言：其余能力原样取自 SQLite 方言。
type reviewSmallBindDialect struct{ dialect.Dialect }

func (reviewSmallBindDialect) MaxBindParams() int { return 1000 }

// TestReviewInsertBatchesHonorsDialectBindParams InsertBatches 的批大小同时受方言的 MaxBindParams() 约束：
// 65 列的模型，方言给 1000 个绑定时每批不超过 1000 ÷ 65 = 15 行。
func TestReviewInsertBatchesHonorsDialectBindParams(t *testing.T) {
	const columns = 65
	base, _ := openSQLiteRecorded(t)
	sqliteDialect, err := dialect.For(dialect.SQLite)
	if err != nil {
		t.Fatalf("取 SQLite 方言失败: %v", err)
	}
	handle := &dbstore.Handle{DB: base.DB, Dialect: reviewSmallBindDialect{sqliteDialect}}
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

// TestReviewInsertBatchesHonorsSessionCreateBatchSize 会话的 CreateBatchSize 更小时，InsertBatches 按它切批。
// 不触库的测试里只有这一条盯住这条规则。
func TestReviewInsertBatchesHonorsSessionCreateBatchSize(t *testing.T) {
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

// reviewInsertBinds 记录 handle 上针对 table 的每条 INSERT 语句绑定的参数个数。
type reviewInsertBinds struct {
	mu    sync.Mutex
	binds []int
}

// take 返回到目前为止记录到的参数个数，并清空记录。
func (r *reviewInsertBinds) take() []int {
	r.mu.Lock()
	defer r.mu.Unlock()
	binds := r.binds
	r.binds = nil
	return binds
}

// recordInsertBinds 在 handle 上记录针对 table 的每条 INSERT 语句绑定的参数个数。
func recordInsertBinds(t *testing.T, handle *dbstore.Handle, table string) *reviewInsertBinds {
	t.Helper()
	recorded := &reviewInsertBinds{}
	record := func(tx *gorm.DB) {
		if tx.Error != nil || tx.Statement.Table != table {
			return
		}
		recorded.mu.Lock()
		recorded.binds = append(recorded.binds, len(tx.Statement.Vars))
		recorded.mu.Unlock()
	}
	if err := handle.Callback().Create().After("gorm:create").Register("review:record_insert_binds:"+table, record); err != nil {
		t.Fatalf("注册 INSERT 参数个数记录回调失败: %v", err)
	}
	return recorded
}

// TestLiveReviewInsertBatchesKingbaseBindParams 金仓上方言的 MaxBindParams() 是 3000：65 列的模型每批
// 不超过 3000 ÷ 65 = 46 行，每条 INSERT 绑定的参数个数等于行数乘以每行写入的列数、不超过 3000。批大小
// 按模型的全部列数折算，略小于按实际绑定的参数个数折算的上限。记录每条 INSERT 的行数与耗时。
func TestLiveReviewInsertBatchesKingbaseBindParams(t *testing.T) {
	if currentKind(t) != dialect.Kingbase {
		t.Skipf("只在金仓上运行，当前是 %s", currentKind(t))
	}
	const columns = 65
	handle := openLiveHandle(t, &WideRow{})
	recorded := storetest.RecordCreatedRows(t, handle, "dbstore_wide_rows")
	binds := recordInsertBinds(t, handle, "dbstore_wide_rows")
	rows := make([]WideRow, 200)
	start := time.Now()
	if err := handle.InsertBatches(&rows); err != nil {
		t.Fatalf("InsertBatches 失败: %v", err)
	}
	elapsed := time.Since(start)
	sizes, counts := recorded.Take(), binds.take()
	t.Logf("200 行插入耗时 %s，每条 INSERT 的行数 %v，绑定的参数个数 %v", elapsed, sizes, counts)
	bindLimit := min(dbstore.MaxBindParams, handle.Dialect.MaxBindParams())
	rowLimit := min(dbstore.MaxInsertRows, handle.Dialect.MaxInsertRows(), bindLimit/columns)
	if got, want := sizes, insertBatchSizes(len(rows), rowLimit); !slices.Equal(got, want) {
		t.Errorf("金仓方言 MaxBindParams() = %d，每条 INSERT 写入的行数 = %v, want %v",
			handle.Dialect.MaxBindParams(), got, want)
	}
	if len(counts) != len(sizes) {
		t.Fatalf("记录到的 INSERT = %d 条，参数个数的记录 = %d 条, want 条数相同", len(sizes), len(counts))
	}
	// 自增主键由数据库生成，每行绑定的是其余 columns-1 列。
	for i, count := range counts {
		if want := int(sizes[i]) * (columns - 1); count != want || count > bindLimit {
			t.Errorf("第 %d 条 INSERT 绑定了 %d 个参数（%d 行）, want %d 个且不超过 %d", i+1, count, sizes[i], want, bindLimit)
		}
	}
}
