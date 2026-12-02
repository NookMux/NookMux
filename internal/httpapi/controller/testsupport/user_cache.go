package testsupport

import (
	"sync"
	"testing"

	"github.com/NookMux/NookMux/internal/infra/redis"
	"github.com/NookMux/NookMux/internal/infra/runtime"
	goredis "github.com/go-redis/redis/v8"
)

// ClosedRedisClientError 是 Redis 客户端已经关闭时它的操作返回的错误文字。
const ClosedRedisClientError = "redis: client is closed"

// FailUserCacheInvalidation 让用户缓存的失效操作失败：缓存走 Redis 模式，客户端是一个已经关闭的连接池。
// 切换与复原前都先排空后台任务，后台协程不会读写到切换中的缓存开关与客户端。返回的函数撤销故障。
func FailUserCacheInvalidation(t testing.TB) (stop func()) {
	t.Helper()

	runtime.WaitRelayTasks()
	previousEnabled, previousClient := redis.RedisEnabled, redis.RDB
	client := goredis.NewClient(&goredis.Options{Addr: "127.0.0.1:1"})
	if err := client.Close(); err != nil {
		t.Fatalf("关闭测试用的 Redis 客户端失败: %v", err)
	}
	redis.RedisEnabled, redis.RDB = true, client
	var once sync.Once
	stop = func() {
		once.Do(func() {
			runtime.WaitRelayTasks()
			redis.RedisEnabled, redis.RDB = previousEnabled, previousClient
		})
	}
	t.Cleanup(stop)
	return stop
}
