package dbmigrate

// 反射取值的 GC 探针，覆盖同库迁移拷贝数据时的行游标：
//   - copyRowCursor：各 goroutine 在栈上拼出一行并取出游标，游标在 goroutine 退出之后仍被
//     引用；
//   - copyTable：源库每批读出之后取游标，下一批查询带着上一批的游标执行。
//
// 调用方的值分配在栈上还是堆上由逃逸分析决定，它只认编译器看得见的数据流。入口若让
// 入参留在调用方的栈上，又用反射只搬内容地复制它（reflect.Copy 这类操作），栈上的切片
// 字面量与临时值会被原样搬进堆里的容器，堆里的对象于是带着指向栈的指针；goroutine 退出、
// 栈还给页分配器（或栈增长被搬走）之后，GC 扫描到这些对象就以致命错误终止进程。
//
// 这两个入口把入参交给了编译器看得见的逃逸出口，调用方的值因此分配在堆上：
//   - copyRowCursor 把行交给 schema.Field 的 ValueOf。它是函数类型的字段，间接调用的
//     参数一律视为逃逸；
//   - copyTable 读出的行经 Find 的 dest 进入 GORM 的语句，游标取自这些行。
//
// 探针在 GC 目标百分比 20 下反复制造出问题的条件：
//   - 大量短命 goroutine 各调用一次，调用方在栈上拼出行与临时值；一轮结束后让出调度并
//     做完整 GC；
//   - 取值之后，在入口的执行过程中让当前 goroutine 的栈增长，再做一次完整 GC。
//
// TestCopyRowCursorStackRowGCProbe 守住调用方的行留在堆上这一点：copyRowCursor 一旦让调用方的
// 行留在栈上、又把取到的值放进堆里的容器，它就使进程崩溃。TestCopyTableCursorGCProbe 的行
// 取自数据库，在同样的 GC 条件下守住分批拷贝的功能。真实数据库上的同一条拷贝路径见
// db_premigrate_steps_escape_gc_live_test.go。

import (
	"context"
	"fmt"
	"runtime"
	"runtime/debug"
	"sync"
	"testing"
	"unsafe"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"
	"gorm.io/gorm/schema"
)

// cursorProbeRounds 是探针的轮数，cursorProbeFanout 是每轮里调用入口的短命 goroutine
// 个数。
const (
	cursorProbeRounds = 6
	cursorProbeFanout = 8
)

// runCursorProbe 在 GC 目标百分比 20 下执行 call：每轮在 cursorProbeFanout 个短命
// goroutine 里各调用一次，call 收到从 0 起递增的序号；一轮结束后让出调度并做三次完整
// GC，让已经退出的 goroutine 的栈被回收之后仍被扫描。任何一次调用出错都原样返回。
func runCursorProbe(call func(i int) error) error {
	prev := debug.SetGCPercent(20)
	defer debug.SetGCPercent(prev)
	next := 0
	for range cursorProbeRounds {
		var wg sync.WaitGroup
		errs := make([]error, cursorProbeFanout)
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

// cursorProbeGrowStack 递归 depth 层，使当前 goroutine 的栈增长。
//
//go:noinline
func cursorProbeGrowStack(depth int) int {
	var pad [256]byte
	pad[depth&255] = byte(depth)
	if depth == 0 {
		return int(pad[0])
	}
	return int(pad[depth&255]) + cursorProbeGrowStack(depth-1)
}

// cursorProbeAnchor 返回当前栈帧上一个局部变量的地址，栈被搬走之后它随之改变。
//
//go:noinline
func cursorProbeAnchor() uintptr {
	var anchor byte
	return uintptr(unsafe.Pointer(&anchor))
}

// cursorProbeChurn 让当前 goroutine 的栈一直增长到原来的栈被搬走，随后做一次完整 GC：
// 此时仍存活的堆对象若留有指向旧栈的指针，GC 扫描到它就终止进程。
func cursorProbeChurn() {
	before := cursorProbeAnchor()
	for depth := 512; cursorProbeAnchor() == before; depth *= 2 {
		_ = cursorProbeGrowStack(depth)
	}
	runtime.GC()
}

// cursorProbeFill 用序号 i 填满 b：第 j 个字节是字母表里第 (i+j) mod 26 个字母。
func cursorProbeFill(b []byte, i int) {
	for j := range b {
		b[j] = byte('a' + (i+j)%26)
	}
}

// cursorProbeText 给出序号 i 的第 from 到 to 个字节拼成的字符串。
func cursorProbeText(i, from, to int) string {
	b := make([]byte, to)
	cursorProbeFill(b, i)
	return string(b[from:to])
}

// cursorProbeOpen 打开一个内存 SQLite 库，name 是它在进程内的库名。
func cursorProbeOpen(name string) (*gorm.DB, error) {
	db, err := gorm.Open(sqlite.Open(fmt.Sprintf("file:%s?mode=memory&cache=shared", name)), &gorm.Config{
		Logger: gormlogger.Discard,
	})
	if err != nil {
		return nil, fmt.Errorf("打开内存 SQLite %s 失败: %w", name, err)
	}
	return db, nil
}

// cursorProbeClose 关闭库的连接池。
func cursorProbeClose(db *gorm.DB) error {
	sqlDB, err := db.DB()
	if err != nil {
		return fmt.Errorf("取出连接池失败: %w", err)
	}
	if err := sqlDB.Close(); err != nil {
		return fmt.Errorf("关闭连接池失败: %w", err)
	}
	return nil
}

// cursorProbeSchema 解析 model 的表结构。
func cursorProbeSchema(db *gorm.DB, model any) (*schema.Schema, error) {
	stmt := &gorm.Statement{DB: db}
	if err := stmt.Parse(model); err != nil {
		return nil, fmt.Errorf("解析模型失败: %w", err)
	}
	return stmt.Schema, nil
}

// cursorProbeRow 是单列字符串主键的模型，行里带着经反射才会读到的各类取值：由字节切片
// 转成的字符串、指向局部变量的指针、栈上分配的字节切片。
type cursorProbeRow struct {
	Key  string `gorm:"primaryKey;type:text"`
	Seq  int
	Name string
	Num  *int
	Blob []byte
}

func (cursorProbeRow) TableName() string { return "cursor_probe_rows" }

// cursorProbeKeyRow 是复合主键的模型，主键列含保留字列、由字节切片转成的字符串列与整数列。
type cursorProbeKeyRow struct {
	Group string `gorm:"column:group;primaryKey;type:text"`
	Model string `gorm:"column:model;primaryKey;type:text"`
	Seq   int    `gorm:"column:seq;primaryKey"`
	Note  string
}

func (cursorProbeKeyRow) TableName() string { return "cursor_probe_key_rows" }

// cursorProbeKeep 按序号存放各 goroutine 取出的游标，让它们在 goroutine 退出之后仍被引用。
var cursorProbeKeep = struct {
	sync.Mutex
	cursors [][]any
}{}

// keepCursorProbe 把序号 i 的游标存进 cursorProbeKeep。
func keepCursorProbe(i int, cursor []any) {
	cursorProbeKeep.Lock()
	cursorProbeKeep.cursors[i] = cursor
	cursorProbeKeep.Unlock()
}

// cursorProbeTakeRow 在调用方 goroutine 自己的栈上拼出 cursorProbeRow 的一行，经
// copyRowCursor 取出游标。游标在 goroutine 退出之后仍被引用；核对游标之后让栈增长。
//
//go:noinline
func cursorProbeTakeRow(sch *schema.Schema, i int) error {
	var b [24]byte
	cursorProbeFill(b[:], i)
	num := i
	row := cursorProbeRow{Key: string(b[:8]), Seq: i, Name: string(b[:12]), Num: &num, Blob: b[8:16]}
	cursor := copyRowCursor(context.Background(), sch, &row)
	keepCursorProbe(i, cursor)
	key, _ := cursor[0].(string)
	if key != string(b[:8]) {
		return fmt.Errorf("序号 %d 的游标主键是 %q, want %q", i, key, string(b[:8]))
	}
	cursorProbeChurn()
	runtime.KeepAlive(row)
	return nil
}

// cursorProbeTakeKeyRow 在调用方 goroutine 自己的栈上拼出 cursorProbeKeyRow 的一行，经
// copyRowCursor 取出三列游标。游标在 goroutine 退出之后仍被引用；核对游标之后让栈增长。
//
//go:noinline
func cursorProbeTakeKeyRow(sch *schema.Schema, i int) error {
	var b [24]byte
	cursorProbeFill(b[:], i)
	row := cursorProbeKeyRow{Group: string(b[:6]), Model: string(b[6:12]), Seq: i, Note: string(b[12:])}
	cursor := copyRowCursor(context.Background(), sch, &row)
	keepCursorProbe(i, cursor)
	group, _ := cursor[0].(string)
	model, _ := cursor[1].(string)
	seq, _ := cursor[2].(int)
	if group != string(b[:6]) || model != string(b[6:12]) || seq != i {
		return fmt.Errorf("序号 %d 的游标是 %v", i, cursor)
	}
	cursorProbeChurn()
	runtime.KeepAlive(row)
	return nil
}

// TestCopyRowCursorStackRowGCProbe 让各 goroutine 用栈上拼出的行调用 copyRowCursor，模型
// 的主键依次取单列字符串与三列复合主键。
func TestCopyRowCursorStackRowGCProbe(t *testing.T) {
	db, err := cursorProbeOpen(t.Name() + "-schema")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := cursorProbeClose(db); err != nil {
			t.Error(err)
		}
	})
	rowSchema, err := cursorProbeSchema(db, &cursorProbeRow{})
	if err != nil {
		t.Fatal(err)
	}
	keySchema, err := cursorProbeSchema(db, &cursorProbeKeyRow{})
	if err != nil {
		t.Fatal(err)
	}

	cursorProbeKeep.cursors = make([][]any, cursorProbeRounds*cursorProbeFanout)
	if err := runCursorProbe(func(i int) error {
		if i%2 == 0 {
			return cursorProbeTakeRow(rowSchema, i)
		}
		return cursorProbeTakeKeyRow(keySchema, i)
	}); err != nil {
		t.Fatalf("探针: %v", err)
	}

	cursorProbeKeep.Lock()
	defer cursorProbeKeep.Unlock()
	// 逐个核对各 goroutine 留下的游标：偶数序号的行是单列主键，奇数序号的行是三列复合主键。
	for i, cursor := range cursorProbeKeep.cursors {
		if cursor == nil {
			t.Fatalf("序号 %d 没有留下游标", i)
		}
		if i%2 == 0 {
			if len(cursor) != 1 || cursor[0] != cursorProbeText(i, 0, 8) {
				t.Fatalf("序号 %d 的游标是 %v", i, cursor)
			}
			continue
		}
		if len(cursor) != 3 || cursor[0] != cursorProbeText(i, 0, 6) ||
			cursor[1] != cursorProbeText(i, 6, 12) || cursor[2] != i {
			t.Fatalf("序号 %d 的游标是 %v", i, cursor)
		}
	}
}

// cursorProbeCopy 用两个内存 SQLite 库做源库与目标库，经 copyTable 以每批两行拷贝
// cursorProbeRow 的五行。源库每批查询之前、目标库每批写入之前都让栈增长：此时上一批的
// 游标在源库的查询语句里，读出的行与待写入的批在 copyTable 的栈帧里。
//
//go:noinline
func cursorProbeCopy(name string, i int) (err error) {
	src, err := cursorProbeOpen(fmt.Sprintf("%s-%d-src", name, i))
	if err != nil {
		return err
	}
	defer func() {
		if cerr := cursorProbeClose(src); cerr != nil && err == nil {
			err = cerr
		}
	}()
	dst, err := cursorProbeOpen(fmt.Sprintf("%s-%d-dst", name, i))
	if err != nil {
		return err
	}
	defer func() {
		if cerr := cursorProbeClose(dst); cerr != nil && err == nil {
			err = cerr
		}
	}()
	if err := src.AutoMigrate(&cursorProbeRow{}); err != nil {
		return fmt.Errorf("建源表失败: %w", err)
	}
	if err := dst.AutoMigrate(&cursorProbeRow{}); err != nil {
		return fmt.Errorf("建目标表失败: %w", err)
	}
	if err := src.Callback().Query().Before("gorm:query").Register("cursor_probe:churn",
		func(*gorm.DB) { cursorProbeChurn() }); err != nil {
		return fmt.Errorf("注册源库的探针回调失败: %w", err)
	}
	if err := dst.Callback().Create().Before("gorm:create").Register("cursor_probe:churn",
		func(*gorm.DB) { cursorProbeChurn() }); err != nil {
		return fmt.Errorf("注册目标库的探针回调失败: %w", err)
	}

	var b [24]byte
	cursorProbeFill(b[:], i)
	num := i
	seed := []cursorProbeRow{
		{Key: string(b[:8]) + "-1", Seq: i, Name: string(b[:12]), Num: &num, Blob: b[8:16]},
		{Key: string(b[:8]) + "-2", Seq: i, Name: string(b[:12])},
		{Key: string(b[:8]) + "-3", Seq: i, Blob: b[8:16]},
		{Key: string(b[:8]) + "-4", Seq: i},
		{Key: string(b[:8]) + "-5", Seq: i},
	}
	if err := src.Create(&seed).Error; err != nil {
		return fmt.Errorf("写入源表失败: %w", err)
	}

	var progress []int64
	copied, total, err := copyTable[cursorProbeRow](context.Background(), copyTestHandle(src), copyTestHandle(dst),
		copyTableOptions{BatchSize: 2}, func(done, all int64) {
			progress = append(progress, done)
		})
	if err != nil {
		return fmt.Errorf("copyTable: %w", err)
	}
	if copied != 5 || total != 5 {
		return fmt.Errorf("序号 %d: copied=%d total=%d, want 5 5", i, copied, total)
	}
	if len(progress) == 0 || progress[len(progress)-1] != 5 {
		return fmt.Errorf("序号 %d: 进度记录是 %v, want 最后一条是 5", i, progress)
	}
	var count int64
	if err := dst.Model(&cursorProbeRow{}).Count(&count).Error; err != nil {
		return fmt.Errorf("统计目标表失败: %w", err)
	}
	if count != 5 {
		return fmt.Errorf("序号 %d: 目标表有 %d 行, want 5 行", i, count)
	}
	var got cursorProbeRow
	if err := dst.Where(&cursorProbeRow{Key: string(b[:8]) + "-1"}).First(&got).Error; err != nil {
		return fmt.Errorf("读出目标表的一行失败: %w", err)
	}
	if got.Seq != i || got.Name != string(b[:12]) || got.Num == nil || *got.Num != i ||
		string(got.Blob) != string(b[8:16]) {
		return fmt.Errorf("序号 %d: 目标表的一行是 %+v", i, got)
	}
	return nil
}

// TestCopyTableCursorGCProbe 让各 goroutine 用自己的源库与目标库调用 copyTable，分三批
// 拷贝五行。
func TestCopyTableCursorGCProbe(t *testing.T) {
	if err := runCursorProbe(func(i int) error { return cursorProbeCopy(t.Name(), i) }); err != nil {
		t.Fatalf("探针: %v", err)
	}
}
