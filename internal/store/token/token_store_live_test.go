package tokenstore_test

import (
	"testing"

	"github.com/NookMux/NookMux/internal/httpapi/controller/testsupport"
	"github.com/NookMux/NookMux/internal/infra/redis"
	"github.com/stretchr/testify/assert"
)

// TestLiveBatchDeleteTokensSplitsLongIdLists 在当前库上批量删除令牌时主键列表超过单条语句的上限就分段，全部在
// 同一个事务里。
func TestLiveBatchDeleteTokensSplitsLongIdLists(t *testing.T) {
	bootSearchTestStore(t)
	assertBatchDeleteTokensSplitsLongIdLists(t, failSecondTokenDelete, func(t testing.TB, err error) {
		assert.ErrorIs(t, err, testsupport.FaultError, "删除失败应带着注入的数据库错误")
	})
}

// TestLiveTokenUpdateWritesZeroValues 在当前库上 Token.Update 把可编辑列的零值一并写入。
func TestLiveTokenUpdateWritesZeroValues(t *testing.T) {
	bootSearchTestStore(t)
	// 更新成功后会失效令牌缓存；这里不接缓存，按未启用 Redis 处理。
	previousRedisEnabled := redis.RedisEnabled
	redis.RedisEnabled = false
	t.Cleanup(func() { redis.RedisEnabled = previousRedisEnabled })

	seedSearchUser(t, "零值写入-属主")
	assertTokenUpdateWritesZeroValues(t)
}
