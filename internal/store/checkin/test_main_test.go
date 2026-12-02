package checkinstore_test

import (
	"os"
	"testing"

	"github.com/NookMux/NookMux/internal/infra/redis"
)

// TestMain 关闭用户缓存：测试进程不装配 Redis 客户端，签到成功后的异步缓存更新
// 访问空客户端会崩溃。开关在整个进程内保持关闭，异步更新读到的一直是这个取值。
func TestMain(m *testing.M) {
	redis.RedisEnabled = false
	os.Exit(m.Run())
}
