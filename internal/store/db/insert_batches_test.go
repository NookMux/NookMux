package dbstore_test

import (
	"errors"
	"slices"
	"strings"
	"testing"

	dbstore "github.com/NookMux/NookMux/internal/store/db"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// hookCounts 统计 hookRow 的创建钩子触发次数。
type hookCountsType struct {
	before, after int
}

var hookCounts hookCountsType

// reset 清零计数。
func (c *hookCountsType) reset() {
	c.before, c.after = 0, 0
}

// hookRow 是带创建钩子的模型，用来核对 InsertBatches 走的是完整的 Create 回调链。
type hookRow struct {
	Id   int64  `gorm:"primaryKey"`
	Name string `gorm:"column:name;type:varchar(64)"`
	Note string `gorm:"column:note;type:varchar(64)"`
}

func (hookRow) TableName() string { return "dbstore_hook_rows" }

func (r *hookRow) BeforeCreate(*gorm.DB) error {
	hookCounts.before++
	r.Note = "before:" + r.Name
	return nil
}

func (r *hookRow) AfterCreate(*gorm.DB) error {
	hookCounts.after++
	return nil
}

// TestInsertBatchesRejectsInvalidInput rows 的形态不对时在触库之前报错；空切片按 GORM 的约定返回
// ErrEmptySlice。
func TestInsertBatchesRejectsInvalidInput(t *testing.T) {
	handle, recorder := openSQLiteRecorded(t)
	if err := handle.AutoMigrate(&handleRow{}); err != nil {
		t.Fatalf("建表失败: %v", err)
	}
	recorder.take()

	type noColumns struct{}
	invalid := []struct {
		name string
		rows any
		want string
	}{
		{"空值", nil, "rows 必须是模型切片的非空指针"},
		{"切片不是指针", []handleRow{{Key: "a"}}, "rows 必须是模型切片的非空指针"},
		{"结构的指针", &handleRow{Key: "a"}, "rows 必须是模型切片的非空指针"},
		{"切片的空指针", (*[]handleRow)(nil), "rows 必须是模型切片的非空指针"},
		{"数组的指针", &[1]handleRow{{Key: "a"}}, "rows 必须是模型切片的非空指针"},
		{"模型没有列", &[]noColumns{{}}, "模型 noColumns 没有列"},
	}
	for _, c := range invalid {
		t.Run(c.name, func(t *testing.T) {
			err := handle.InsertBatches(c.rows)
			if err == nil || !errors.Is(err, gorm.ErrEmptySlice) && !strings.Contains(err.Error(), c.want) {
				t.Fatalf("InsertBatches 的错误 = %v, want 含 %q", err, c.want)
			}
		})
	}

	empty := []handleRow{}
	if err := handle.InsertBatches(&empty); !errors.Is(err, gorm.ErrEmptySlice) {
		t.Errorf("空切片的错误 = %v, want ErrEmptySlice", err)
	}
	if statements := recorder.take(); len(statements) != 0 {
		t.Errorf("被拒绝的输入仍向数据库发送了语句：%q", statements)
	}
}

// TestInsertBatchesWritesThroughCreate 回调链 InsertBatches 走完整的 Create 回调链：钩子每行触发
// 一次，自增主键回填进调用方的切片。
func TestInsertBatchesWritesThroughCreate(t *testing.T) {
	handle := openSQLiteHandle(t)
	if err := handle.AutoMigrate(&hookRow{}); err != nil {
		t.Fatalf("建表失败: %v", err)
	}
	hookCounts.reset()
	rows := make([]hookRow, 7)
	for i := range rows {
		rows[i].Name = "row"
	}
	if err := handle.Session(&gorm.Session{CreateBatchSize: 3}).InsertBatches(&rows); err != nil {
		t.Fatalf("InsertBatches 失败: %v", err)
	}
	if hookCounts.before != 7 || hookCounts.after != 7 {
		t.Errorf("钩子触发次数：BeforeCreate = %d, AfterCreate = %d, want 7, 7", hookCounts.before, hookCounts.after)
	}
	for i, row := range rows {
		if row.Id != int64(i+1) {
			t.Errorf("第 %d 行回填的主键 = %d, want %d", i, row.Id, i+1)
		}
	}
}

// clauseConflictRow 的主键是 name（不带自增），code 上有唯一索引。达梦的 GORM 驱动只在主键列都带着写入值时
// 才执行 OnConflict，自增主键的模型上它被静默忽略，所以这里不用自增主键。
type clauseConflictRow struct {
	Name string `gorm:"column:name;type:varchar(64);primaryKey"`
	Code string `gorm:"column:code;type:varchar(64);uniqueIndex:uk_dbstore_clause_conflict_code"`
}

func (clauseConflictRow) TableName() string { return "dbstore_clause_conflict_rows" }

// clauseConflictCodes 返回 clauseConflictRow 表里全部行的 code，按主键升序。
func clauseConflictCodes(t *testing.T, handle *dbstore.Handle) []string {
	t.Helper()
	var codes []string
	if err := handle.Model(&clauseConflictRow{}).Order(clause.OrderByColumn{Column: clause.Column{Name: "name"}}).Pluck("code", &codes).Error; err != nil {
		t.Fatalf("读 clauseConflictRow 的表失败: %v", err)
	}
	return codes
}

// clauseConflictOnCode 是「撞到 code 上的唯一索引时什么都不做」的子句。
var clauseConflictOnCode = clause.OnConflict{Columns: []clause.Column{{Name: "code"}}, DoNothing: true}

// assertInsertBatchesAppliesHandleClausesToEveryBatch 核对在句柄上拼好的子句对 InsertBatches 的每一批都生效：
// 句柄带 OnConflict，会话的批大小是 2，三个批里各有一行与表里已有的行在唯一索引上重复、一行是新行。
// 子句对每一批都生效时三批都不报唯一键冲突，已有的行不被改写，新行都写入。clauseConflictRow 的表须已建好。
func assertInsertBatchesAppliesHandleClausesToEveryBatch(t *testing.T, handle *dbstore.Handle) {
	t.Helper()
	if err := handle.Unscoped().Where("1 = 1").Delete(&clauseConflictRow{}).Error; err != nil {
		t.Fatalf("清空 clauseConflictRow 的表失败: %v", err)
	}
	for _, name := range []string{"e1", "e2", "e3"} {
		if err := handle.Model(&clauseConflictRow{}).Create(map[string]any{"name": name, "code": name}).Error; err != nil {
			t.Fatalf("事先写入 %s 失败: %v", name, err)
		}
	}
	// 每批两行：一个新行，一个与表里已有的 code 重复的行。
	rows := []clauseConflictRow{
		{Name: "n1", Code: "c1"}, {Name: "x1", Code: "e1"},
		{Name: "n2", Code: "c2"}, {Name: "x2", Code: "e2"},
		{Name: "n3", Code: "c3"}, {Name: "x3", Code: "e3"},
	}
	want := []string{"e1", "e2", "e3", "c1", "c2", "c3"}
	batched := handle.Session(&gorm.Session{CreateBatchSize: 2}).Clauses(clauseConflictOnCode)
	if err := batched.InsertBatches(&rows); err != nil {
		t.Fatalf("带 OnConflict 的 InsertBatches 失败: %v", err)
	}
	if got := clauseConflictCodes(t, handle); !slices.Equal(got, want) {
		t.Errorf("表里的 code（按主键升序）= %q, want %q", got, want)
	}

	// 对照：句柄上没有这个子句时，第一批就报唯一键冲突，一行也不写入。
	if err := handle.Session(&gorm.Session{CreateBatchSize: 2}).InsertBatches(&rows); err == nil || !dbstore.IsUniqueViolation(err) {
		t.Fatalf("不带 OnConflict 的 InsertBatches 的错误 = %v, want 唯一键冲突", err)
	}
	if got := clauseConflictCodes(t, handle); !slices.Equal(got, want) {
		t.Errorf("失败的 InsertBatches 之后表里的 code = %q, want %q", got, want)
	}
}

// TestInsertBatchesAppliesHandleClausesToEveryBatch 在句柄上拼好的子句（OnConflict）对 InsertBatches
// 的每一批都生效。
func TestInsertBatchesAppliesHandleClausesToEveryBatch(t *testing.T) {
	handle := openSQLiteHandle(t)
	if err := handle.AutoMigrate(&clauseConflictRow{}); err != nil {
		t.Fatalf("建表失败: %v", err)
	}
	assertInsertBatchesAppliesHandleClausesToEveryBatch(t, handle)
}
