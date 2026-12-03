package dbstore

import (
	"sync"
	"sync/atomic"
	"testing"
)

// TestEscapeToHeapReturnsOwnRows escapeToHeap 每次调用各建一个 holder，存进包级的 escapeSink 之后经自己手里的
// 指针取回，并发的调用取不回别人的 rows。每个 goroutine 反复调用并核对取回的是自己交进去的那个切片指针。
func TestEscapeToHeapReturnsOwnRows(t *testing.T) {
	const goroutines, rounds = 16, 200000
	var mismatches atomic.Int64
	var wg sync.WaitGroup
	gate := make(chan struct{})
	for g := 0; g < goroutines; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			rows := make([]int, 1)
			<-gate
			for i := 0; i < rounds; i++ {
				got := escapeToHeap(&rows)
				if other, ok := got.(*[]int); !ok || other != &rows {
					mismatches.Add(1)
				}
			}
		}(g)
	}
	close(gate)
	wg.Wait()
	if n := mismatches.Load(); n != 0 {
		t.Errorf("%d 个 goroutine 各调用 %d 次，escapeToHeap 有 %d 次取回了别的调用方的 rows", goroutines, rounds, n)
	}
}
