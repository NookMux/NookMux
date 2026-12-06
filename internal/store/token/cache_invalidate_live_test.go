package tokenstore_test

import (
	"context"
	"slices"
	"testing"

	"github.com/NookMux/NookMux/internal/common"
	"github.com/NookMux/NookMux/internal/infra/redis"
	"github.com/NookMux/NookMux/internal/infra/security"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	"github.com/NookMux/NookMux/internal/store/token"
	"github.com/alicebob/miniredis/v2"
	goredis "github.com/go-redis/redis/v8"
	"gorm.io/gorm/clause"
)

// useTokenCacheRedis 让令牌缓存走 Redis 模式并接入内嵌 Redis，测试结束后恢复
// 原来的开关与客户端。
func useTokenCacheRedis(t *testing.T) {
	t.Helper()
	previousEnabled, previousClient := redis.RedisEnabled, redis.RDB
	server := miniredis.RunT(t)
	client := goredis.NewClient(&goredis.Options{Addr: server.Addr()})
	if err := client.Ping(context.Background()).Err(); err != nil {
		t.Fatalf("连接内嵌 Redis 失败: %v", err)
	}
	redis.RedisEnabled, redis.RDB = true, client
	t.Cleanup(func() {
		if err := client.Close(); err != nil {
			t.Errorf("关闭内嵌 Redis 客户端失败: %v", err)
		}
		redis.RedisEnabled, redis.RDB = previousEnabled, previousClient
	})
}

// tokenCacheKeyName 给出一枚令牌的缓存键名，与令牌缓存写入、删除时使用的键名一致。
func tokenCacheKeyName(key string) string {
	return "token:" + security.GenerateHMAC(key)
}

// cachedTokenKeyNames 返回仍在缓存里的全部令牌缓存键名，按名称排序。
func cachedTokenKeyNames(t *testing.T) []string {
	t.Helper()
	names, err := redis.RDB.Keys(context.Background(), "token:*").Result()
	if err != nil {
		t.Fatalf("列出令牌缓存键失败: %v", err)
	}
	slices.Sort(names)
	return names
}

// userTokenCacheKeyNames 读回某个用户全部令牌的缓存键名，按令牌主键升序。
func userTokenCacheKeyNames(t *testing.T, userId int) []string {
	t.Helper()
	var stored []tokenstore.Token
	if err := dbstore.DB.Where(clause.Eq{Column: clause.Column{Name: "user_id"}, Value: userId}).Order(clause.OrderByColumn{Column: clause.Column{Name: "id"}}).Find(&stored).Error; err != nil {
		t.Fatalf("读回用户 %d 的令牌失败: %v", userId, err)
	}
	names := make([]string, 0, len(stored))
	for _, item := range stored {
		names = append(names, tokenCacheKeyName(item.Key))
	}
	return names
}

// TestLiveInvalidateUserTokensCache 按用户失效令牌缓存时只读取 key 列的查询在各库
// 上正确执行：该用户的令牌缓存键全部删除，其它用户的缓存键保留，没有令牌的用户
// 不改动缓存。
func TestLiveInvalidateUserTokensCache(t *testing.T) {
	bootSearchTestStore(t)
	useTokenCacheRedis(t)

	const (
		owner    = 1
		stranger = 2
		nobody   = 3
	)
	seedSearchUser(t, "缓存失效-属主")
	seedSearchUser(t, "缓存失效-他人")
	seedSearchUser(t, "缓存失效-无令牌")
	seedSearchTokens(t, owner, []searchTokenRow{
		{"属主-默认分组", "default", common.TokenStatusEnabled},
		{"属主-中文分组", "中文分组", common.TokenStatusEnabled},
	})
	seedSearchTokens(t, stranger, []searchTokenRow{
		{"他人-默认分组", "default", common.TokenStatusEnabled},
	})

	ownerCacheKeys := userTokenCacheKeyNames(t, owner)
	strangerCacheKeys := userTokenCacheKeyNames(t, stranger)
	if len(ownerCacheKeys) != 2 || len(strangerCacheKeys) != 1 {
		t.Fatalf("属主与他人的令牌数 = %d / %d, want 2 / 1", len(ownerCacheKeys), len(strangerCacheKeys))
	}
	allCacheKeys := append(slices.Clone(ownerCacheKeys), strangerCacheKeys...)
	slices.Sort(allCacheKeys)
	for _, name := range allCacheKeys {
		if err := redis.RDB.Set(context.Background(), name, "cached", 0).Err(); err != nil {
			t.Fatalf("写入令牌缓存 %s 失败: %v", name, err)
		}
	}

	// 没有令牌的用户查不到任何缓存键，缓存保持原样。
	if err := tokenstore.InvalidateUserTokensCache(nobody); err != nil {
		t.Fatalf("InvalidateUserTokensCache 失败: %v", err)
	}
	if got := cachedTokenKeyNames(t); !slices.Equal(got, allCacheKeys) {
		t.Fatalf("没有令牌的用户失效后缓存键 = %q, want %q", got, allCacheKeys)
	}

	if err := tokenstore.InvalidateUserTokensCache(owner); err != nil {
		t.Fatalf("InvalidateUserTokensCache 失败: %v", err)
	}
	if got := cachedTokenKeyNames(t); !slices.Equal(got, strangerCacheKeys) {
		t.Fatalf("属主的令牌缓存失效后剩余的缓存键 = %q, want 仅剩他人的 %q", got, strangerCacheKeys)
	}

	// 重复失效不报错，缓存不变。
	if err := tokenstore.InvalidateUserTokensCache(owner); err != nil {
		t.Fatalf("重复调用 InvalidateUserTokensCache 失败: %v", err)
	}
	if got := cachedTokenKeyNames(t); !slices.Equal(got, strangerCacheKeys) {
		t.Fatalf("重复失效后缓存键 = %q, want %q", got, strangerCacheKeys)
	}
}
