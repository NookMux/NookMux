package billingcontroller

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/NookMux/NookMux/internal/common"
	"github.com/NookMux/NookMux/internal/domain/channel/constant"
	"github.com/NookMux/NookMux/internal/httpapi/controller/testsupport"
	channelstore "github.com/NookMux/NookMux/internal/store/channel"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	pricingstore "github.com/NookMux/NookMux/internal/store/pricing"
	userstore "github.com/NookMux/NookMux/internal/store/user"
	vendormetastore "github.com/NookMux/NookMux/internal/store/vendor_meta"
	"github.com/NookMux/NookMux/pkg/jsonx"
)

// pricingAnonModel 是定价接口用例里渠道开放的模型，pricingAnonChannel 是开放它的渠道。
const (
	pricingAnonModel   = "galo-test"
	pricingAnonChannel = "pricing-anon-channel"
)

// openPricingAnonTestDB 用 SQLite 准备定价接口用到的表：定价重新加载读取的渠道、渠道能力、模型
// 元数据与供应商，以及已登录请求查询用户用到的用户表。
func openPricingAnonTestDB(t *testing.T) {
	t.Helper()

	testsupport.OpenTestDB(t, &channelstore.Channel{}, &channelstore.Ability{}, &vendormetastore.Model{}, &vendormetastore.Vendor{}, &userstore.User{})
}

// seedPricingAnonAbility 以 map 行写入 default 分组下启用的渠道 pricingAnonChannel、它对
// pricingAnonModel 的启用能力。
func seedPricingAnonAbility(t *testing.T) {
	t.Helper()

	if err := dbstore.DB.Model(&channelstore.Channel{}).Create(map[string]any{
		"type": constant.ChannelTypeOpenAI, "key": "sk-pricing-anon", "name": pricingAnonChannel,
		"status": common.ChannelStatusEnabled, "models": pricingAnonModel, "group": "default",
		"priority": 0, "weight": 0, "created_time": common.GetTimestamp(),
	}).Error; err != nil {
		t.Fatalf("写入渠道失败: %v", err)
	}
	var channelIDs []int
	if err := dbstore.DB.Model(&channelstore.Channel{}).Where("name = ?", pricingAnonChannel).
		Pluck("id", &channelIDs).Error; err != nil || len(channelIDs) != 1 {
		t.Fatalf("读回渠道主键: ids = %v, err = %v, want 恰好一个", channelIDs, err)
	}
	if err := dbstore.DB.Model(&channelstore.Ability{}).Create(map[string]any{
		"group": "default", "model": pricingAnonModel, "channel_id": channelIDs[0], "enabled": true,
		"priority": 0, "weight": 0,
	}).Error; err != nil {
		t.Fatalf("写入模型能力失败: %v", err)
	}
}

// getPricing 请求定价接口，logged 为 true 时带已登录的用户上下文。返回响应里的定价条目，每条
// 保留原始 JSON，用来核对 enable_groups 字段是否出现。
func getPricing(t *testing.T, logged bool) []map[string]json.RawMessage {
	t.Helper()

	request := testsupport.Request{Method: http.MethodGet, Pattern: "/api/pricing", Target: "/api/pricing"}
	if logged {
		request.Values = map[string]any{"id": 0}
	}
	got := testsupport.Call(t, GetPricing, request)
	testsupport.AssertAPISuccess(t, got)

	var items []map[string]json.RawMessage
	testsupport.DecodeData(t, got, &items)
	return items
}

// assertPricingHidesEnableGroupsFromAnonymous 定价接口对匿名请求隐去 enable_groups，对已登录的
// 请求保留：enable_groups 是内部分组分类信息，不向匿名调用者暴露。
func assertPricingHidesEnableGroupsFromAnonymous(t *testing.T) {
	t.Helper()

	seedPricingAnonAbility(t)
	if err := pricingstore.RefreshPricing(); err != nil {
		t.Fatalf("加载定价缓存出错: %v", err)
	}

	anonymous := getPricing(t, false)
	if len(anonymous) != 1 {
		t.Fatalf("匿名请求的定价条目数 = %d, want 1: %v", len(anonymous), anonymous)
	}
	// 匿名响应必须完全不包含 enable_groups 字段（而非 "enable_groups": null）
	if _, ok := anonymous[0]["enable_groups"]; ok {
		t.Fatalf("匿名请求的定价条目带有 enable_groups: %s", anonymous[0]["enable_groups"])
	}

	authed := getPricing(t, true)
	var entry struct {
		ModelName    string   `json:"model_name"`
		EnableGroups []string `json:"enable_groups"`
	}
	if len(authed) != 1 {
		t.Fatalf("已登录请求的定价条目数 = %d, want 1: %v", len(authed), authed)
	}
	if err := jsonx.Unmarshal(authed[0]["model_name"], &entry.ModelName); err != nil {
		t.Fatalf("解析已登录请求的定价条目失败: %v", err)
	}
	if err := jsonx.Unmarshal(authed[0]["enable_groups"], &entry.EnableGroups); err != nil {
		t.Fatalf("解析已登录请求的 enable_groups 失败: %v", err)
	}
	if entry.ModelName != pricingAnonModel || len(entry.EnableGroups) != 1 || entry.EnableGroups[0] != "default" {
		t.Fatalf("已登录请求的定价条目 = %+v, want 模型 %s、enable_groups 为 [default]", entry, pricingAnonModel)
	}
}

func TestGetPricingAnonymousStripsEnableGroups(t *testing.T) {
	openPricingAnonTestDB(t)
	assertPricingHidesEnableGroupsFromAnonymous(t)
}
