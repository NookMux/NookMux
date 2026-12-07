package dbstore_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	dbstore "github.com/NookMux/NookMux/internal/store/db"
	"github.com/NookMux/NookMux/internal/store/dialect"
	"github.com/NookMux/NookMux/internal/store/storetest"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// uniqueRow 的 Code 上有唯一索引，用来制造批量写入中途失败。
type uniqueRow struct {
	Id   int64  `gorm:"primaryKey"`
	Code string `gorm:"column:code;type:varchar(64);uniqueIndex:uk_dbstore_unique_code"`
}

func (uniqueRow) TableName() string { return "dbstore_unique_rows" }

// WidePartA 到 WidePartD 各是 16 个整数列，拼出 65 列的 WideRow。
type WidePartA struct {
	A01, A02, A03, A04, A05, A06, A07, A08 int64
	A09, A10, A11, A12, A13, A14, A15, A16 int64
}

type WidePartB struct {
	B01, B02, B03, B04, B05, B06, B07, B08 int64
	B09, B10, B11, B12, B13, B14, B15, B16 int64
}

type WidePartC struct {
	C01, C02, C03, C04, C05, C06, C07, C08 int64
	C09, C10, C11, C12, C13, C14, C15, C16 int64
}

type WidePartD struct {
	D01, D02, D03, D04, D05, D06, D07, D08 int64
	D09, D10, D11, D12, D13, D14, D15, D16 int64
}

// WideRow 是 65 列的模型：每行绑定的参数多，批大小由「单条语句的参数上限 ÷ 列数」决定，小于
// MaxInsertRows。
type WideRow struct {
	Id        int64 `gorm:"primaryKey"`
	WidePartA `gorm:"embedded"`
	WidePartB `gorm:"embedded"`
	WidePartC `gorm:"embedded"`
	WidePartD `gorm:"embedded"`
}

func (WideRow) TableName() string { return "dbstore_wide_rows" }

// insertBatchSizes 给出 total 行按每批 size 行切开之后各批的行数，最后一批可以不满。
func insertBatchSizes(total, size int) []int64 {
	var sizes []int64
	for written := 0; written < total; written += size {
		sizes = append(sizes, int64(min(size, total-written)))
	}
	return sizes
}

// hookRows 返回 count 行带序号名字的 hookRow。
func hookRows(count int) []hookRow {
	rows := make([]hookRow, count)
	for i := range rows {
		rows[i].Name = fmt.Sprintf("row-%d", i)
	}
	return rows
}

// assertHookRowsInserted 核对 count 行一行不少：钩子写下的 note 里带着各行的名字，按名字找齐。
func assertHookRowsInserted(t *testing.T, handle *dbstore.Handle, count int) {
	t.Helper()
	var notes []string
	if err := handle.Model(&hookRow{}).Order(clause.OrderByColumn{Column: clause.Column{Name: "id"}}).Pluck("note", &notes).Error; err != nil {
		t.Fatalf("读回失败: %v", err)
	}
	if len(notes) != count {
		t.Fatalf("库里有 %d 行, want %d", len(notes), count)
	}
	seen := make(map[string]bool, count)
	for _, note := range notes {
		seen[note] = true
	}
	for i := range count {
		if !seen[fmt.Sprintf("before:row-%d", i)] {
			t.Fatalf("第 %d 行的钩子没有在库里的行上生效，note 里找不到它", i)
		}
	}
}

// TestLiveInsertBatches InsertBatches 在当前库上的行为：走完整的 Create 回调链，自增主键回填进调用方的
// 切片；多批在同一个事务里，中途失败整次回滚；在事务里调用时沿用事务，它自己的失败只回滚它自己；
// 批大小取行数上限、绑定参数上限换算的行数与句柄会话设置里最小的；句柄上的上下文带进每一批。
func TestLiveInsertBatches(t *testing.T) {
	handle := openLiveHandle(t, &hookRow{}, &uniqueRow{}, &WideRow{})
	clear := func(t *testing.T, model any) {
		t.Helper()
		if err := handle.Unscoped().Where("1 = 1").Delete(model).Error; err != nil {
			t.Fatalf("清空 %T 的表失败: %v", model, err)
		}
	}

	t.Run("钩子每行触发一次，自增主键回填", func(t *testing.T) {
		clear(t, &hookRow{})
		hookCounts.reset()
		rows := hookRows(1200)
		if err := handle.InsertBatches(&rows); err != nil {
			t.Fatalf("InsertBatches 失败: %v", err)
		}
		if hookCounts.before != len(rows) || hookCounts.after != len(rows) {
			t.Errorf("钩子触发次数：BeforeCreate = %d, AfterCreate = %d, want %d, %d", hookCounts.before, hookCounts.after, len(rows), len(rows))
		}
		ids := make(map[int64]bool, len(rows))
		for i, row := range rows {
			if row.Id == 0 || ids[row.Id] {
				t.Fatalf("第 %d 行回填的主键 = %d，为空或与别的行重复", i, row.Id)
			}
			ids[row.Id] = true
			if row.Note != fmt.Sprintf("before:row-%d", i) {
				t.Fatalf("第 %d 行的 Note = %q，钩子写的值不在调用方的切片里", i, row.Note)
			}
		}
		assertHookRowsInserted(t, handle, len(rows))
	})

	t.Run("多批中途失败整次回滚", func(t *testing.T) {
		clear(t, &uniqueRow{})
		if err := handle.Model(&uniqueRow{}).Create(map[string]any{"code": "dup"}).Error; err != nil {
			t.Fatalf("事先写入一行失败: %v", err)
		}
		// 超过一批：最后一批里有一行撞唯一键，前面已经写入的批必须一起回滚。
		rows := make([]uniqueRow, 2*dbstore.MaxInsertRows+100)
		for i := range rows {
			rows[i].Code = fmt.Sprintf("u%04d", i)
		}
		rows[len(rows)-1].Code = "dup"
		err := handle.InsertBatches(&rows)
		if err == nil || !dbstore.IsUniqueViolation(err) {
			t.Fatalf("撞唯一键的 InsertBatches 应报唯一键冲突，得到 %v", err)
		}
		var count int64
		if err := handle.Model(&uniqueRow{}).Count(&count).Error; err != nil || count != 1 {
			t.Errorf("回滚之后库里的行数 = %d, %v, want 1（只剩事先写入的那一行）", count, err)
		}
	})

	t.Run("事务里调用沿用事务", func(t *testing.T) {
		clear(t, &hookRow{})
		errRollback := errors.New("调用方回滚")
		rows := hookRows(1200)
		err := handle.Transaction(func(tx *dbstore.Handle) error {
			if err := tx.InsertBatches(&rows); err != nil {
				return err
			}
			// 各批都在调用方的事务里：提交之前外面看不到。
			var inside, outside int64
			if err := tx.Model(&hookRow{}).Count(&inside).Error; err != nil {
				return err
			}
			if err := handle.Model(&hookRow{}).Count(&outside).Error; err != nil {
				return err
			}
			if inside != int64(len(rows)) || outside != 0 {
				t.Errorf("事务里可见 %d 行、事务外可见 %d 行，want %d, 0", inside, outside, len(rows))
			}
			return errRollback
		})
		if !errors.Is(err, errRollback) {
			t.Fatalf("Transaction 的错误 = %v, want 调用方的错误", err)
		}
		var count int64
		if err := handle.Model(&hookRow{}).Count(&count).Error; err != nil || count != 0 {
			t.Errorf("调用方回滚之后库里的行数 = %d, %v, want 0", count, err)
		}
	})

	t.Run("事务里失败的一次只回滚它自己", func(t *testing.T) {
		clear(t, &hookRow{})
		clear(t, &uniqueRow{})
		if err := handle.Model(&uniqueRow{}).Create(map[string]any{"code": "dup"}).Error; err != nil {
			t.Fatalf("事先写入一行失败: %v", err)
		}
		err := handle.Transaction(func(tx *dbstore.Handle) error {
			if err := tx.InsertBatches(&[]hookRow{{Name: "kept"}, {Name: "kept-again"}}); err != nil {
				return fmt.Errorf("事务里的第一次 InsertBatches: %w", err)
			}
			failing := make([]uniqueRow, dbstore.MaxInsertRows+50)
			for i := range failing {
				failing[i].Code = fmt.Sprintf("f%04d", i)
			}
			failing[len(failing)-1].Code = "dup"
			if err := tx.InsertBatches(&failing); err == nil || !dbstore.IsUniqueViolation(err) {
				return fmt.Errorf("撞唯一键的 InsertBatches 应报唯一键冲突，得到 %v", err)
			}
			// 外层事务没有被带坏：之后的写入照常，随外层事务提交。
			return tx.InsertBatches(&[]hookRow{{Name: "kept-after"}})
		})
		if err != nil {
			t.Fatalf("外层事务失败: %v", err)
		}
		var hooks, uniques int64
		if err := handle.Model(&hookRow{}).Count(&hooks).Error; err != nil {
			t.Fatalf("统计失败: %v", err)
		}
		if err := handle.Model(&uniqueRow{}).Count(&uniques).Error; err != nil {
			t.Fatalf("统计失败: %v", err)
		}
		if hooks != 3 || uniques != 1 {
			t.Errorf("提交之后 hook 表 %d 行、unique 表 %d 行，want 3, 1", hooks, uniques)
		}
	})

	t.Run("批大小取行数上限、绑定参数上限与会话设置里最小的", func(t *testing.T) {
		// hookRow 三个列：批大小是行数上限，即 MaxInsertRows 与方言 MaxInsertRows() 里较小的。
		rowLimit := min(dbstore.MaxInsertRows, handle.Dialect.MaxInsertRows())
		clear(t, &hookRow{})
		recorded := storetest.RecordCreatedRows(t, handle, "dbstore_hook_rows")
		rows := hookRows(1100)
		if err := handle.InsertBatches(&rows); err != nil {
			t.Fatalf("InsertBatches 失败: %v", err)
		}
		if got, want := recorded.Take(), insertBatchSizes(1100, rowLimit); !slices.Equal(got, want) {
			t.Errorf("每条 INSERT 写入的行数 = %v, want %v", got, want)
		}

		// WideRow 65 列：绑定参数上限 ÷ 65 行封顶，比行数上限小时取它。绑定参数上限取包级上限与方言上限里
		// 较小的：其余五个库是 30000 ÷ 65 = 461 行，金仓是 3000 ÷ 65 = 46 行。
		wideLimit := min(rowLimit, min(dbstore.MaxBindParams, handle.Dialect.MaxBindParams())/65)
		clear(t, &WideRow{})
		recorded = storetest.RecordCreatedRows(t, handle, "dbstore_wide_rows")
		wide := make([]WideRow, 1000)
		if err := handle.InsertBatches(&wide); err != nil {
			t.Fatalf("InsertBatches 失败: %v", err)
		}
		if got, want := recorded.Take(), insertBatchSizes(1000, wideLimit); !slices.Equal(got, want) {
			t.Errorf("每条 INSERT 写入的行数 = %v, want %v", got, want)
		}
		var count int64
		if err := handle.Model(&WideRow{}).Count(&count).Error; err != nil || count != 1000 {
			t.Errorf("库里的行数 = %d, %v, want 1000", count, err)
		}

		// 会话的 CreateBatchSize 更小时取它；方言的单条语句行数上限比它还小时仍然取方言的上限（金仓是 50 行）。
		clear(t, &hookRow{})
		recorded = storetest.RecordCreatedRows(t, handle, "dbstore_hook_rows")
		batched := hookRows(250)
		if err := handle.Session(&gorm.Session{CreateBatchSize: 100}).InsertBatches(&batched); err != nil {
			t.Fatalf("InsertBatches 失败: %v", err)
		}
		if got, want := recorded.Take(), insertBatchSizes(250, min(100, rowLimit)); !slices.Equal(got, want) {
			t.Errorf("每条 INSERT 写入的行数 = %v, want %v", got, want)
		}
	})

	t.Run("句柄上的上下文带进每一批", func(t *testing.T) {
		clear(t, &hookRow{})
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		canceled := hookRows(1200)
		if err := handle.WithContext(ctx).InsertBatches(&canceled); err == nil {
			t.Fatal("上下文已取消的 InsertBatches 应报错")
		}
		var count int64
		if err := handle.Model(&hookRow{}).Count(&count).Error; err != nil || count != 0 {
			t.Errorf("上下文取消之后库里的行数 = %d, %v, want 0", count, err)
		}
	})
}

// TestLiveInsertBatchesAppliesHandleClausesToEveryBatch 当前库上，在句柄上拼好的子句（OnConflict）对
// InsertBatches 的每一批都生效。
func TestLiveInsertBatchesAppliesHandleClausesToEveryBatch(t *testing.T) {
	assertInsertBatchesAppliesHandleClausesToEveryBatch(t, openLiveHandle(t, &clauseConflictRow{}))
}

// insertBinds 记录 handle 上针对 table 的每条 INSERT 语句绑定的参数个数。
type insertBinds struct {
	mu    sync.Mutex
	binds []int
}

// take 返回到目前为止记录到的参数个数，并清空记录。
func (r *insertBinds) take() []int {
	r.mu.Lock()
	defer r.mu.Unlock()
	binds := r.binds
	r.binds = nil
	return binds
}

// recordInsertBinds 在 handle 上记录针对 table 的每条 INSERT 语句绑定的参数个数。
func recordInsertBinds(t *testing.T, handle *dbstore.Handle, table string) *insertBinds {
	t.Helper()
	recorded := &insertBinds{}
	record := func(tx *gorm.DB) {
		if tx.Error != nil || tx.Statement.Table != table {
			return
		}
		recorded.mu.Lock()
		recorded.binds = append(recorded.binds, len(tx.Statement.Vars))
		recorded.mu.Unlock()
	}
	if err := handle.Callback().Create().After("gorm:create").Register("dbstore_test:record_insert_binds:"+table, record); err != nil {
		t.Fatalf("注册 INSERT 参数个数记录回调失败: %v", err)
	}
	return recorded
}

// TestLiveInsertBatchesKingbaseBindParams 金仓上方言的 MaxBindParams() 是 3000：65 列的模型每批
// 不超过 3000 ÷ 65 = 46 行，每条 INSERT 绑定的参数个数等于行数乘以每行写入的列数、不超过 3000。批大小
// 按模型的全部列数折算，略小于按实际绑定的参数个数折算的上限。记录每条 INSERT 的行数与耗时。
func TestLiveInsertBatchesKingbaseBindParams(t *testing.T) {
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
