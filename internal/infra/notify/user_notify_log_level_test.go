package notify_test

import (
	"strings"
	"testing"

	"github.com/NookMux/NookMux/internal/common"
	"github.com/NookMux/NookMux/internal/domain/shared"
	"github.com/NookMux/NookMux/internal/httpapi/controller/testsupport"
	"github.com/NookMux/NookMux/internal/infra/notify"
	"github.com/NookMux/NookMux/internal/infra/redis"
	"github.com/NookMux/NookMux/internal/infra/runtime"
	userstore "github.com/NookMux/NookMux/internal/store/user"
	"github.com/alicebob/miniredis/v2"
	goredis "github.com/go-redis/redis/v8"
)

// useNotifyRedis 让通知限额检查走 Redis 模式并接入内嵌 Redis，测试结束后复原开关与客户端
// 并关闭客户端。切换与复原前都先排空后台任务，通知限额的后台写入不会遇到切换中的开关与客户端。
func useNotifyRedis(t *testing.T, server *miniredis.Miniredis) {
	t.Helper()

	runtime.WaitRelayTasks()
	previousEnabled, previousClient := redis.RedisEnabled, redis.RDB
	client := goredis.NewClient(&goredis.Options{Addr: server.Addr()})
	redis.RedisEnabled, redis.RDB = true, client
	t.Cleanup(func() {
		runtime.WaitRelayTasks()
		redis.RedisEnabled, redis.RDB = previousEnabled, previousClient
		if err := client.Close(); err != nil {
			t.Errorf("关闭内嵌 Redis 的客户端失败: %v", err)
		}
	})
}

// useNoSMTP 让测试进程处于没有配置发信账号的状态，邮件发不出去；测试结束后复原。
func useNoSMTP(t *testing.T) {
	t.Helper()

	previousServer, previousAccount, previousFrom := common.SMTPServer, common.SMTPAccount, common.SMTPFrom
	common.SMTPServer, common.SMTPAccount, common.SMTPFrom = "", "", ""
	t.Cleanup(func() {
		common.SMTPServer, common.SMTPAccount, common.SMTPFrom = previousServer, previousAccount, previousFrom
	})
}

// channelTestNotify 是用例发给用户的一条渠道测试通知。
func channelTestNotify() shared.Notify {
	return shared.NewNotify(shared.NotifyTypeChannelTest, "subject", "content", nil)
}

// 根用户的通知发送失败时，失败原因记入系统错误日志。
func TestNotifyRootUserLogsSendFailureAsError(t *testing.T) {
	testsupport.OpenTestDB(t, &userstore.User{})
	useNoSMTP(t)
	useNotifyRedis(t, miniredis.RunT(t))
	testsupport.SeedUser(t, "notify-root", map[string]any{
		"role":  common.RoleRootUser,
		"email": "notify-root@example.com",
	})
	logs := testsupport.CaptureSysError(t)

	notify.NotifyRootUser(shared.NotifyTypeChannelTest, "subject", "content")

	if want := "failed to notify root user: "; !strings.Contains(logs.String(), want) {
		t.Errorf("系统错误日志 = %q, want 含 %q", logs.String(), want)
	}
}

// 检查通知限额失败时，失败原因记入系统错误日志，并把错误返回给调用方。
func TestNotifyUserLogsLimitCheckFailureAsError(t *testing.T) {
	server := miniredis.RunT(t)
	useNotifyRedis(t, server)
	logs := testsupport.CaptureSysError(t)
	// 客户端接入之后关掉内嵌 Redis：限额检查读取计数时连接被拒。
	server.Close()

	err := notify.NotifyUser(7, "notify-user@example.com", shared.UserSetting{}, channelTestNotify())

	if err == nil {
		t.Fatalf("通知限额检查失败时 NotifyUser 返回 nil, want 返回错误")
	}
	if want := "failed to check notification limit: "; !strings.Contains(logs.String(), want) {
		t.Errorf("系统错误日志 = %q, want 含 %q", logs.String(), want)
	}
}

// 用户没有配置通知渠道时跳过发送：不报错，跳过的记录写进普通日志，不留系统错误日志。
func TestNotifyUserLogsSkippedChannelOnRegularLog(t *testing.T) {
	useNotifyRedis(t, miniredis.RunT(t))
	logs := testsupport.CaptureSysError(t)
	regular := testsupport.CaptureSysLog(t)

	err := notify.NotifyUser(7, "", shared.UserSetting{}, channelTestNotify())

	if err != nil {
		t.Fatalf("用户没有配置通知渠道时 NotifyUser 返回错误: %v", err)
	}
	if want := "user 7 has no email, skip sending email"; !strings.Contains(regular.String(), want) {
		t.Errorf("普通日志 = %q, want 含 %q", regular.String(), want)
	}
	if logs.String() != "" {
		t.Errorf("用户没有配置通知渠道时留下系统错误日志: %q", logs.String())
	}
}
