package testsupport

import (
	"testing"

	"github.com/NookMux/NookMux/internal/common"
	"github.com/NookMux/NookMux/internal/infra/redis"
	"github.com/NookMux/NookMux/internal/infra/runtime"
	"github.com/NookMux/NookMux/internal/store/storetest"
)

// BootLive 让接下来的 dbmigrate.InitDB / dbmigrate.InitLogDB 面对一个空的真实库，
// 库的种类取自 storetest.Current；缓存开关与 OpenTestDB 一致，由 disableCache 关闭。
func BootLive(t testing.TB) {
	t.Helper()

	storetest.Boot(t)
	storetest.RunAsMaster(t)
	disableCache(t)
}

// disableCache 关闭 Redis 与内存缓存，测试结束时复原。测试进程不经过应用启动时的
// Redis 初始化：RedisEnabled 停在默认的开启状态而客户端为空，读库函数一旦走缓存
// 路径就会解引用空客户端。切换与复原前都先排空后台任务，后台协程不会读写到切换中的缓存开关。
func disableCache(t testing.TB) {
	t.Helper()

	runtime.WaitRelayTasks()
	previousRedis, previousMemoryCache := redis.RedisEnabled, common.MemoryCacheEnabled
	redis.RedisEnabled, common.MemoryCacheEnabled = false, false
	t.Cleanup(func() {
		runtime.WaitRelayTasks()
		redis.RedisEnabled, common.MemoryCacheEnabled = previousRedis, previousMemoryCache
	})
}
