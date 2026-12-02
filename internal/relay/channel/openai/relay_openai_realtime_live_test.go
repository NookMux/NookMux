package openai

import (
	"strings"
	"testing"

	"github.com/NookMux/NookMux/internal/common"
	"github.com/NookMux/NookMux/internal/infra/redis"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	dbmigrate "github.com/NookMux/NookMux/internal/store/db/migrate"
	"github.com/NookMux/NookMux/internal/store/storetest"
)

// bootRealtimeLiveDB 清空当前库并走生产启动路径建表，日志库与主库同库。测试进程不经过应用启动时
// 的 Redis 初始化，这里关闭 Redis 与内存缓存，读取用户额度直接访问数据库。
func bootRealtimeLiveDB(t *testing.T) {
	t.Helper()

	previousRedis, previousMemoryCache := redis.RedisEnabled, common.MemoryCacheEnabled
	redis.RedisEnabled, common.MemoryCacheEnabled = false, false
	t.Cleanup(func() {
		redis.RedisEnabled, common.MemoryCacheEnabled = previousRedis, previousMemoryCache
	})
	storetest.Boot(t)
	storetest.RunAsMaster(t)
	if err := dbmigrate.InitDB(); err != nil {
		t.Fatalf("InitDB 失败: %v", err)
	}
	if err := dbmigrate.InitLogDB(); err != nil {
		t.Fatalf("InitLogDB 失败: %v", err)
	}
}

// dropUsersTable 删除用户表，让读取用户额度的语句在数据库一侧失败。
func dropUsersTable(t *testing.T) {
	t.Helper()

	tables, err := dbstore.DB.Migrator().GetTables()
	if err != nil {
		t.Fatalf("列出数据表失败: %v", err)
	}
	for _, table := range tables {
		if strings.EqualFold(table, "users") {
			if err := dbstore.DB.Migrator().DropTable(table); err != nil {
				t.Fatalf("删除用户表 %s 失败: %v", table, err)
			}
			return
		}
	}
	t.Fatalf("没有找到用户表，当前数据表: %v", tables)
}

// TestLiveOpenaiRealtimeHandlerLogsUsageLeftUncharged 清空当前库并走生产启动路径建表，
// 在真实数据库上复验会话结束时剩余用量的扣费失败被记入系统错误日志。
func TestLiveOpenaiRealtimeHandlerLogsUsageLeftUncharged(t *testing.T) {
	bootRealtimeLiveDB(t)
	dropUsersTable(t)
	assertRealtimeUsageLeftUncharged(t, "")
}
