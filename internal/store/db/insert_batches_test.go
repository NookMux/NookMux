package dbstore_test

import (
	"errors"
	"strings"
	"testing"

	"gorm.io/gorm"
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
