package usercontroller_test

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/NookMux/NookMux/internal/common"
	"github.com/NookMux/NookMux/internal/httpapi/controller/testsupport"
	"github.com/NookMux/NookMux/internal/infra/runtime"
	"github.com/NookMux/NookMux/internal/infra/security"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	tokenstore "github.com/NookMux/NookMux/internal/store/token"
	userstore "github.com/NookMux/NookMux/internal/store/user"
	goredis "github.com/go-redis/redis/v8"
	"gorm.io/gorm/clause"
)

// cacheWrites 是会改写缓存键内容的 Redis 命令。
var cacheWrites = map[string]bool{"hset": true, "hmset": true, "hincrby": true, "hdel": true, "expire": true}

// redisCommandLog 记录内嵌 Redis 客户端发出去的每一条命令，每条写成「命令名 参数…」。
type redisCommandLog struct {
	mu       sync.Mutex
	commands []string
}

func (commands *redisCommandLog) BeforeProcess(ctx context.Context, cmd goredis.Cmder) (context.Context, error) {
	commands.record(cmd)
	return ctx, nil
}

func (commands *redisCommandLog) AfterProcess(ctx context.Context, cmd goredis.Cmder) error {
	return nil
}

func (commands *redisCommandLog) BeforeProcessPipeline(ctx context.Context, cmds []goredis.Cmder) (context.Context, error) {
	for _, cmd := range cmds {
		commands.record(cmd)
	}
	return ctx, nil
}

func (commands *redisCommandLog) AfterProcessPipeline(ctx context.Context, cmds []goredis.Cmder) error {
	return nil
}

// record 记下一条命令。
func (commands *redisCommandLog) record(cmd goredis.Cmder) {
	args := cmd.Args()
	parts := make([]string, 0, len(args))
	parts = append(parts, cmd.Name())
	for _, arg := range args[1:] {
		parts = append(parts, fmt.Sprint(arg))
	}
	commands.mu.Lock()
	defer commands.mu.Unlock()
	commands.commands = append(commands.commands, strings.Join(parts, " "))
}

// reset 清空已记录的命令。
func (commands *redisCommandLog) reset() {
	commands.mu.Lock()
	defer commands.mu.Unlock()
	commands.commands = nil
}

// count 返回作用于键 key 的 name 命令的条数。
func (commands *redisCommandLog) count(name, key string) int {
	commands.mu.Lock()
	defer commands.mu.Unlock()
	count := 0
	for _, command := range commands.onLocked(key) {
		if commandName, _, _ := strings.Cut(command, " "); commandName == name {
			count++
		}
	}
	return count
}

// on 返回作用于键 key 的命令，按发出的顺序。
func (commands *redisCommandLog) on(key string) []string {
	commands.mu.Lock()
	defer commands.mu.Unlock()
	return commands.onLocked(key)
}

// onLocked 返回键名是 key 的命令；调用方持有 commands.mu。除 EVAL 以脚本内容打头之外，命令的第一个参数就是键名。
func (commands *redisCommandLog) onLocked(key string) []string {
	var matched []string
	for _, command := range commands.commands {
		name, rest, _ := strings.Cut(command, " ")
		if name != "eval" && (rest == key || strings.HasPrefix(rest, key+" ")) {
			matched = append(matched, command)
		}
	}
	return matched
}

// seedUserToken 给用户 userID 写入一把密钥为 key 的启用令牌。
func seedUserToken(t *testing.T, userID int, key string) {
	t.Helper()

	row := map[string]any{"user_id": userID, "key": key, "name": key, "status": common.TokenStatusEnabled}
	if err := dbstore.DB.Model(&tokenstore.Token{}).Create(row).Error; err != nil {
		t.Fatalf("写入用户 %d 的令牌失败: %v", userID, err)
	}
}

// assertCachesInvalidatedOnce 经 request 变更用户 userID，并断言这次变更的缓存动作：用户缓存只失效一次，此外既不
// 刷新也不按增量维护；仍在库里的令牌，它的缓存也只失效一次。执行前先把用户缓存建好：带有效期的哈希才会被
// 刷新或按增量维护，冷缓存下这些动作不会发出。
func assertCachesInvalidatedOnce(t *testing.T, userID int, request func(t *testing.T) testsupport.APIResponse) {
	t.Helper()

	tokenKey := fmt.Sprintf("cache-once-token-%d", userID)
	seedUserToken(t, userID, tokenKey)

	runtime.WaitRelayTasks()
	client := useEmbeddedRedis(t)
	commands := &redisCommandLog{}
	client.AddHook(commands)
	userCache := fmt.Sprintf("user:%d", userID)
	if _, err := userstore.GetUserCache(userID); err != nil {
		t.Fatalf("建立用户 %d 的缓存失败: %v", userID, err)
	}
	runtime.WaitRelayTasks()
	if commands.count("hset", userCache) != 1 {
		t.Fatalf("用户缓存 %s 没有建立，发往它的命令：%q", userCache, commands.on(userCache))
	}
	commands.reset()

	done := request(t)
	// 请求期间排下的后台任务都已执行，这次变更的缓存动作全部记在 commands 里。
	runtime.WaitRelayTasks()
	testsupport.AssertAPISuccess(t, done)

	if got := commands.count("del", userCache); got != 1 {
		t.Errorf("用户缓存 %s 失效了 %d 次, want 1 次；发往它的命令：%q", userCache, got, commands.on(userCache))
	}
	for _, command := range commands.on(userCache) {
		if name, _, _ := strings.Cut(command, " "); cacheWrites[name] {
			t.Errorf("失效之外用户缓存 %s 还被改写：%q", userCache, command)
		}
	}

	// 用户被硬删除时令牌行随同一事务删除，提交之后没有令牌缓存要失效。
	var remaining int64
	if err := dbstore.DB.Model(&tokenstore.Token{}).Where(clause.Eq{Column: clause.Column{Name: "user_id"}, Value: userID}).Count(&remaining).Error; err != nil {
		t.Fatalf("统计用户 %d 的令牌失败: %v", userID, err)
	}
	tokenCache := "token:" + security.GenerateHMAC(tokenKey)
	want := 0
	if remaining > 0 {
		want = 1
	}
	if got := commands.count("del", tokenCache); got != want {
		t.Errorf("令牌缓存 %s 失效了 %d 次, want %d 次", tokenCache, got, want)
	}
}

// assertQuotaAdjustmentsInvalidateCachesOnce 管理员增加、扣减与覆盖用户额度：额度写入只写库，用户缓存与令牌缓存
// 只在操作日志与审计日志之后失效一次。
func assertQuotaAdjustmentsInvalidateCachesOnce(t *testing.T) {
	t.Helper()

	for _, mode := range []struct {
		name  string
		mode  string
		value int
	}{
		{name: "增加", mode: "add", value: 50},
		{name: "扣减", mode: "subtract", value: 50},
		{name: "覆盖", mode: "override", value: 300},
	} {
		t.Run(mode.name, func(t *testing.T) {
			adminID := testsupport.SeedUser(t, "co-quota-admin-"+mode.mode, nil)
			userID := testsupport.SeedUser(t, "co-quota-"+mode.mode, map[string]any{"quota": 100})
			router := manageUserRouter(adminID)
			body := fmt.Sprintf("{\"id\":%d,\"action\":\"add_quota\",\"mode\":%q,\"value\":%d}", userID, mode.mode, mode.value)
			assertCachesInvalidatedOnce(t, userID, func(t *testing.T) testsupport.APIResponse {
				return postUserRoute(t, router, "/api/user/manage", body)
			})
		})
	}
}

// assertUserChangesInvalidateCachesOnce 用户控制器的每个入口变更用户之后，用户缓存只失效一次，此外不刷新也不按
// 增量维护；仍在库里的令牌，它的缓存也只失效一次。
func assertUserChangesInvalidateCachesOnce(t *testing.T) {
	t.Helper()

	for _, site := range cacheInvalidationSites() {
		t.Run(site.name, func(t *testing.T) {
			attempt := site.arrange(t)
			assertCachesInvalidatedOnce(t, attempt.userID, attempt.request)
		})
	}
	assertQuotaAdjustmentsInvalidateCachesOnce(t)
}

// 变更用户之后，用户缓存只失效一次，此外不刷新也不按增量维护；仍在库里的令牌，它的缓存也只失效一次。
func TestUserChangesInvalidateCachesOnce(t *testing.T) {
	openCacheInvalidationTestDB(t)
	testsupport.InitTranslations(t)
	testsupport.EnableAudit(t)
	assertUserChangesInvalidateCachesOnce(t)
}
