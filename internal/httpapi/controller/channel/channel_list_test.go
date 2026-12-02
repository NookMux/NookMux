package channelcontroller_test

import (
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/NookMux/NookMux/internal/common"
	"github.com/NookMux/NookMux/internal/domain/channel/constant"
	channelcontroller "github.com/NookMux/NookMux/internal/httpapi/controller/channel"
	"github.com/NookMux/NookMux/internal/httpapi/controller/testsupport"
	"github.com/NookMux/NookMux/internal/i18n"
	channelstore "github.com/NookMux/NookMux/internal/store/channel"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
)

// channelListData 是渠道列表接口的 data 里用例断言用到的字段。
type channelListData struct {
	Items      []channelListItem `json:"items"`
	Total      int64             `json:"total"`
	Page       int               `json:"page"`
	PageSize   int               `json:"page_size"`
	TypeCounts map[int64]int64   `json:"type_counts"`
}

// channelListItem 是渠道列表返回的条目里用例断言用到的列。
type channelListItem struct {
	Name string `json:"name"`
	Key  string `json:"key"`
}

// channelListResponse 以查询参数 query 请求渠道列表，返回原始响应。
func channelListResponse(t *testing.T, query string) testsupport.APIResponse {
	t.Helper()

	target := "/api/channel/"
	if query != "" {
		target += "?" + query
	}
	return testsupport.Call(t, channelcontroller.GetAllChannels, testsupport.Request{
		Method:  http.MethodGet,
		Pattern: "/api/channel/",
		Target:  target,
	})
}

// channelList 以查询参数 query 请求渠道列表并返回 data。
func channelList(t *testing.T, query string) channelListData {
	t.Helper()

	var data channelListData
	testsupport.DecodeData(t, channelListResponse(t, query), &data)
	return data
}

// seedChannelList 写入渠道列表用例的渠道：
//   - list-alpha：default 分组，标签 Zulu，OpenAI，启用；
//   - list-beta：vip 分组，标签 alpha，OpenAI，启用；
//   - list-gamma：default、vip 分组，无标签，Anthropic，手动停用；
//   - list-delta：default 分组，标签 Mid，Anthropic，启用；
//   - list-epsilon：vip 分组，标签 alpha，OpenAI，自动禁用。
func seedChannelList(t *testing.T) {
	t.Helper()

	for _, row := range []struct {
		name, group, tag string
		channelType      int
		status           int
	}{
		{"list-alpha", "default", "Zulu", constant.ChannelTypeOpenAI, common.ChannelStatusEnabled},
		{"list-beta", "vip", "alpha", constant.ChannelTypeOpenAI, common.ChannelStatusEnabled},
		{"list-gamma", "default,vip", "", constant.ChannelTypeAnthropic, common.ChannelStatusManuallyDisabled},
		{"list-delta", "default", "Mid", constant.ChannelTypeAnthropic, common.ChannelStatusEnabled},
		{"list-epsilon", "vip", "alpha", constant.ChannelTypeOpenAI, common.ChannelStatusAutoDisabled},
	} {
		columns := map[string]any{"group": row.group, "type": row.channelType, "status": row.status}
		if row.tag != "" {
			columns["tag"] = row.tag
		}
		seedChannel(t, row.name, "list-model", columns)
	}
}

// requireChannelList 断言一次渠道列表响应：条目的名称与总数、页码、每页条数、类型统计都等于期望；
// anyOrder 为真时只比较条目的名称集合。条目不带回密钥列。
func requireChannelList(t *testing.T, label string, got channelListData, wantNames []string, anyOrder bool, wantTotal int64, wantPage, wantPageSize int, wantCounts map[int64]int64) {
	t.Helper()

	names := make([]string, 0, len(got.Items))
	for _, item := range got.Items {
		names = append(names, item.Name)
		if item.Key != "" {
			t.Errorf("%s: 条目 %s 带回了密钥列, want 不带密钥列", label, item.Name)
		}
	}
	if anyOrder {
		slices.Sort(names)
		slices.Sort(wantNames)
	}
	if !slices.Equal(names, wantNames) {
		t.Errorf("%s: 条目 = %q, want %q", label, names, wantNames)
	}
	if got.Total != wantTotal {
		t.Errorf("%s: 总数 = %d, want %d", label, got.Total, wantTotal)
	}
	if got.Page != wantPage || got.PageSize != wantPageSize {
		t.Errorf("%s: 页码、每页条数 = %d、%d, want %d、%d", label, got.Page, got.PageSize, wantPage, wantPageSize)
	}
	if !reflect.DeepEqual(got.TypeCounts, wantCounts) {
		t.Errorf("%s: 类型统计 = %v, want %v", label, got.TypeCounts, wantCounts)
	}
}

// assertChannelListResponse 渠道列表接口按状态、分组、类型过滤并分页，响应字段不变：条目按主键倒序或按
// 名称排序、不带密钥列，类型统计按分组与状态过滤而不受类型过滤影响；标签模式按标签分页，返回该页
// 每个标签下的全部渠道，总数是不同标签的个数。
func assertChannelListResponse(t *testing.T) {
	t.Helper()

	seedChannelList(t)

	const alpha, beta, gamma, delta, epsilon = "list-alpha", "list-beta", "list-gamma", "list-delta", "list-epsilon"
	openAI, anthropic := int64(constant.ChannelTypeOpenAI), int64(constant.ChannelTypeAnthropic)
	allCounts := map[int64]int64{openAI: 3, anthropic: 2}

	t.Run("渠道分页", func(t *testing.T) {
		// 主键倒序、每页两条：epsilon、delta | gamma、beta | alpha | 空
		requireChannelList(t, "第一页", channelList(t, "id_sort=true&page_size=2"), []string{epsilon, delta}, false, 5, 1, 2, allCounts)
		requireChannelList(t, "第三页", channelList(t, "id_sort=true&page_size=2&p=3"), []string{alpha}, false, 5, 3, 2, allCounts)
		requireChannelList(t, "超出范围的页", channelList(t, "id_sort=true&page_size=2&p=4"), []string{}, false, 5, 4, 2, allCounts)
		// 名称升序
		requireChannelList(t, "按名称排序", channelList(t, "page_size=3"), []string{alpha, beta, delta}, false, 5, 1, 3, allCounts)
	})

	t.Run("渠道过滤", func(t *testing.T) {
		// status=1 只要启用的；status=0 只要未启用的（自动禁用与手动停用）
		requireChannelList(t, "启用", channelList(t, "status=1"), []string{alpha, beta, delta}, false, 3, 1, 10, map[int64]int64{openAI: 2, anthropic: 1})
		requireChannelList(t, "未启用", channelList(t, "status=0"), []string{epsilon, gamma}, false, 2, 1, 10, map[int64]int64{openAI: 1, anthropic: 1})
		requireChannelList(t, "vip 分组", channelList(t, "group=vip"), []string{beta, epsilon, gamma}, false, 3, 1, 10, map[int64]int64{openAI: 2, anthropic: 1})
		requireChannelList(t, "vip 分组里启用的", channelList(t, "group=vip&status=1"), []string{beta}, false, 1, 1, 10, map[int64]int64{openAI: 1})
		// 类型过滤只作用于条目与总数，类型统计仍是全部类型
		requireChannelList(t, "Anthropic 类型", channelList(t, "type="+strconv.Itoa(int(anthropic))), []string{delta, gamma}, false, 2, 1, 10, allCounts)
		requireChannelList(t, "vip 分组里未启用的 Anthropic", channelList(t, "group=vip&status=0&type="+strconv.Itoa(int(anthropic))), []string{gamma}, false, 1, 1, 10, map[int64]int64{openAI: 1, anthropic: 1})
		// group=all 表示不限分组
		requireChannelList(t, "group=all", channelList(t, "group=all"), []string{alpha, beta, delta, epsilon, gamma}, false, 5, 1, 10, allCounts)
	})

	t.Run("标签模式", func(t *testing.T) {
		// 标签按名称不分大小写升序：alpha、Mid、Zulu；每页一个标签，返回该标签下的全部渠道
		requireChannelList(t, "第一页", channelList(t, "tag_mode=true&page_size=1"), []string{beta, epsilon}, true, 3, 1, 1, allCounts)
		requireChannelList(t, "第二页", channelList(t, "tag_mode=true&page_size=1&p=2"), []string{delta}, false, 3, 2, 1, allCounts)
		requireChannelList(t, "第三页", channelList(t, "tag_mode=true&page_size=1&p=3"), []string{alpha}, false, 3, 3, 1, allCounts)
		requireChannelList(t, "超出范围的页", channelList(t, "tag_mode=true&page_size=1&p=4"), []string{}, false, 3, 4, 1, allCounts)
		// 未启用的渠道里只有 epsilon 带标签
		requireChannelList(t, "未启用", channelList(t, "tag_mode=true&status=0"), []string{epsilon}, false, 1, 1, 10, map[int64]int64{openAI: 1, anthropic: 1})
		requireChannelList(t, "vip 分组", channelList(t, "tag_mode=true&group=vip"), []string{beta, epsilon}, true, 1, 1, 10, map[int64]int64{openAI: 2, anthropic: 1})
		// vip 分组里带标签的渠道没有 Anthropic 类型的：条目为空，标签总数为 0
		requireChannelList(t, "vip 分组里的 Anthropic", channelList(t, "tag_mode=true&group=vip&type="+strconv.Itoa(int(anthropic))), []string{}, false, 0, 1, 10, map[int64]int64{openAI: 2, anthropic: 1})
	})

	t.Run("空列表的条目是空数组", func(t *testing.T) {
		// 没有渠道时条目与类型统计分别是空数组与空对象，不是 null
		if err := dbstore.DB.Where("1 = 1").Delete(&channelstore.Channel{}).Error; err != nil {
			t.Fatalf("清空渠道表失败: %v", err)
		}
		response := channelListResponse(t, "")
		testsupport.AssertAPISuccess(t, response)
		if !strings.Contains(response.Body, "\"items\":[]") || !strings.Contains(response.Body, "\"type_counts\":{}") {
			t.Errorf("没有渠道时的响应 = %s, want 条目为空数组、类型统计为空对象", response.Body)
		}
	})
}

// assertChannelListStopsOnReadFailure 渠道列表的某一步读取失败时，请求以这一步对应的提示结束并留下带
// 步骤名的系统错误日志，不把读不到的渠道当成没有渠道。
func assertChannelListStopsOnReadFailure(t *testing.T) {
	t.Helper()

	seedChannelList(t)

	for _, tc := range []struct {
		label, query, log, message string
		read                       int
	}{
		{"标签页", "tag_mode=true", "failed to get paginated tags: ", i18n.MsgChannelGetTagsFailed, 1},
		{"标签总数", "tag_mode=true", "failed to count tags: ", i18n.MsgChannelCountTagsFailed, 2},
		{"标签下的渠道", "tag_mode=true", "failed to get channels by tag: ", i18n.MsgChannelGetTagChannelsFailed, 3},
		{"渠道总数", "", "failed to count channels: ", i18n.MsgChannelCountFailed, 1},
		{"渠道页", "", "failed to get channels: ", i18n.MsgChannelListFailed, 2},
		{"类型统计", "", "failed to count channel types: ", i18n.MsgChannelTypeStatsFailed, 3},
	} {
		t.Run(tc.label, func(t *testing.T) {
			logs := testsupport.CaptureSysError(t)
			stop := testsupport.FailReads(t, testsupport.NthReadOf("channels", tc.read))
			got := channelListResponse(t, tc.query)
			stop()

			testsupport.AssertAPIFailure(t, got, tc.message)
			if want := tc.log + testsupport.FaultError.Error(); !strings.Contains(logs.String(), want) {
				t.Errorf("读取失败时的系统日志 = %q, want 含 %q", logs.String(), want)
			}
		})
	}
}

func TestChannelListResponse(t *testing.T) {
	openChannelStoreErrorTestDB(t)
	assertChannelListResponse(t)
}

func TestChannelListStopsOnReadFailure(t *testing.T) {
	openChannelStoreErrorTestDB(t)
	assertChannelListStopsOnReadFailure(t)
}
