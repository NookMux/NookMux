package misccontroller_test

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/NookMux/NookMux/internal/common"
	misccontroller "github.com/NookMux/NookMux/internal/httpapi/controller/misc"
	"github.com/NookMux/NookMux/internal/httpapi/controller/testsupport"
	"github.com/NookMux/NookMux/internal/i18n"
	"github.com/NookMux/NookMux/internal/infra/redis"
	"github.com/NookMux/NookMux/internal/infra/runtime"
	"github.com/NookMux/NookMux/internal/infra/security"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	logstore "github.com/NookMux/NookMux/internal/store/log"
	tokenstore "github.com/NookMux/NookMux/internal/store/token"
	userstore "github.com/NookMux/NookMux/internal/store/user"
	"github.com/alicebob/miniredis/v2"
	goredis "github.com/go-redis/redis/v8"
)

// 找回口令用例的账户：邮箱、重置凭证、原口令与新口令。
const (
	resetEmail       = "reset-cache@example.com"
	resetToken       = "reset-cache-token"
	originalPassword = "original-password"
	newPassword      = "new-password-123"
)

// openPasswordResetCacheTestDB 用 SQLite 准备找回口令用到的表。
func openPasswordResetCacheTestDB(t *testing.T) {
	t.Helper()

	testsupport.OpenTestDB(t, &userstore.User{}, &tokenstore.Token{}, &logstore.Log{})
}

// seedResetTarget 写入邮箱为 resetEmail、口令为 originalPassword、名下有一把启用令牌的用户，并把 resetToken
// 登记为它的重置凭证。返回用户主键与令牌密钥。
func seedResetTarget(t *testing.T) (int, string) {
	t.Helper()

	hash, err := security.Password2Hash(originalPassword)
	if err != nil {
		t.Fatalf("生成原口令的哈希失败: %v", err)
	}
	userID := testsupport.SeedUser(t, "reset-cache-target", map[string]any{"email": resetEmail, "password": hash})
	const tokenKey = "reset-cache-target-token"
	row := map[string]any{"user_id": userID, "key": tokenKey, "name": tokenKey, "status": common.TokenStatusEnabled}
	if err := dbstore.DB.Model(&tokenstore.Token{}).Create(row).Error; err != nil {
		t.Fatalf("写入用户 %d 的令牌失败: %v", userID, err)
	}
	security.RegisterVerificationCodeWithKey(resetEmail, resetToken, security.PasswordResetPurpose)
	return userID, tokenKey
}

// resetPassword 提交一次找回口令的请求：以 resetToken 为重置凭证，把口令改为 newPassword。
func resetPassword(t *testing.T) testsupport.APIResponse {
	t.Helper()

	body := fmt.Sprintf("{\"email\":%q,\"token\":%q,\"new_password\":%q}", resetEmail, resetToken, newPassword)
	return testsupport.Call(t, misccontroller.ResetPassword, testsupport.Request{Method: http.MethodPost, Target: "/api/user/reset", Body: body})
}

// assertPasswordResetApplied 断言口令重置已经写入数据库：用户的口令是新口令，凭证版本号由 1 变为 2。
func assertPasswordResetApplied(t *testing.T, userID int) {
	t.Helper()

	user, found := testsupport.LoadUser(t, userID)
	if !found {
		t.Fatalf("用户 %d 不在库里", userID)
	}
	if !security.ValidatePasswordAndHash(newPassword, user.Password) {
		t.Errorf("用户 %d 的口令没有写入新口令", userID)
	}
	if user.AuthVersion != 2 {
		t.Errorf("用户 %d 的凭证版本号 = %d, want 2", userID, user.AuthVersion)
	}
}

// deletedKeys 是内嵌 Redis 客户端的钩子，记下 DEL 命令所作用的键。
type deletedKeys struct {
	mu   sync.Mutex
	keys []string
}

func (d *deletedKeys) BeforeProcess(ctx context.Context, cmd goredis.Cmder) (context.Context, error) {
	d.record(cmd)
	return ctx, nil
}

func (d *deletedKeys) AfterProcess(context.Context, goredis.Cmder) error { return nil }

func (d *deletedKeys) BeforeProcessPipeline(ctx context.Context, cmds []goredis.Cmder) (context.Context, error) {
	for _, cmd := range cmds {
		d.record(cmd)
	}
	return ctx, nil
}

func (d *deletedKeys) AfterProcessPipeline(context.Context, []goredis.Cmder) error { return nil }

// record 记下一条 DEL 命令所作用的键。
func (d *deletedKeys) record(cmd goredis.Cmder) {
	if cmd.Name() != "del" {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, arg := range cmd.Args()[1:] {
		d.keys = append(d.keys, fmt.Sprint(arg))
	}
}

// count 返回作用于键 key 的 DEL 命令条数。
func (d *deletedKeys) count(key string) int {
	d.mu.Lock()
	defer d.mu.Unlock()
	count := 0
	for _, deleted := range d.keys {
		if deleted == key {
			count++
		}
	}
	return count
}

// useEmbeddedRedis 让缓存走 Redis 模式并接入内嵌 Redis，测试结束时排空后台任务、复原开关与客户端并关闭客户端。
func useEmbeddedRedis(t *testing.T) *goredis.Client {
	t.Helper()

	previousEnabled, previousClient := redis.RedisEnabled, redis.RDB
	server := miniredis.RunT(t)
	client := goredis.NewClient(&goredis.Options{Addr: server.Addr()})
	redis.RedisEnabled, redis.RDB = true, client
	t.Cleanup(func() {
		runtime.WaitRelayTasks()
		redis.RedisEnabled, redis.RDB = previousEnabled, previousClient
		if err := client.Close(); err != nil {
			t.Errorf("关闭内嵌 Redis 的客户端失败: %v", err)
		}
	})
	return client
}

// assertResetPasswordInvalidatesCachesOnce 口令重置提交之后失效用户缓存与令牌缓存：两个缓存各失效一次，
// 找回口令回应成功，重置凭证被消费。
func assertResetPasswordInvalidatesCachesOnce(t *testing.T) {
	t.Helper()

	userID, tokenKey := seedResetTarget(t)
	deletions := &deletedKeys{}
	useEmbeddedRedis(t).AddHook(deletions)

	done := resetPassword(t)
	testsupport.AssertAPISuccess(t, done)
	if want := testsupport.MessageOf(t, i18n.MsgMiscPasswordResetSuccess); done.Message != want {
		t.Errorf("message = %q, want %q", done.Message, want)
	}
	assertPasswordResetApplied(t, userID)
	if security.VerifyCodeWithKey(resetEmail, resetToken, security.PasswordResetPurpose) {
		t.Errorf("重置成功后重置凭证应被消费")
	}
	if got := deletions.count(fmt.Sprintf("user:%d", userID)); got != 1 {
		t.Errorf("用户缓存失效了 %d 次, want 1 次", got)
	}
	if got := deletions.count("token:" + security.GenerateHMAC(tokenKey)); got != 1 {
		t.Errorf("令牌缓存失效了 %d 次, want 1 次", got)
	}
}

// assertResetPasswordReportsUserCacheInvalidationFailure 口令重置提交之后失效用户缓存出错：回应数据库错误，
// 系统错误日志带上出错的是哪一步与原因；已经提交的口令重置不回滚。
func assertResetPasswordReportsUserCacheInvalidationFailure(t *testing.T) {
	t.Helper()

	userID, _ := seedResetTarget(t)
	logs := testsupport.CaptureSysError(t)
	runtime.WaitRelayTasks()
	stop := testsupport.FailUserCacheInvalidation(t)
	failed := resetPassword(t)
	runtime.WaitRelayTasks()
	stop()

	testsupport.AssertAPIFailure(t, failed, i18n.MsgDatabaseError)
	logText := logs.String()
	for _, want := range []string{"failed to invalidate user cache after resetting password", testsupport.ClosedRedisClientError} {
		if !strings.Contains(logText, want) {
			t.Errorf("系统错误日志里没有 %q，实际为 %q", want, logText)
		}
	}
	assertPasswordResetApplied(t, userID)
}

// assertResetPasswordReportsTokenCacheInvalidationFailure 口令重置提交之后失效令牌缓存出错（读取用户的令牌失败）：
// 回应数据库错误，系统错误日志带上出错的是哪一步与原因；已经提交的口令重置不回滚。
func assertResetPasswordReportsTokenCacheInvalidationFailure(t *testing.T) {
	t.Helper()

	userID, _ := seedResetTarget(t)
	useEmbeddedRedis(t)
	logs := testsupport.CaptureSysError(t)
	stop := testsupport.FailReads(t, testsupport.TableOf("tokens"))
	failed := resetPassword(t)
	stop()

	testsupport.AssertAPIFailure(t, failed, i18n.MsgDatabaseError)
	logText := logs.String()
	for _, want := range []string{"failed to invalidate token cache after resetting password", testsupport.FaultError.Error()} {
		if !strings.Contains(logText, want) {
			t.Errorf("系统错误日志里没有 %q，实际为 %q", want, logText)
		}
	}
	assertPasswordResetApplied(t, userID)
}

// 找回口令成功：用户缓存与令牌缓存各失效一次，回应与重置凭证的消费不变。
func TestResetPasswordInvalidatesCachesOnce(t *testing.T) {
	openPasswordResetCacheTestDB(t)
	assertResetPasswordInvalidatesCachesOnce(t)
}

// 找回口令提交之后失效用户缓存出错：回应数据库错误，已经提交的口令重置不回滚。
func TestResetPasswordReportsUserCacheInvalidationFailure(t *testing.T) {
	openPasswordResetCacheTestDB(t)
	assertResetPasswordReportsUserCacheInvalidationFailure(t)
}

// 找回口令提交之后失效令牌缓存出错：回应数据库错误，已经提交的口令重置不回滚。
func TestResetPasswordReportsTokenCacheInvalidationFailure(t *testing.T) {
	openPasswordResetCacheTestDB(t)
	assertResetPasswordReportsTokenCacheInvalidationFailure(t)
}
