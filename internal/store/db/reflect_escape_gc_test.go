package dbstore

// 反射取值的 GC 探针。
//
// 调用方的值分配在栈上还是堆上由逃逸分析决定，它只认编译器看得见的数据流。入口若让
// 入参留在调用方的栈上，又用反射只搬内容地复制它（reflect.Copy 这类操作），栈上的切片
// 字面量与临时值会被原样搬进堆里的容器，堆里的对象于是带着指向栈的指针；goroutine 退出、
// 栈还给页分配器（或栈增长被搬走）之后，GC 扫描到这些对象就以致命错误终止进程。
//
// 本文件涉及的入口把入参交给了编译器看得见的逃逸出口，调用方的值因此分配在堆上：
//   - CreateExact、CreateExactWithNulls 的 value 同时交给 GORM 的 Parse 与 Create；
//   - DeleteBatch、DeleteInBatches 只接收查询，条件与模型经 Where、Model 进入 GORM 的
//     语句，选出的主键取自函数内分配在堆上的切片。
//
// 探针在 GC 目标百分比 20 下反复制造出问题的条件：
//   - 大量短命 goroutine 各调用一次入口，调用方在栈上拼出切片字面量与临时值；一轮
//     结束后让出调度并做完整 GC；
//   - 取值之后，在入口的执行过程中让当前 goroutine 的栈增长，再做一次完整 GC。
//
// TestCreateExactStackInputGCProbe 守住调用方的值留在堆上这一点：CreateExact 一旦让调用方的
// 值留在栈上、又用反射把它复制进堆里的容器，它就使进程崩溃。DeleteBatch、DeleteInBatches
// 的入口只接收查询，选出的主键取自数据库，调用方没有经反射复制的值；
// TestDeleteBatchKeysGCProbe 在同样的 GC 条件下守住按主键分批删除的功能。

import (
	"bytes"
	"fmt"
	"runtime"
	"runtime/debug"
	"sync"
	"testing"
	"time"
	"unsafe"

	"github.com/NookMux/NookMux/internal/store/dialect"
	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	gormlogger "gorm.io/gorm/logger"
)

// escapeProbeRounds 是探针的轮数，escapeProbeFanout 是每轮里调用入口的短命 goroutine
// 个数。
const (
	escapeProbeRounds = 6
	escapeProbeFanout = 8
)

// runEscapeProbe 在 GC 目标百分比 20 下执行 call：每轮在 escapeProbeFanout 个短命
// goroutine 里各调用一次，call 收到从 0 起递增的序号；一轮结束后让出调度并做三次完整
// GC，让已经退出的 goroutine 的栈被回收之后仍被扫描。任何一次调用出错都原样返回。
func runEscapeProbe(call func(i int) error) error {
	prev := debug.SetGCPercent(20)
	defer debug.SetGCPercent(prev)
	next := 0
	for range escapeProbeRounds {
		var wg sync.WaitGroup
		errs := make([]error, escapeProbeFanout)
		for i := range errs {
			seq := next
			next++
			wg.Add(1)
			go func() {
				defer wg.Done()
				errs[i] = call(seq)
				runtime.Gosched()
			}()
		}
		wg.Wait()
		for _, err := range errs {
			if err != nil {
				return err
			}
		}
		for range 3 {
			runtime.Gosched()
			runtime.GC()
		}
	}
	return nil
}

// escapeProbeGrowStack 递归 depth 层，使当前 goroutine 的栈增长。
//
//go:noinline
func escapeProbeGrowStack(depth int) int {
	var pad [256]byte
	pad[depth&255] = byte(depth)
	if depth == 0 {
		return int(pad[0])
	}
	return int(pad[depth&255]) + escapeProbeGrowStack(depth-1)
}

// escapeProbeAnchor 返回当前栈帧上一个局部变量的地址，栈被搬走之后它随之改变。
//
//go:noinline
func escapeProbeAnchor() uintptr {
	var anchor byte
	return uintptr(unsafe.Pointer(&anchor))
}

// escapeProbeChurn 让当前 goroutine 的栈一直增长到原来的栈被搬走，随后做一次完整 GC：
// 此时仍存活的堆对象若留有指向旧栈的指针，GC 扫描到它就终止进程。
func escapeProbeChurn() {
	before := escapeProbeAnchor()
	for depth := 512; escapeProbeAnchor() == before; depth *= 2 {
		_ = escapeProbeGrowStack(depth)
	}
	runtime.GC()
}

// escapeProbeCallbacks 是 GORM 回调链上可以注册回调的位置。
type escapeProbeCallbacks interface {
	Register(name string, fn func(*gorm.DB)) error
}

// registerEscapeProbeChurn 在 callbacks 上注册执行 escapeProbeChurn 的回调，测试结束时用
// remove 移除。
func registerEscapeProbeChurn(t *testing.T, callbacks escapeProbeCallbacks, remove func(name string) error) {
	t.Helper()
	const name = "escape_probe:churn"
	if err := callbacks.Register(name, func(*gorm.DB) { escapeProbeChurn() }); err != nil {
		t.Fatalf("注册探针回调失败: %v", err)
	}
	t.Cleanup(func() {
		if err := remove(name); err != nil {
			t.Errorf("移除探针回调失败: %v", err)
		}
	})
}

// escapeProbeFill 用序号 i 填满 b：第 j 个字节是字母表里第 (i+j) mod 26 个字母。
func escapeProbeFill(b []byte, i int) {
	for j := range b {
		b[j] = byte('a' + (i+j)%26)
	}
}

// escapeProbeText 给出序号 i 的第 from 到 to 个字节拼成的字符串。
func escapeProbeText(i, from, to int) string {
	b := make([]byte, to)
	escapeProbeFill(b, i)
	return string(b[from:to])
}

// openEscapeProbeDB 打开一个内存 SQLite 库并建表。连接池只留一个连接，各 goroutine 的
// 语句在库上依次执行。
func openEscapeProbeDB(t *testing.T, models ...any) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(fmt.Sprintf("file:%s?mode=memory&cache=shared", t.Name())), &gorm.Config{
		Logger: gormlogger.Discard,
	})
	if err != nil {
		t.Fatalf("打开内存 SQLite 失败: %v", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("取出连接池失败: %v", err)
	}
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() {
		if err := sqlDB.Close(); err != nil {
			t.Errorf("关闭连接池失败: %v", err)
		}
	})
	if err := db.AutoMigrate(models...); err != nil {
		t.Fatalf("建表失败: %v", err)
	}
	return db
}

// escapeProbeRow 覆盖经反射取值的各类列：由字节切片转成的字符串、指向局部变量的指针、
// 栈上分配的字节切片、带默认值的列与按时间自动填充的列。
type escapeProbeRow struct {
	Id        int64 `gorm:"primaryKey"`
	Name      string
	Num       *int
	Blob      []byte
	Note      *string
	Status    int `gorm:"default:1"`
	CreatedAt time.Time
}

func (escapeProbeRow) TableName() string { return "escape_probe_rows" }

// escapeProbeInsertSlice 在调用方 goroutine 自己的栈上拼出切片字面量与里面的临时值，
// 经 CreateExact 插入。
//
//go:noinline
func escapeProbeInsertSlice(handle *Handle, i int) error {
	var b [24]byte
	escapeProbeFill(b[:], i)
	num := i
	note := string(b[:8])
	rows := []escapeProbeRow{
		{Id: int64(3*i + 1), Name: string(b[:]), Num: &num, Blob: b[:8], Note: &note, Status: 2},
		{Id: int64(3*i + 2), Name: string(b[:12]), Num: &num, Blob: b[8:16]},
	}
	err := handle.CreateExact(&rows)
	runtime.KeepAlive(rows)
	return err
}

// escapeProbeInsertSliceWithNulls 在栈上拼出切片字面量与 NULL 列清单，经
// CreateExactWithNulls 插入。
//
//go:noinline
func escapeProbeInsertSliceWithNulls(handle *Handle, i int) error {
	var b [24]byte
	escapeProbeFill(b[:], i)
	num := i
	note := string(b[:8])
	rows := []escapeProbeRow{
		{Id: int64(3*i + 1), Name: string(b[:]), Num: &num, Blob: b[:8], Note: &note, Status: 1},
		{Id: int64(3*i + 2), Name: string(b[:12]), Num: &num, Blob: b[8:16], Note: &note},
	}
	nulls := []NullColumns{nil, {"num": {}, "note": {}, "blob": {}}}
	err := handle.CreateExactWithNulls(&rows, nulls)
	runtime.KeepAlive(rows)
	return err
}

// escapeProbeInsertStruct 在栈上拼出单个结构体与里面的临时值，经 CreateExact 插入。
//
//go:noinline
func escapeProbeInsertStruct(handle *Handle, i int) error {
	var b [24]byte
	escapeProbeFill(b[:], i)
	num := i
	row := escapeProbeRow{Id: int64(3*i + 3), Name: string(b[:]), Num: &num, Blob: b[:16], Status: 3}
	err := handle.CreateExact(&row)
	runtime.KeepAlive(row)
	return err
}

// TestCreateExactStackInputGCProbe 让各 goroutine 用栈上拼出的切片字面量、单个结构体与
// NULL 列清单调用 CreateExact、CreateExactWithNulls。Create 的回调在 createExact 按行取出
// 各列取值之后、生成 INSERT 之前执行。
func TestCreateExactStackInputGCProbe(t *testing.T) {
	db := openEscapeProbeDB(t, &escapeProbeRow{})
	handle := NewHandle(db, dialect.SQLite)
	create := db.Callback().Create()
	registerEscapeProbeChurn(t, create.Before("gorm:create"), create.Remove)

	err := runEscapeProbe(func(i int) error {
		switch i % 3 {
		case 0:
			return escapeProbeInsertStruct(handle, i)
		case 1:
			return escapeProbeInsertSlice(handle, i)
		default:
			return escapeProbeInsertSliceWithNulls(handle, i)
		}
	})
	if err != nil {
		t.Fatalf("探针: %v", err)
	}

	var count int64
	if err := db.Model(&escapeProbeRow{}).Count(&count).Error; err != nil {
		t.Fatalf("统计行数失败: %v", err)
	}
	if want := int64(escapeProbeRounds * escapeProbeFanout * 5 / 3); count != want {
		t.Fatalf("表里有 %d 行, want %d 行", count, want)
	}

	read := func(id int64) escapeProbeRow {
		t.Helper()
		var row escapeProbeRow
		if err := db.Where(clause.Eq{Column: clause.Column{Name: "id"}, Value: id}).First(&row).Error; err != nil {
			t.Fatalf("读出 id=%d 的行失败: %v", id, err)
		}
		return row
	}
	// 逐个 goroutine 核对它写入的行。三类输入按序号依次轮到：单个结构体、切片字面量、
	// 带 NULL 列清单的切片字面量。
	var zeroTime time.Time
	for i := range escapeProbeRounds * escapeProbeFanout {
		switch i % 3 {
		case 0:
			if row := read(int64(3*i + 3)); row.Name != escapeProbeText(i, 0, 24) || row.Num == nil ||
				*row.Num != i || !bytes.Equal(row.Blob, []byte(escapeProbeText(i, 0, 16))) || row.Status != 3 {
				t.Fatalf("序号 %d 写入的 id=%d 的行是 %+v", i, 3*i+3, row)
			}
		case 1:
			if row := read(int64(3*i + 1)); row.Name != escapeProbeText(i, 0, 24) || row.Num == nil ||
				*row.Num != i || !bytes.Equal(row.Blob, []byte(escapeProbeText(i, 0, 8))) || row.Note == nil ||
				*row.Note != escapeProbeText(i, 0, 8) || row.Status != 2 {
				t.Fatalf("序号 %d 写入的 id=%d 的行是 %+v", i, 3*i+1, row)
			}
			if row := read(int64(3*i + 2)); row.Name != escapeProbeText(i, 0, 12) ||
				!bytes.Equal(row.Blob, []byte(escapeProbeText(i, 8, 16))) || row.Status != 0 ||
				row.CreatedAt.UTC().Format(time.RFC3339Nano) != zeroTime.Format(time.RFC3339Nano) {
				t.Fatalf("序号 %d 写入的 id=%d 的行是 %+v, want Status 与 CreatedAt 都是零值", i, 3*i+2, row)
			}
		default:
			if row := read(int64(3*i + 1)); row.Name != escapeProbeText(i, 0, 24) || row.Status != 1 ||
				row.Num == nil || *row.Num != i || !bytes.Equal(row.Blob, []byte(escapeProbeText(i, 0, 8))) ||
				row.Note == nil ||
				*row.Note != escapeProbeText(i, 0, 8) {
				t.Fatalf("序号 %d 写入的 id=%d 的行是 %+v", i, 3*i+1, row)
			}
			if row := read(int64(3*i + 2)); row.Name != escapeProbeText(i, 0, 12) || row.Status != 0 ||
				row.Num != nil || row.Note != nil || len(row.Blob) != 0 {
				t.Fatalf("序号 %d 写入的 id=%d 的行是 %+v, want Num、Note、Blob 为 NULL", i, 3*i+2, row)
			}
		}
	}
}

// escapeProbeTextKeyRow 是字符串主键的模型：选出的主键经反射装进接口，再放进堆里的切片。
type escapeProbeTextKeyRow struct {
	Key string `gorm:"primaryKey;type:text"`
	Seq int
}

func (escapeProbeTextKeyRow) TableName() string { return "escape_probe_text_key_rows" }

// escapeProbeDelete 在调用方 goroutine 自己的栈上拼出主键（由字节切片转成的字符串）
// 并写入，再经 DeleteBatch 与 DeleteInBatches 删除。删除的回调在主键被反射取出之后执行。
//
//go:noinline
func escapeProbeDelete(handle *Handle, i int) error {
	var b [24]byte
	escapeProbeFill(b[:], i)
	prefix := string(b[:8])
	rows := []escapeProbeTextKeyRow{
		{Key: prefix + "-a", Seq: i},
		{Key: prefix + "-b", Seq: i},
		{Key: prefix + "-c", Seq: i},
	}
	if err := handle.Create(&rows).Error; err != nil {
		return err
	}
	query := func() *Handle {
		return handle.Model(&escapeProbeTextKeyRow{}).Where(clause.Eq{Column: clause.Column{Name: "seq"}, Value: i})
	}
	deleted, err := query().DeleteBatch(2)
	if err != nil {
		return err
	}
	if deleted != 2 {
		return fmt.Errorf("DeleteBatch 删除了 %d 行, want 2 行", deleted)
	}
	deleted, err = query().DeleteInBatches(2)
	if err != nil {
		return err
	}
	if deleted != 1 {
		return fmt.Errorf("DeleteInBatches 删除了 %d 行, want 1 行", deleted)
	}
	return nil
}

// TestDeleteBatchKeysGCProbe 让各 goroutine 写入自己的行，再经 DeleteBatch、
// DeleteInBatches 按主键分批删除。选出的主键留在删除语句的条件里，直到删除的回调执行。
func TestDeleteBatchKeysGCProbe(t *testing.T) {
	db := openEscapeProbeDB(t, &escapeProbeTextKeyRow{})
	handle := NewHandle(db, dialect.SQLite)
	del := db.Callback().Delete()
	registerEscapeProbeChurn(t, del.Before("gorm:delete"), del.Remove)

	if err := runEscapeProbe(func(i int) error { return escapeProbeDelete(handle, i) }); err != nil {
		t.Fatalf("探针: %v", err)
	}

	var count int64
	if err := db.Model(&escapeProbeTextKeyRow{}).Count(&count).Error; err != nil {
		t.Fatalf("统计行数失败: %v", err)
	}
	if count != 0 {
		t.Fatalf("表里还剩 %d 行, want 0 行", count)
	}
}
