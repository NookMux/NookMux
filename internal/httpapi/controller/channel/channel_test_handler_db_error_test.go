package channelcontroller_test

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/NookMux/NookMux/internal/common"
	channelconstant "github.com/NookMux/NookMux/internal/domain/channel/constant"
	channelcontroller "github.com/NookMux/NookMux/internal/httpapi/controller/channel"
	"github.com/NookMux/NookMux/internal/httpapi/controller/testsupport"
	"github.com/NookMux/NookMux/internal/i18n"
	channelstore "github.com/NookMux/NookMux/internal/store/channel"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	userstore "github.com/NookMux/NookMux/internal/store/user"
)

// probeModel 是渠道测试用的模型，它没有配置倍率或价格。
const probeModel = "channel-test-probe"

// openChannelTestTestDB 用 SQLite 准备本文件断言用到的表。
func openChannelTestTestDB(t *testing.T) {
	t.Helper()

	testsupport.OpenTestDB(t, &userstore.User{}, &channelstore.Channel{}, &channelstore.Ability{})
}

// seedChannelUnderTest 以 map 行写入一个启用且提供 probeModel 的 OpenAI 渠道，返回渠道主键。
func seedChannelUnderTest(t *testing.T) int {
	t.Helper()

	const name = "channel-test-probe"
	if err := dbstore.DB.Model(&channelstore.Channel{}).Create(map[string]any{
		"type":         channelconstant.ChannelTypeOpenAI,
		"key":          "sk-channel-test-probe",
		"name":         name,
		"status":       common.ChannelStatusEnabled,
		"weight":       0,
		"priority":     0,
		"auto_ban":     1,
		"models":       probeModel,
		"group":        "default",
		"base_url":     "http://127.0.0.1:1",
		"created_time": common.GetTimestamp(),
	}).Error; err != nil {
		t.Fatalf("写入渠道失败: %v", err)
	}
	var ids []int
	if err := dbstore.DB.Model(&channelstore.Channel{}).Where("name = ?", name).Pluck("id", &ids).Error; err != nil || len(ids) != 1 {
		t.Fatalf("读回渠道的主键: ids = %v, err = %v, want 恰好一个", ids, err)
	}
	return ids[0]
}

// testChannelRequest 以用户 userID 的身份请求测试渠道 channelID 的 probeModel。
func testChannelRequest(channelID, userID int) testsupport.Request {
	return testsupport.Request{
		Method:  http.MethodGet,
		Pattern: "/api/channel/test/:id",
		Target:  fmt.Sprintf("/api/channel/test/%d?model=%s", channelID, probeModel),
		Values:  map[string]any{"id": userID},
	}
}

// assertTestChannelStopsOnGroupLookupFailure 读取测试用户所属分组失败时，渠道测试以该错误结束，
// 不带着错误的分组继续；故障排除后测试照常往下执行。
func assertTestChannelStopsOnGroupLookupFailure(t *testing.T) {
	t.Helper()

	testsupport.InitTranslations(t)
	userID := testsupport.SeedUser(t, "channel-test-operator", map[string]any{"group": "vip"})
	request := testChannelRequest(seedChannelUnderTest(t), userID)

	// 用户缓存与分组各读取一次 users 表，分组读取是第 2 次
	stop := testsupport.FailReads(t, testsupport.NthReadOf("users", 2))
	failed := testsupport.Call(t, channelcontroller.TestChannel, request)
	stop()
	if failed.Success || !strings.Contains(failed.Message, testsupport.FaultError.Error()) {
		t.Fatalf("读取分组失败时测试渠道: success = %v, message = %q, want 失败且提示含 %q", failed.Success, failed.Message, testsupport.FaultError.Error())
	}

	// 往下执行到定价：模型没有配置倍率或价格，测试在这里结束
	resumed := testsupport.Call(t, channelcontroller.TestChannel, request)
	want := i18n.Translate(i18n.DefaultLang, i18n.MsgRelayModelPriceNotSet, map[string]any{"Model": probeModel})
	if resumed.Success || !strings.Contains(resumed.Message, want) {
		t.Fatalf("故障排除后测试渠道: success = %v, message = %q, want 失败且提示含 %q", resumed.Success, resumed.Message, want)
	}
}

func TestTestChannelStopsOnGroupLookupFailure(t *testing.T) {
	openChannelTestTestDB(t)
	assertTestChannelStopsOnGroupLookupFailure(t)
}
