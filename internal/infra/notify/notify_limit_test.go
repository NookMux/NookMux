package notify_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/NookMux/NookMux/internal/config/system"
	"github.com/NookMux/NookMux/internal/domain/shared"
	"github.com/NookMux/NookMux/internal/httpapi/controller/testsupport"
	httpclient "github.com/NookMux/NookMux/internal/infra/httpclient"
	"github.com/NookMux/NookMux/internal/infra/notify"
	"github.com/alicebob/miniredis/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// allowLoopbackNotifyTarget 让通知发得到用例起的本地接收端：关闭出站请求的 SSRF 防护，测试结束后复原。
func allowLoopbackNotifyTarget(t *testing.T) {
	t.Helper()

	setting := system.GetFetchSetting()
	previous := *setting
	t.Cleanup(func() { *setting = previous })
	setting.EnableSSRFProtection = false
}

// setNotifyLimits 给出测试进程里的通知限额：每个用户每小时每种通知最多 count 条，测试结束后复原。
func setNotifyLimits(t *testing.T, count int) {
	t.Helper()

	previousCount, previousMinutes := shared.NotifyLimitCount, shared.NotificationLimitDurationMinute
	shared.NotifyLimitCount, shared.NotificationLimitDurationMinute = count, 60
	t.Cleanup(func() {
		shared.NotifyLimitCount, shared.NotificationLimitDurationMinute = previousCount, previousMinutes
	})
}

// notifyLimitKeys 返回用户 userID 的 notifyType 通知在本小时与下一小时的限额计数键。
func notifyLimitKeys(userID int, notifyType string) []string {
	hour := time.Now().Truncate(time.Hour)
	keys := make([]string, 0, 2)
	for _, at := range []time.Time{hour, hour.Add(time.Hour)} {
		keys = append(keys, fmt.Sprintf("notify_limit:%d:%s:%s", userID, notifyType, at.Format("2006010215")))
	}
	return keys
}

// setNotifyLimitCount 把用户 userID 的 notifyType 通知的限额计数写成 value；withTTL 为真时计数键带 10 分钟的
// 过期时间，与限额检查自己写出的计数键一致。
func setNotifyLimitCount(t *testing.T, server *miniredis.Miniredis, userID int, notifyType, value string, withTTL bool) {
	t.Helper()

	for _, key := range notifyLimitKeys(userID, notifyType) {
		require.NoError(t, server.Set(key, value), "写入通知限额计数")
		if withTTL {
			server.SetTTL(key, 10*time.Minute)
		}
	}
}

// TestNotifyUserStopsWhenLimitCountIsNotANumber Redis 里的通知限额计数不是数字时，限额检查带着原因返回错误：通知
// 不发出，错误返回给调用方，失败原因记入系统错误日志；计数键带不带过期时间都是如此。计数是数字时同一条通知照常
// 发出。
func TestNotifyUserStopsWhenLimitCountIsNotANumber(t *testing.T) {
	for _, tc := range []struct {
		name    string
		withTTL bool
	}{
		{name: "计数键带过期时间", withTTL: true},
		{name: "计数键不带过期时间", withTTL: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			httpclient.InitHttpClient()
			allowLoopbackNotifyTarget(t)
			setNotifyLimits(t, 2)
			var received atomic.Int64
			sink := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				received.Add(1)
				w.WriteHeader(http.StatusOK)
			}))
			t.Cleanup(sink.Close)
			server := miniredis.RunT(t)
			useNotifyRedis(t, server)
			setting := shared.UserSetting{NotifyType: shared.NotifyTypeWebhook, WebhookUrl: sink.URL}
			const userID = 7
			logs := testsupport.CaptureSysError(t)

			setNotifyLimitCount(t, server, userID, shared.NotifyTypeChannelTest, "not-a-number", tc.withTTL)
			err := notify.NotifyUser(userID, "", setting, channelTestNotify())

			require.Error(t, err, "计数不是数字时 NotifyUser 应返回错误")
			assert.Contains(t, err.Error(), "failed to parse notification count", "错误应说明是解析通知限额计数失败")
			assert.Contains(t, err.Error(), `strconv.Atoi: parsing "not-a-number": invalid syntax`, "错误应带着原因")
			assert.Zero(t, received.Load(), "计数不是数字时通知不应发出")
			assert.Contains(t, logs.String(), "failed to check notification limit: ", "系统错误日志应说明是检查通知限额失败")
			assert.Contains(t, logs.String(), `strconv.Atoi: parsing "not-a-number": invalid syntax`, "系统错误日志应带着原因")

			setNotifyLimitCount(t, server, userID, shared.NotifyTypeChannelTest, "1", tc.withTTL)
			logs.Reset()
			if err := notify.NotifyUser(userID, "", setting, channelTestNotify()); err != nil {
				t.Fatalf("计数是数字时 NotifyUser 返回错误: %v", err)
			}
			assert.EqualValues(t, 1, received.Load(), "计数是数字时通知应发出")
			assert.Empty(t, logs.String(), "计数是数字时不留系统错误日志")
		})
	}
}
