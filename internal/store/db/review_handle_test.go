package dbstore_test

import (
	"errors"
	"fmt"
	"slices"
	"testing"

	dbstore "github.com/NookMux/NookMux/internal/store/db"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// reviewConflictRow 的主键是 name（不带自增），code 上有唯一索引。达梦的 GORM 驱动只在主键列都带着写入值时
// 才执行 OnConflict，自增主键的模型上它被静默忽略，所以这里不用自增主键。
type reviewConflictRow struct {
	Name string `gorm:"column:name;type:varchar(64);primaryKey"`
	Code string `gorm:"column:code;type:varchar(64);uniqueIndex:uk_dbstore_review_conflict_code"`
}

func (reviewConflictRow) TableName() string { return "dbstore_review_conflict_rows" }

// reviewConflictCodes 返回 reviewConflictRow 表里全部行的 code，按主键升序。
func reviewConflictCodes(t *testing.T, handle *dbstore.Handle) []string {
	t.Helper()
	var codes []string
	if err := handle.Model(&reviewConflictRow{}).Order("name").Pluck("code", &codes).Error; err != nil {
		t.Fatalf("读 reviewConflictRow 的表失败: %v", err)
	}
	return codes
}

// reviewConflictOnCode 是「撞到 code 上的唯一索引时什么都不做」的子句。
var reviewConflictOnCode = clause.OnConflict{Columns: []clause.Column{{Name: "code"}}, DoNothing: true}

// assertInsertBatchesAppliesHandleClausesToEveryBatch 核对在句柄上拼好的子句对 InsertBatches 的每一批都生效：
// 句柄带 OnConflict，会话的批大小是 2，三个批里各有一行与表里已有的行在唯一索引上重复、一行是新行。
// 子句对每一批都生效时三批都不报唯一键冲突，已有的行不被改写，新行都写入。reviewConflictRow 的表须已建好。
func assertInsertBatchesAppliesHandleClausesToEveryBatch(t *testing.T, handle *dbstore.Handle) {
	t.Helper()
	if err := handle.Unscoped().Where("1 = 1").Delete(&reviewConflictRow{}).Error; err != nil {
		t.Fatalf("清空 reviewConflictRow 的表失败: %v", err)
	}
	for _, name := range []string{"e1", "e2", "e3"} {
		if err := handle.Model(&reviewConflictRow{}).Create(map[string]any{"name": name, "code": name}).Error; err != nil {
			t.Fatalf("事先写入 %s 失败: %v", name, err)
		}
	}
	// 每批两行：一个新行，一个与表里已有的 code 重复的行。
	rows := []reviewConflictRow{
		{Name: "n1", Code: "c1"}, {Name: "x1", Code: "e1"},
		{Name: "n2", Code: "c2"}, {Name: "x2", Code: "e2"},
		{Name: "n3", Code: "c3"}, {Name: "x3", Code: "e3"},
	}
	want := []string{"e1", "e2", "e3", "c1", "c2", "c3"}
	batched := handle.Session(&gorm.Session{CreateBatchSize: 2}).Clauses(reviewConflictOnCode)
	if err := batched.InsertBatches(&rows); err != nil {
		t.Fatalf("带 OnConflict 的 InsertBatches 失败: %v", err)
	}
	if got := reviewConflictCodes(t, handle); !slices.Equal(got, want) {
		t.Errorf("表里的 code（按主键升序）= %q, want %q", got, want)
	}

	// 对照：句柄上没有这个子句时，第一批就报唯一键冲突，一行也不写入。
	if err := handle.Session(&gorm.Session{CreateBatchSize: 2}).InsertBatches(&rows); err == nil || !dbstore.IsUniqueViolation(err) {
		t.Fatalf("不带 OnConflict 的 InsertBatches 的错误 = %v, want 唯一键冲突", err)
	}
	if got := reviewConflictCodes(t, handle); !slices.Equal(got, want) {
		t.Errorf("失败的 InsertBatches 之后表里的 code = %q, want %q", got, want)
	}
}

// TestReviewInsertBatchesAppliesHandleClausesToEveryBatch 在句柄上拼好的子句（OnConflict）对 InsertBatches
// 的每一批都生效。
func TestReviewInsertBatchesAppliesHandleClausesToEveryBatch(t *testing.T) {
	handle := openSQLiteHandle(t)
	if err := handle.AutoMigrate(&reviewConflictRow{}); err != nil {
		t.Fatalf("建表失败: %v", err)
	}
	assertInsertBatchesAppliesHandleClausesToEveryBatch(t, handle)
}

// reviewCreateRow 在 handle 上以 map 行给 handleRow 的表写入一行 key。
func reviewCreateRow(handle *dbstore.Handle, key string) error {
	return handle.Model(&handleRow{}).Create(map[string]any{"key": key}).Error
}

// reviewHandleRowKeys 返回 handleRow 的表里全部行的 key，按 key 升序。
func reviewHandleRowKeys(t *testing.T, handle *dbstore.Handle) []string {
	t.Helper()
	return pluckColumn(t, handle.Model(&handleRow{}), "key")
}

// TestReviewHandleNestedTransactionUndoesOnlyInnerWrites 嵌套的 Transaction：内层返回错误时只撤销内层的写入，
// 外层照常继续并提交；外层返回错误时，内层已经「提交」的写入一并撤销。
func TestReviewHandleNestedTransactionUndoesOnlyInnerWrites(t *testing.T) {
	handle := openSQLiteHandle(t)
	if err := handle.AutoMigrate(&handleRow{}); err != nil {
		t.Fatalf("建表失败: %v", err)
	}
	errInner := errors.New("内层回滚")
	errOuter := errors.New("外层回滚")

	err := handle.Transaction(func(tx *dbstore.Handle) error {
		if err := reviewCreateRow(tx, "a"); err != nil {
			return err
		}
		err := tx.Transaction(func(inner *dbstore.Handle) error {
			if err := reviewCreateRow(inner, "b"); err != nil {
				return err
			}
			if got := reviewHandleRowKeys(t, inner); !slices.Equal(got, []string{"a", "b"}) {
				t.Errorf("内层事务里可见的行 = %q, want [a b]", got)
			}
			return errInner
		})
		if !errors.Is(err, errInner) {
			t.Fatalf("内层 Transaction 的错误 = %v, want 内层的错误", err)
		}
		if err := reviewCreateRow(tx, "c"); err != nil {
			return fmt.Errorf("内层回滚之后外层的写入失败: %w", err)
		}
		if got := reviewHandleRowKeys(t, tx); !slices.Equal(got, []string{"a", "c"}) {
			t.Errorf("内层回滚之后外层事务里可见的行 = %q, want [a c]", got)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("外层 Transaction 失败: %v", err)
	}
	if got, want := reviewHandleRowKeys(t, handle), []string{"a", "c"}; !slices.Equal(got, want) {
		t.Errorf("提交之后表里的 key = %q, want %q", got, want)
	}

	err = handle.Transaction(func(tx *dbstore.Handle) error {
		if err := reviewCreateRow(tx, "d"); err != nil {
			return err
		}
		if err := tx.Transaction(func(inner *dbstore.Handle) error { return reviewCreateRow(inner, "e") }); err != nil {
			return err
		}
		return errOuter
	})
	if !errors.Is(err, errOuter) {
		t.Fatalf("外层 Transaction 的错误 = %v, want 外层的错误", err)
	}
	if got, want := reviewHandleRowKeys(t, handle), []string{"a", "c"}; !slices.Equal(got, want) {
		t.Errorf("外层回滚之后表里的 key = %q, want %q（内层的写入一并撤销）", got, want)
	}
}
