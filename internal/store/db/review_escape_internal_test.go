package dbstore

import (
	"sync"
	"sync/atomic"
	"testing"
)

// TestReviewEscapeToHeapReturnsOwnRows escapeToHeap 在多个调用方之间共享包级的 escapeSink：一个调用方
// Store 之后、Load 之前，另一个调用方 Store 了，它取回的就是别人的 rows。每个 goroutine 反复调用并核对
// 取回的是不是自己交进去的那个切片指针。
func TestReviewEscapeToHeapReturnsOwnRows(t *testing.T) {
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
