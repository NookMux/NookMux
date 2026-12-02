package config

import (
	"sync"
	"testing"

	"github.com/NookMux/NookMux/pkg/jsonx"
)

// TestModelRequestRateLimitGroupConcurrentReadWrite 设置接口反复替换按分组的模型请求限流配置，请求路径与设置
// 接口同时读取它：读写由同一把锁隔开，读到的要么是替换前、要么是替换后的完整配置。本用例须带竞争检测器运行
// （go test -race），读写不加互斥时竞争检测器直接判失败。
func TestModelRequestRateLimitGroupConcurrentReadWrite(t *testing.T) {
	previous := ModelRequestRateLimitGroup
	t.Cleanup(func() {
		ModelRequestRateLimitMutex.Lock()
		ModelRequestRateLimitGroup = previous
		ModelRequestRateLimitMutex.Unlock()
	})

	// 两种互不相同的配置，写入方在两者之间来回替换。
	configurations := []map[string][2]int{{"default": {3, 1}}, {"default": {5, 2}}}
	encoded := make([]string, len(configurations))
	for i, configuration := range configurations {
		jsonStr, err := jsonx.Marshal(configuration)
		if err != nil {
			t.Fatalf("序列化限流配置失败: %v", err)
		}
		encoded[i] = string(jsonStr)
	}
	// 读取方从第一种配置开始读，此后读到的始终是两种配置之一。
	if err := UpdateModelRequestRateLimitGroupByJSONString(encoded[0]); err != nil {
		t.Fatalf("写入初始限流配置失败: %v", err)
	}

	const writers, readers, rounds = 2, 4, 200
	start := make(chan struct{})
	var wg sync.WaitGroup
	for writer := 0; writer < writers; writer++ {
		wg.Add(1)
		go func(writer int) {
			defer wg.Done()
			<-start
			for round := 0; round < rounds; round++ {
				if err := UpdateModelRequestRateLimitGroupByJSONString(encoded[(writer+round)%len(encoded)]); err != nil {
					t.Errorf("替换限流配置失败: %v", err)
					return
				}
			}
		}(writer)
	}
	for reader := 0; reader < readers; reader++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			for round := 0; round < rounds; round++ {
				total, success, found := GetGroupRateLimit("default")
				if !found || !(total == 3 && success == 1) && !(total == 5 && success == 2) {
					t.Errorf("读到的 default 分组限流配置 = [%d, %d]（存在 %v）, want [3, 1] 或 [5, 2]", total, success, found)
					return
				}
				if _, _, found := GetGroupRateLimit("absent"); found {
					t.Errorf("读到了不存在的分组 absent 的限流配置")
					return
				}
				ModelRequestRateLimitGroup2JSONString()
			}
		}()
	}
	close(start)
	wg.Wait()
}
