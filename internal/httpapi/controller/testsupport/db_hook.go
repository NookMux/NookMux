package testsupport

import (
	"fmt"
	"sync"
	"testing"

	"github.com/NookMux/NookMux/internal/infra/runtime"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	"gorm.io/gorm"
)

// AfterRead 让 match 命中的读取语句（Find、First 等）在执行完毕后调用 hook，返回的函数撤销挂载。
// 用来复现「一个请求读到数据之后、写入之前，数据被别的请求改掉」的交错：hook 在这一刻改写数据。
// hook 里再读同一张表会再次经过这里，match 用 NthReadOf 限定到某一次读取。hook 可能在请求自己的
// 协程上执行，里面只记录结果，由用例在请求返回后断言。
// 作为子查询被拼进其它语句的空跑（DryRun）不在作用范围内，与故障注入一致；需要时传 IncludingDryRun。
func AfterRead(t testing.TB, match StatementMatcher, hook func(), opts ...FaultOption) (stop func()) {
	t.Helper()

	scope := newFaultScope(opts)
	runtime.WaitRelayTasks()
	reads := dbstore.DB.Callback().Query()
	name := fmt.Sprintf("testsupport:after_read_%d", faultSequence.Add(1))
	if err := reads.After("gorm:query").Register(name, func(tx *gorm.DB) {
		if scope.inScope(tx) && match(tx) {
			hook()
		}
	}); err != nil {
		t.Fatalf("注册读取后回调失败: %v", err)
	}
	var once sync.Once
	stop = func() {
		once.Do(func() {
			if err := reads.Remove(name); err != nil {
				t.Errorf("移除读取后回调失败: %v", err)
			}
		})
	}
	t.Cleanup(stop)
	return stop
}
