package channelcontroller

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/NookMux/NookMux/internal/common"
	"github.com/NookMux/NookMux/internal/domain/channel/constant"
	"github.com/NookMux/NookMux/internal/httpapi/controller/testsupport"
	"github.com/NookMux/NookMux/internal/infra/runtime"
	"github.com/NookMux/NookMux/internal/store/channel"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	userstore "github.com/NookMux/NookMux/internal/store/user"
)

// TestTestAllChannelsRunsAgainAfterChannelReadFailure 读取渠道列表让一次全量渠道测试没能开始时，
// 全量测试可以再次发起，不会一直报「已在运行」。
func TestTestAllChannelsRunsAgainAfterChannelReadFailure(t *testing.T) {
	testsupport.OpenTestDB(t, &userstore.User{}, &channelstore.Channel{}, &channelstore.Ability{})
	testsupport.SeedUser(t, "channel-test-root", map[string]any{"role": common.RoleRootUser})

	stop := testsupport.FailReads(t, testsupport.TableOf("channels"))
	err := testAllChannels(nil, false)
	stop()
	if !errors.Is(err, testsupport.FaultError) {
		t.Fatalf("读取渠道列表失败时发起全量测试: err = %v, want %v", err, testsupport.FaultError)
	}

	if err := testAllChannels(nil, false); err != nil {
		t.Fatalf("读取失败后再次发起全量渠道测试: %v, want 无错误", err)
	}
	runtime.WaitRelayTasks()
	testAllChannelsLock.Lock()
	running := testAllChannelsRunning
	testAllChannelsLock.Unlock()
	if running {
		t.Error("全量渠道测试结束之后运行标志仍为 true")
	}
}

// TestUpdateAllChannelsBalanceLogsFailedChannel 单个渠道的余额查询失败不中断其余渠道，
// 失败的渠道与原因记入系统日志。
func TestUpdateAllChannelsBalanceLogsFailedChannel(t *testing.T) {
	testsupport.OpenTestDB(t, &channelstore.Channel{}, &channelstore.Ability{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "upstream unavailable", http.StatusInternalServerError)
	}))
	t.Cleanup(upstream.Close)

	channelID := seedBalanceChannel(t, "balance-failing", upstream.URL, common.ChannelStatusEnabled)
	seedBalanceChannel(t, "balance-disabled", upstream.URL, common.ChannelStatusManuallyDisabled)
	logs := testsupport.CaptureSysError(t)

	if err := updateAllChannelsBalance(); err != nil {
		t.Fatalf("updateAllChannelsBalance 失败: %v", err)
	}
	if !strings.Contains(logs.String(), fmt.Sprintf("channel #%d", channelID)) || !strings.Contains(logs.String(), "status code: 500") {
		t.Errorf("余额查询失败时的系统日志 = %q, want 含渠道 #%d 与上游状态码", logs.String(), channelID)
	}
}

// seedBalanceChannel 以 map 行写入一个 OpenAI 渠道，上游地址为 baseURL，返回渠道主键。
func seedBalanceChannel(t *testing.T, name, baseURL string, status int) int {
	t.Helper()

	if err := dbstore.DB.Model(&channelstore.Channel{}).Create(map[string]any{
		"type":         constant.ChannelTypeOpenAI,
		"key":          "sk-" + name,
		"name":         name,
		"status":       status,
		"models":       "gpt-4o-mini",
		"group":        "default",
		"base_url":     baseURL,
		"created_time": common.GetTimestamp(),
	}).Error; err != nil {
		t.Fatalf("写入渠道 %s 失败: %v", name, err)
	}
	var ids []int
	if err := dbstore.DB.Model(&channelstore.Channel{}).Where("name = ?", name).Pluck("id", &ids).Error; err != nil || len(ids) != 1 {
		t.Fatalf("读回渠道 %s 的主键: ids = %v, err = %v, want 恰好一个", name, ids, err)
	}
	return ids[0]
}
