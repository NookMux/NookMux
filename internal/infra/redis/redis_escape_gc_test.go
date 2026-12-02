package redis

// 反射取值的 GC 探针，覆盖 RedisHSetObj。
//
// 调用方的值分配在栈上还是堆上由逃逸分析决定，它只认编译器看得见的数据流。入口若让
// 入参留在调用方的栈上，又用反射只搬内容地复制它（reflect.Copy 这类操作），栈上的切片
// 字面量与临时值会被原样搬进堆里的容器，堆里的对象于是带着指向栈的指针；goroutine 退出、
// 栈还给页分配器（或栈增长被搬走）之后，GC 扫描到这些对象就以致命错误终止进程。
//
// RedisHSetObj 把各字段的 reflect.Value 交给 Interface，Value 里的指针随接口流入
// fmt.Sprintf，这个出口编译器看得见，调用方的结构体因此分配在堆上；写进哈希的取值都是
// strconv 与 fmt.Sprintf 生成的字符串。
//
// 探针在 GC 目标百分比 20 下反复制造出问题的条件：
//   - 大量短命 goroutine 各调用一次，调用方在栈上拼出结构体与临时值；一轮结束后让出
//     调度并做完整 GC；
//   - 取值之后，在管道命令执行之前让当前 goroutine 的栈增长，再做一次完整 GC。
//
// TestRedisHSetObjStackInputGCProbe 守住调用方的结构体留在堆上这一点：RedisHSetObj 一旦让
// 调用方的值留在栈上、又把取到的值放进堆里的容器，它就使进程崩溃。

import (
	"context"
	"fmt"
	"maps"
	"runtime"
	"runtime/debug"
	"sync"
	"testing"
	"time"
	"unsafe"

	"github.com/alicebob/miniredis/v2"
	goredis "github.com/go-redis/redis/v8"
	"gorm.io/gorm"
)

// hashProbeRounds 是探针的轮数，hashProbeFanout 是每轮里调用入口的短命 goroutine 个数。
const (
	hashProbeRounds = 6
	hashProbeFanout = 8
)

// runHashProbe 在 GC 目标百分比 20 下执行 call：每轮在 hashProbeFanout 个短命 goroutine
// 里各调用一次，call 收到从 0 起递增的序号；一轮结束后让出调度并做三次完整 GC，让已经
// 退出的 goroutine 的栈被回收之后仍被扫描。任何一次调用出错都原样返回。
func runHashProbe(call func(i int) error) error {
	prev := debug.SetGCPercent(20)
	defer debug.SetGCPercent(prev)
	next := 0
	for range hashProbeRounds {
		var wg sync.WaitGroup
		errs := make([]error, hashProbeFanout)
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

// hashProbeGrowStack 递归 depth 层，使当前 goroutine 的栈增长。
//
//go:noinline
func hashProbeGrowStack(depth int) int {
	var pad [256]byte
	pad[depth&255] = byte(depth)
	if depth == 0 {
		return int(pad[0])
	}
	return int(pad[depth&255]) + hashProbeGrowStack(depth-1)
}

// hashProbeAnchor 返回当前栈帧上一个局部变量的地址，栈被搬走之后它随之改变。
//
//go:noinline
func hashProbeAnchor() uintptr {
	var anchor byte
	return uintptr(unsafe.Pointer(&anchor))
}

// hashProbeChurn 让当前 goroutine 的栈一直增长到原来的栈被搬走，随后做一次完整 GC：
// 此时仍存活的堆对象若留有指向旧栈的指针，GC 扫描到它就终止进程。
func hashProbeChurn() {
	before := hashProbeAnchor()
	for depth := 512; hashProbeAnchor() == before; depth *= 2 {
		_ = hashProbeGrowStack(depth)
	}
	runtime.GC()
}

// hashProbeFill 用序号 i 填满 b：第 j 个字节是字母表里第 (i+j) mod 26 个字母。
func hashProbeFill(b []byte, i int) {
	for j := range b {
		b[j] = byte('a' + (i+j)%26)
	}
}

// hashProbeText 给出序号 i 的第 from 到 to 个字节拼成的字符串。
func hashProbeText(i, from, to int) string {
	b := make([]byte, to)
	hashProbeFill(b, i)
	return string(b[from:to])
}

// hashProbeKey 给出序号 i 的哈希键名。
func hashProbeKey(i int) string {
	return fmt.Sprintf("hash-probe:%d", i)
}

// hashProbeStamp 给出序号 i 的时间字段取值。
func hashProbeStamp(i int) time.Time {
	return time.Date(2026, 11, 27, 10, 0, i, 0, time.UTC)
}

// hashProbeChurnHook 在管道命令执行之前让栈增长：RedisHSetObj 拼好的字段表此时在管道
// 命令的参数里，调用方的结构体在调用方的栈帧里。
type hashProbeChurnHook struct{}

func (hashProbeChurnHook) BeforeProcess(ctx context.Context, cmd goredis.Cmder) (context.Context, error) {
	return ctx, nil
}

func (hashProbeChurnHook) AfterProcess(ctx context.Context, cmd goredis.Cmder) error {
	return nil
}

func (hashProbeChurnHook) BeforeProcessPipeline(ctx context.Context, cmds []goredis.Cmder) (context.Context, error) {
	hashProbeChurn()
	return ctx, nil
}

func (hashProbeChurnHook) AfterProcessPipeline(ctx context.Context, cmds []goredis.Cmder) error {
	return nil
}

// hashProbeInner 是嵌套在行里的结构体。
type hashProbeInner struct {
	Tag string
}

// hashProbeRow 覆盖 RedisHSetObj 经反射取值的各类字段：整数、由字节切片转成的字符串、指向
// 局部变量的指针、栈上分配的字节切片、字符串切片字面量、布尔、嵌套的结构体指针、时间与
// 写入时跳过的软删字段。
type hashProbeRow struct {
	Id        int64
	Name      string
	Num       *int
	Blob      []byte
	Tags      []string
	Note      *string
	Enabled   bool
	Inner     *hashProbeInner
	CreatedAt time.Time
	DeletedAt gorm.DeletedAt
}

// hashProbeSet 在调用方 goroutine 自己的栈上拼出 hashProbeRow 与里面的临时值，经
// RedisHSetObj 写成哈希。
//
//go:noinline
func hashProbeSet(i int) error {
	var b [24]byte
	hashProbeFill(b[:], i)
	num := i
	note := string(b[:8])
	inner := hashProbeInner{Tag: string(b[:16])}
	row := hashProbeRow{
		Id:        int64(i),
		Name:      string(b[:]),
		Num:       &num,
		Blob:      b[8:16],
		Tags:      []string{string(b[:8]), string(b[8:16])},
		Note:      &note,
		Enabled:   i%2 == 0,
		Inner:     &inner,
		CreatedAt: hashProbeStamp(i),
	}
	err := RedisHSetObj(hashProbeKey(i), &row, time.Minute)
	runtime.KeepAlive(row)
	return err
}

// hashProbeFields 给出序号 i 的哈希里各字段的取值：Blob 按字节数组打印，DeletedAt 不写入。
func hashProbeFields(i int) map[string]string {
	return map[string]string{
		"Id":        fmt.Sprint(i),
		"Name":      hashProbeText(i, 0, 24),
		"Num":       fmt.Sprint(i),
		"Blob":      fmt.Sprint([]byte(hashProbeText(i, 8, 16))),
		"Tags":      "[" + hashProbeText(i, 0, 8) + " " + hashProbeText(i, 8, 16) + "]",
		"Note":      hashProbeText(i, 0, 8),
		"Enabled":   fmt.Sprint(i%2 == 0),
		"Inner":     fmt.Sprintf("{%s}", hashProbeText(i, 0, 16)),
		"CreatedAt": hashProbeStamp(i).Format("2006-01-02 15:04:05.999999999 -0700 MST"),
	}
}

// TestRedisHSetObjStackInputGCProbe 让各 goroutine 用栈上拼出的结构体调用 RedisHSetObj，
// 写进内嵌 Redis。管道命令执行之前，各字段的取值已经被反射取出。
func TestRedisHSetObjStackInputGCProbe(t *testing.T) {
	server := miniredis.RunT(t)
	client := goredis.NewClient(&goredis.Options{Addr: server.Addr()})
	client.AddHook(hashProbeChurnHook{})
	reader := goredis.NewClient(&goredis.Options{Addr: server.Addr()})
	previous := RDB
	RDB = client
	t.Cleanup(func() {
		RDB = previous
		for _, opened := range []*goredis.Client{client, reader} {
			if err := opened.Close(); err != nil {
				t.Errorf("关闭 Redis 客户端失败: %v", err)
			}
		}
	})

	if err := runHashProbe(hashProbeSet); err != nil {
		t.Fatalf("探针: %v", err)
	}

	ctx := context.Background()
	for i := range hashProbeRounds * hashProbeFanout {
		key := hashProbeKey(i)
		got, err := reader.HGetAll(ctx, key).Result()
		if err != nil {
			t.Fatalf("读出序号 %d 的哈希失败: %v", i, err)
		}
		if !maps.Equal(got, hashProbeFields(i)) {
			t.Fatalf("序号 %d 的哈希是 %v, want %v", i, got, hashProbeFields(i))
		}
		ttl, err := reader.TTL(ctx, key).Result()
		if err != nil {
			t.Fatalf("读出序号 %d 的哈希生存期失败: %v", i, err)
		}
		if ttl <= 0 || ttl > time.Minute {
			t.Fatalf("序号 %d 的哈希剩余生存期是 %v, want (0, 1m]", i, ttl)
		}
	}
}
