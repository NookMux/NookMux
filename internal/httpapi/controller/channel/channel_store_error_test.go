package channelcontroller_test

import (
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/NookMux/NookMux/internal/common"
	"github.com/NookMux/NookMux/internal/domain/channel/constant"
	channelcontroller "github.com/NookMux/NookMux/internal/httpapi/controller/channel"
	"github.com/NookMux/NookMux/internal/httpapi/controller/testsupport"
	"github.com/NookMux/NookMux/internal/i18n"
	auditstore "github.com/NookMux/NookMux/internal/store/audit"
	"github.com/NookMux/NookMux/internal/store/channel"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	userstore "github.com/NookMux/NookMux/internal/store/user"
	vendormetastore "github.com/NookMux/NookMux/internal/store/vendor_meta"
	"gorm.io/gorm"
)

// openChannelStoreErrorTestDB 用 SQLite 准备本文件断言用到的表。
func openChannelStoreErrorTestDB(t *testing.T) {
	t.Helper()

	testsupport.OpenTestDB(t, &userstore.User{}, &channelstore.Channel{}, &channelstore.Ability{},
		&vendormetastore.Model{}, &auditstore.AuditLog{})
}

// useChannelMemoryCache 打开内存渠道缓存，测试结束后复原开关。
func useChannelMemoryCache(t *testing.T) {
	t.Helper()

	previous := common.MemoryCacheEnabled
	common.MemoryCacheEnabled = true
	t.Cleanup(func() { common.MemoryCacheEnabled = previous })
}

// seedChannel 以 map 行写入一个启用渠道，columns 覆盖或补充同名列，返回渠道主键。
func seedChannel(t *testing.T, name, model string, columns map[string]any) int {
	t.Helper()

	row := map[string]any{
		"type":         constant.ChannelTypeOpenAI,
		"key":          "sk-" + name,
		"name":         name,
		"status":       common.ChannelStatusEnabled,
		"models":       model,
		"group":        "default",
		"base_url":     "http://127.0.0.1:1",
		"created_time": common.GetTimestamp(),
	}
	for column, value := range columns {
		row[column] = value
	}
	if err := dbstore.DB.Model(&channelstore.Channel{}).Create(row).Error; err != nil {
		t.Fatalf("写入渠道 %s 失败: %v", name, err)
	}
	var ids []int
	if err := dbstore.DB.Model(&channelstore.Channel{}).Where("name = ?", name).Pluck("id", &ids).Error; err != nil || len(ids) != 1 {
		t.Fatalf("读回渠道 %s 的主键: ids = %v, err = %v, want 恰好一个", name, ids, err)
	}
	return ids[0]
}

// seedEnabledChannelAbility 以 map 行写入一个启用渠道及它在 default 分组下对 model 的启用
// 能力，返回渠道主键。
func seedEnabledChannelAbility(t *testing.T, name, model string) int {
	t.Helper()

	channelID := seedChannel(t, name, model, nil)
	if err := dbstore.DB.Model(&channelstore.Ability{}).Create(map[string]any{
		"group":      "default",
		"model":      model,
		"channel_id": channelID,
		"enabled":    true,
		"priority":   0,
		"weight":     0,
	}).Error; err != nil {
		t.Fatalf("写入渠道 %s 对模型 %s 的能力失败: %v", name, model, err)
	}
	return channelID
}

// missingModelsRequest 请求缺失模型清单。
func missingModelsRequest() testsupport.Request {
	return testsupport.Request{Method: http.MethodGet, Pattern: "/api/models/missing", Target: "/api/models/missing"}
}

// missingModelsOf 请求缺失模型清单并返回 data。
func missingModelsOf(t *testing.T) []string {
	t.Helper()

	var missing []string
	testsupport.DecodeData(t, testsupport.Call(t, channelcontroller.GetMissingModels, missingModelsRequest()), &missing)
	return missing
}

// assertMissingModelsListEnabledModelsWithoutMetadata 缺失模型清单是启用能力引用、而模型元数据
// 里没有记录的模型。
func assertMissingModelsListEnabledModelsWithoutMetadata(t *testing.T) {
	t.Helper()

	seedEnabledChannelAbility(t, "missing-known", "missing-known-model")
	seedEnabledChannelAbility(t, "missing-unknown", "missing-unknown-model")
	now := common.GetTimestamp()
	if err := dbstore.DB.Model(&vendormetastore.Model{}).Create(map[string]any{
		"model_name":    "missing-known-model",
		"status":        1,
		"sync_official": 1,
		"name_rule":     vendormetastore.NameRuleExact,
		"created_time":  now,
		"updated_time":  now,
	}).Error; err != nil {
		t.Fatalf("写入模型元数据失败: %v", err)
	}

	if got := missingModelsOf(t); !slices.Equal(got, []string{"missing-unknown-model"}) {
		t.Fatalf("缺失模型清单 = %q, want %q", got, []string{"missing-unknown-model"})
	}
}

// assertMissingModelsRequestStopsOnReadFailure 读取渠道能力失败时，缺失模型清单接口以数据库
// 错误结束并记系统日志，不以空清单返回成功。
func assertMissingModelsRequestStopsOnReadFailure(t *testing.T) {
	t.Helper()

	logs := testsupport.CaptureSysError(t)
	stop := testsupport.FailReads(t, testsupport.TableOf("abilities"))
	got := testsupport.Call(t, channelcontroller.GetMissingModels, missingModelsRequest())
	stop()

	testsupport.AssertAPIFailure(t, got, i18n.MsgDatabaseError)
	if !strings.Contains(logs.String(), testsupport.FaultError.Error()) {
		t.Errorf("读取失败时的系统日志 = %q, want 含 %q", logs.String(), testsupport.FaultError.Error())
	}
}

// assertChannelDeletionSucceedsWhenCacheRefreshFails 删除渠道已写入数据库时，随后的渠道缓存
// 刷新失败只记系统日志：请求照常成功，渠道及其能力确已删除。
func assertChannelDeletionSucceedsWhenCacheRefreshFails(t *testing.T) {
	t.Helper()

	useChannelMemoryCache(t)
	channelID := seedEnabledChannelAbility(t, "cache-refresh", "cache-refresh-model")
	logs := testsupport.CaptureSysError(t)

	stop := testsupport.FailReads(t, testsupport.TableOf("channels"))
	got := testsupport.Call(t, channelcontroller.DeleteChannel, testsupport.Request{
		Method:  http.MethodDelete,
		Pattern: "/api/channel/:id",
		Target:  fmt.Sprintf("/api/channel/%d", channelID),
	})
	stop()

	testsupport.AssertAPISuccess(t, got)
	for _, table := range []struct {
		name      string
		condition string
	}{
		{"channels", "id = ?"},
		{"abilities", "channel_id = ?"},
	} {
		var count int64
		if err := dbstore.DB.Table(table.name).Where(table.condition, channelID).Count(&count).Error; err != nil {
			t.Fatalf("统计 %s 里渠道 %d 的行数失败: %v", table.name, channelID, err)
		}
		if count != 0 {
			t.Errorf("%s 里渠道 %d 仍剩 %d 行", table.name, channelID, count)
		}
	}
	if !strings.Contains(logs.String(), testsupport.FaultError.Error()) {
		t.Errorf("缓存刷新失败时的系统日志 = %q, want 含 %q", logs.String(), testsupport.FaultError.Error())
	}
}

// directReadOf 返回直接查询 table 的语句的判定。标签查询把渠道表放进子查询，GORM 让子查询以
// DryRun 走同一套查询回调来生成 SQL，那一次不算读取渠道。
func directReadOf(table string) testsupport.StatementMatcher {
	return func(tx *gorm.DB) bool {
		return !tx.DryRun && tx.Statement.Table == table
	}
}

// channelSearchTagModeRequest 请求标签聚合形式的渠道搜索。
func channelSearchTagModeRequest() testsupport.Request {
	return testsupport.Request{
		Method:  http.MethodGet,
		Pattern: "/api/channel/search",
		Target:  "/api/channel/search?tag_mode=true",
	}
}

// searchChannelsTagMode 请求标签聚合形式的渠道搜索并返回 data。
func searchChannelsTagMode(t *testing.T) searchChannelsData {
	t.Helper()

	var data searchChannelsData
	testsupport.DecodeData(t, testsupport.Call(t, channelcontroller.SearchChannels, channelSearchTagModeRequest()), &data)
	return data
}

// searchChannelItem 是渠道搜索返回的条目里用例断言用到的列。
type searchChannelItem struct {
	Name string `json:"name"`
}

// searchChannelsData 是渠道搜索接口的 data。
type searchChannelsData struct {
	Items      []searchChannelItem `json:"items"`
	Total      int64               `json:"total"`
	TypeCounts map[int64]int64     `json:"type_counts"`
}

// assertChannelSearchTagModeStopsOnTagReadFailure 标签聚合形式的渠道搜索：按标签读取渠道正常时，
// 返回各标签下的渠道并统计类型，不带标签的渠道不在结果里；按标签读取渠道失败时，请求以获取
// 渠道列表失败结束并留下带原因的系统错误日志，不把读不到的渠道当成没有渠道。
func assertChannelSearchTagModeStopsOnTagReadFailure(t *testing.T) {
	t.Helper()

	const model = "tag-search-model"
	seedChannel(t, "tag-search-alpha-1", model, map[string]any{"tag": "tag-search-alpha"})
	seedChannel(t, "tag-search-alpha-2", model, map[string]any{"tag": "tag-search-alpha"})
	seedChannel(t, "tag-search-beta", model, map[string]any{"tag": "tag-search-beta"})
	seedChannel(t, "tag-search-untagged", model, nil)

	control := searchChannelsTagMode(t)
	controlNames := make([]string, 0, len(control.Items))
	for _, item := range control.Items {
		controlNames = append(controlNames, item.Name)
	}
	slices.Sort(controlNames)
	wantNames := []string{"tag-search-alpha-1", "tag-search-alpha-2", "tag-search-beta"}
	if !slices.Equal(controlNames, wantNames) || control.Total != int64(len(wantNames)) {
		t.Errorf("读取正常时标签聚合的条目 = %q、总数 = %d, want %q、%d", controlNames, control.Total, wantNames, len(wantNames))
	}
	if want := map[int64]int64{constant.ChannelTypeOpenAI: int64(len(wantNames))}; !reflect.DeepEqual(control.TypeCounts, want) {
		t.Errorf("读取正常时标签聚合的类型统计 = %v, want %v", control.TypeCounts, want)
	}

	logs := testsupport.CaptureSysError(t)
	stop := testsupport.FailReads(t, directReadOf("channels"))
	got := testsupport.Call(t, channelcontroller.SearchChannels, channelSearchTagModeRequest())
	stop()

	testsupport.AssertAPIFailure(t, got, i18n.MsgChannelListFailed)
	if want := "failed to get channels by tag: " + testsupport.FaultError.Error(); !strings.Contains(logs.String(), want) {
		t.Errorf("按标签读取渠道失败时的系统日志 = %q, want 含 %q", logs.String(), want)
	}
}

func TestMissingModelsRequestStopsOnReadFailure(t *testing.T) {
	openChannelStoreErrorTestDB(t)
	assertMissingModelsRequestStopsOnReadFailure(t)
}

func TestChannelSearchTagModeStopsOnTagReadFailure(t *testing.T) {
	openChannelStoreErrorTestDB(t)
	assertChannelSearchTagModeStopsOnTagReadFailure(t)
}

func TestChannelDeletionSucceedsWhenCacheRefreshFails(t *testing.T) {
	openChannelStoreErrorTestDB(t)
	assertChannelDeletionSucceedsWhenCacheRefreshFails(t)
}
