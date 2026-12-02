package tokenstore_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/NookMux/NookMux/internal/common"
	"github.com/NookMux/NookMux/internal/common/logtest"
	"github.com/NookMux/NookMux/internal/httpapi/controller/testsupport"
	"github.com/NookMux/NookMux/internal/infra/redis"
	"github.com/NookMux/NookMux/internal/infra/runtime"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	"github.com/NookMux/NookMux/internal/store/token"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm/clause"
)

// seedLogLevelToken 以 map 行为用户 userID 写入一枚启用的令牌，columns 覆盖同名列。返回令牌的主键与密钥。
func seedLogLevelToken(t *testing.T, userID int, columns map[string]any) (id int, key string) {
	t.Helper()

	key = fmt.Sprintf("sk-log-level-%d-%d", userID, time.Now().UnixNano())
	row := map[string]any{
		"user_id":      userID,
		"key":          key,
		"name":         "log-level",
		"status":       common.TokenStatusEnabled,
		"expired_time": -1,
		"group":        "default",
	}
	for column, value := range columns {
		row[column] = value
	}
	if err := dbstore.DB.Model(&tokenstore.Token{}).Create(row).Error; err != nil {
		t.Fatalf("写入令牌失败: %v", err)
	}
	var ids []int
	if err := dbstore.DB.Model(&tokenstore.Token{}).Where(clause.Eq{Column: clause.Column{Name: "key"}, Value: key}).Pluck("id", &ids).Error; err != nil {
		t.Fatalf("读回令牌的主键失败: %v", err)
	}
	if len(ids) != 1 {
		t.Fatalf("令牌 %s 的主键 = %v, want 恰好一个", key, ids)
	}
	return ids[0], key
}

// useDirectWrites 让令牌已用额度直接写库，不进批量暂存，测试结束后复原开关。
func useDirectWrites(t *testing.T) {
	t.Helper()

	previous := common.BatchUpdateEnabled
	common.BatchUpdateEnabled = false
	t.Cleanup(func() { common.BatchUpdateEnabled = previous })
}

// disableTokenCache 关闭 Redis 模式，令牌的读取与写入只走数据库，测试结束后复原开关。
func disableTokenCache(t *testing.T) {
	t.Helper()

	previous := redis.RedisEnabled
	redis.RedisEnabled = false
	t.Cleanup(func() { redis.RedisEnabled = previous })
}

// TestLiveTokenValidationFailuresLoggedAsError 令牌校验与搜索过程中的读写失败：按密钥读取令牌失败、把过期或额度耗尽的
// 令牌标记为失效时写入失败、时段或周期额度重置失败且重新加载也失败、模糊搜索前的令牌数量检查失败。失败原因记入系统
// 错误日志并带上出错的语句的原因。
func TestLiveTokenValidationFailuresLoggedAsError(t *testing.T) {
	bootSearchTestStore(t)
	disableTokenCache(t)
	seedSearchUser(t, "log-level-owner")
	const userID = 1
	now := time.Now().Unix()
	oneHourAgo, twoDaysAgo := now-3600, now-2*24*3600

	// 重置时段或周期额度失败后校验会重新加载令牌：第一次读取是校验开始时的查找，第二次是时段与周期限额的
	// 刷新，第三次才是失败后的重新加载。
	failWritesAndThirdRead := func(t *testing.T) func() {
		stopUpdates := testsupport.FailUpdates(t, testsupport.TableOf("tokens"))
		stopReads := testsupport.FailReads(t, testsupport.ReadsFrom("tokens", 3))
		return func() {
			stopReads()
			stopUpdates()
		}
	}
	cases := []struct {
		name    string
		token   map[string]any // 令牌行的附加列
		inject  func(t *testing.T) (stop func())
		want    string // 应记入系统错误日志的失败原因
		wantErr error  // ValidateUserToken 应返回的错误
	}{
		{
			name:    "按密钥读取令牌失败",
			inject:  func(t *testing.T) func() { return testsupport.FailReads(t, testsupport.TableOf("tokens")) },
			want:    "ValidateUserToken: failed to get token: " + testsupport.FaultError.Error(),
			wantErr: dbstore.ErrDatabase,
		},
		{
			name:    "标记过期失败",
			token:   map[string]any{"expired_time": oneHourAgo},
			inject:  func(t *testing.T) func() { return testsupport.FailUpdates(t, testsupport.TableOf("tokens")) },
			want:    "failed to update token status: " + testsupport.FaultError.Error(),
			wantErr: dbstore.ErrTokenInvalid,
		},
		{
			name:    "标记额度耗尽失败",
			token:   map[string]any{"quota_type": 1, "remain_quota": 0},
			inject:  func(t *testing.T) func() { return testsupport.FailUpdates(t, testsupport.TableOf("tokens")) },
			want:    "failed to update token status: " + testsupport.FaultError.Error(),
			wantErr: dbstore.ErrTokenInvalid,
		},
		{
			name: "重置时段额度失败且重新加载失败",
			token: map[string]any{
				"quota_type": 2, "window_hours": 1, "window_start_time": oneHourAgo,
				"window_quota": 100, "window_used_quota": 10,
			},
			inject:  failWritesAndThirdRead,
			want:    fmt.Sprintf("failed to reset window quota: %v; reload token: %v", testsupport.FaultError, testsupport.FaultError),
			wantErr: dbstore.ErrDatabase,
		},
		{
			name: "重置周期额度失败且重新加载失败",
			token: map[string]any{
				"quota_type": 3, "window_hours": 1, "window_start_time": now,
				"window_quota": 100, "cycle_days": 1, "cycle_start_time": twoDaysAgo, "cycle_quota": 100,
			},
			inject:  failWritesAndThirdRead,
			want:    fmt.Sprintf("failed to reset cycle quota: %v; reload token: %v", testsupport.FaultError, testsupport.FaultError),
			wantErr: dbstore.ErrDatabase,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, key := seedLogLevelToken(t, userID, tc.token)
			regular, failures := logtest.CaptureSysWriters(t)
			stop := tc.inject(t)

			_, err := tokenstore.ValidateUserToken(key)

			stop()
			require.ErrorIs(t, err, tc.wantErr, "ValidateUserToken 返回的错误")
			logtest.AssertFailureLoggedAsError(t, regular, failures, tc.want)
		})
	}

	t.Run("模糊搜索前的令牌数量检查失败", func(t *testing.T) {
		regular, failures := logtest.CaptureSysWriters(t)
		stop := testsupport.FailReads(t, testsupport.CountOf("tokens"))

		_, _, err := tokenstore.SearchUserTokens(userID, "ab%", "", "", 0, false, 0, 10)

		stop()
		require.ErrorIs(t, err, testsupport.FaultError, "SearchUserTokens 返回的错误")
		logtest.AssertFailureLoggedAsError(t, regular, failures, "failed to count user tokens: "+testsupport.FaultError.Error())
	})
}

// TestLiveTokenUnknownKeyKeptOnRegularLog 校验的令牌不存在：请求以令牌无效结束，这是调用方拿了无效的令牌，不属于
// 系统故障，只记普通日志。
func TestLiveTokenUnknownKeyKeptOnRegularLog(t *testing.T) {
	bootSearchTestStore(t)
	disableTokenCache(t)
	regular, failures := logtest.CaptureSysWriters(t)

	result, err := tokenstore.ValidateUserToken("sk-log-level-unknown")

	require.ErrorIs(t, err, dbstore.ErrTokenInvalid, "令牌不存在时 ValidateUserToken 返回的错误")
	require.Nil(t, result, "令牌不存在时不应返回令牌")
	logtest.AssertKeptOnRegularLog(t, regular, failures, "ValidateUserToken: failed to get token: "+dbstore.ErrNotFound.Error())
}

// TestLiveTokenCacheSyncFailureLoggedAsError 令牌的额度变动与增删改已经落库，随后把变动同步到令牌缓存失败：缓存里的
// 令牌从此与数据库不一致，同步失败的原因记入系统错误日志。
func TestLiveTokenCacheSyncFailureLoggedAsError(t *testing.T) {
	bootSearchTestStore(t)
	seedSearchUser(t, "log-level-cache")
	useDirectWrites(t)
	// 缓存走 Redis 模式，客户端是一个已经关闭的连接池：对缓存的每次读写都失败。
	testsupport.FailUserCacheInvalidation(t)

	id, key := seedLogLevelToken(t, 1, map[string]any{"quota_type": 3, "window_hours": 1, "window_start_time": time.Now().Unix(),
		"window_quota": 100, "cycle_days": 1, "cycle_start_time": time.Now().Unix(), "cycle_quota": 100})
	changes := []struct {
		name string
		call func() error
		want []string // 每一项是应记入系统错误日志的一条失败原因
	}{
		{"增加额度", func() error { return tokenstore.IncreaseTokenQuota(id, key, 5) }, []string{
			"failed to increase token quota: ", "failed to decrease token used quota: "}},
		{"扣减额度", func() error { return tokenstore.DecreaseTokenQuota(id, key, 5) }, []string{
			"failed to decrease token quota: ", "failed to increase token used quota: "}},
		{"已用额度变动", func() error { return tokenstore.UpdateTokenUsedQuota(id, key, 5) }, []string{"failed to update token used quota: "}},
		{"增加时段已用额度", func() error { return tokenstore.IncreaseWindowQuota(id, key, 5) }, []string{"failed to increase window quota: "}},
		{"扣减时段已用额度", func() error { return tokenstore.DecreaseWindowQuota(id, key, 5) }, []string{"failed to increase window used quota: "}},
		{"增加周期已用额度", func() error { return tokenstore.IncreaseCycleQuota(id, key, 5) }, []string{"failed to increase cycle quota: "}},
		{"扣减周期已用额度", func() error { return tokenstore.DecreaseCycleQuota(id, key, 5) }, []string{"failed to increase cycle used quota: "}},
	}
	for _, change := range changes {
		t.Run(change.name, func(t *testing.T) {
			regular, failures := logtest.CaptureSysWriters(t)

			require.NoError(t, change.call(), "额度变动应已落库")
			runtime.WaitRelayTasks()

			for _, want := range change.want {
				logtest.AssertFailureLoggedAsError(t, regular, failures, want, testsupport.ClosedRedisClientError)
			}
		})
	}

	writes := []struct {
		name string
		call func(*tokenstore.Token) error
		want string
	}{
		{"更新令牌", (*tokenstore.Token).Update, "failed to invalidate token cache: "},
		{"更新状态与访问时间", (*tokenstore.Token).SelectUpdate, "failed to update token cache: "},
		{"删除令牌", (*tokenstore.Token).Delete, "failed to delete token cache: "},
	}
	for _, write := range writes {
		t.Run(write.name, func(t *testing.T) {
			_, key := seedLogLevelToken(t, 1, nil)
			loaded, err := tokenstore.GetTokenByKey(key, true)
			require.NoError(t, err, "读回令牌失败")
			runtime.WaitRelayTasks()
			regular, failures := logtest.CaptureSysWriters(t)

			require.NoError(t, write.call(loaded), "写入应已落库")
			runtime.WaitRelayTasks()

			logtest.AssertFailureLoggedAsError(t, regular, failures, write.want, testsupport.ClosedRedisClientError)
		})
	}
}

// TestLiveTokenCacheMaintenanceAfterReadKeptOnRegularLog 读库成功之后以数据库快照冷初始化或修复令牌缓存是尽力而为的
// 缓存维护：返回给调用方的令牌取自数据库，维护失败只意味着下一次读取继续回源，失败原因只记普通日志。
func TestLiveTokenCacheMaintenanceAfterReadKeptOnRegularLog(t *testing.T) {
	bootSearchTestStore(t)
	seedSearchUser(t, "log-level-maintain")
	testsupport.FailUserCacheInvalidation(t)
	id, key := seedLogLevelToken(t, 1, nil)

	reads := []struct {
		name string
		call func() (*tokenstore.Token, error)
	}{
		{"按密钥读取", func() (*tokenstore.Token, error) { return tokenstore.GetTokenByKey(key, true) }},
		{"按主键读取", func() (*tokenstore.Token, error) { return tokenstore.GetTokenById(id) }},
	}
	for _, read := range reads {
		t.Run(read.name, func(t *testing.T) {
			regular, failures := logtest.CaptureSysWriters(t)

			loaded, err := read.call()
			require.NoError(t, err, "读取应从数据库拿到令牌")
			require.Equal(t, id, loaded.Id, "读回的令牌")
			runtime.WaitRelayTasks()

			logtest.AssertKeptOnRegularLog(t, regular, failures, "failed to init token cache: ", testsupport.ClosedRedisClientError)
		})
	}
}
