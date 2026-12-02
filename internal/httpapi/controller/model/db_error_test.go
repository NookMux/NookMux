package modelcontroller_test

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/NookMux/NookMux/internal/common"
	"github.com/NookMux/NookMux/internal/domain/channel/constant"
	modelcontroller "github.com/NookMux/NookMux/internal/httpapi/controller/model"
	"github.com/NookMux/NookMux/internal/httpapi/controller/testsupport"
	"github.com/NookMux/NookMux/internal/i18n"
	auditstore "github.com/NookMux/NookMux/internal/store/audit"
	channelstore "github.com/NookMux/NookMux/internal/store/channel"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	vendormetastore "github.com/NookMux/NookMux/internal/store/vendor_meta"
	"github.com/NookMux/NookMux/pkg/jsonx"
	"gorm.io/gorm"
)

// openModelDBErrorTestDB 用 SQLite 准备本文件断言用到的表。
func openModelDBErrorTestDB(t *testing.T) {
	t.Helper()

	testsupport.OpenTestDB(t, &vendormetastore.Model{}, &vendormetastore.Vendor{},
		&channelstore.Channel{}, &channelstore.Ability{}, &auditstore.AuditLog{})
}

// seedModel 以 map 行写入一个启用的官方同步模型，overrides 覆盖同名列，返回主键。
func seedModel(t *testing.T, modelName string, overrides map[string]any) int {
	t.Helper()

	now := common.GetTimestamp()
	row := map[string]any{
		"model_name":    modelName,
		"status":        1,
		"sync_official": 1,
		"name_rule":     vendormetastore.NameRuleExact,
		"created_time":  now,
		"updated_time":  now,
	}
	for column, value := range overrides {
		row[column] = value
	}
	if err := dbstore.DB.Model(&vendormetastore.Model{}).Create(row).Error; err != nil {
		t.Fatalf("写入模型 %s 失败: %v", modelName, err)
	}

	var ids []int
	if err := dbstore.DB.Model(&vendormetastore.Model{}).Where("model_name = ?", modelName).Pluck("id", &ids).Error; err != nil {
		t.Fatalf("读回模型 %s 的主键失败: %v", modelName, err)
	}
	if len(ids) != 1 {
		t.Fatalf("模型 %s 的主键 = %v, want 恰好一个", modelName, ids)
	}
	return ids[0]
}

// loadModel 读回名为 modelName 的未软删除模型，模型不存在时 found 为 false。
func loadModel(t *testing.T, modelName string) (vendormetastore.Model, bool) {
	t.Helper()

	var models []vendormetastore.Model
	if err := dbstore.DB.Where("model_name = ?", modelName).Find(&models).Error; err != nil {
		t.Fatalf("读回模型 %s 失败: %v", modelName, err)
	}
	if len(models) == 0 {
		return vendormetastore.Model{}, false
	}
	return models[0], true
}

// seedChannel 写入一个启用渠道及它对 models 的启用能力；这些模型因此算已配置。
func seedChannel(t *testing.T, name string, models ...string) {
	t.Helper()

	now := common.GetTimestamp()
	channelRow := map[string]any{
		"type":         constant.ChannelTypeOpenAI,
		"key":          "sk-test-" + name,
		"name":         name,
		"status":       common.ChannelStatusEnabled,
		"models":       strings.Join(models, ","),
		"group":        "default",
		"created_time": now,
	}
	if err := dbstore.DB.Model(&channelstore.Channel{}).Create(channelRow).Error; err != nil {
		t.Fatalf("写入渠道 %s 失败: %v", name, err)
	}

	var ids []int
	if err := dbstore.DB.Model(&channelstore.Channel{}).Where("name = ?", name).Pluck("id", &ids).Error; err != nil {
		t.Fatalf("读回渠道 %s 的主键失败: %v", name, err)
	}
	if len(ids) != 1 {
		t.Fatalf("渠道 %s 的主键 = %v, want 恰好一个", name, ids)
	}
	for _, modelName := range models {
		abilityRow := map[string]any{
			"group":      "default",
			"model":      modelName,
			"channel_id": ids[0],
			"enabled":    true,
			"priority":   0,
			"weight":     0,
		}
		if err := dbstore.DB.Model(&channelstore.Ability{}).Create(abilityRow).Error; err != nil {
			t.Fatalf("写入渠道 %s 对模型 %s 的能力失败: %v", name, modelName, err)
		}
	}
}

// sorted 返回 items 排序后的副本，供顺序不作保证的列表比较。
func sorted(items []string) []string {
	out := slices.Clone(items)
	slices.Sort(out)
	return out
}

// modelListData 是模型列表接口 data 里与读取有关的字段。
type modelListData struct {
	Items        []vendormetastore.Model `json:"items"`
	Total        int                     `json:"total"`
	VendorCounts map[string]int64        `json:"vendor_counts"`
}

// assertModelMetaStopsOnReadFailure 模型列表、搜索与详情在填充绑定渠道、统计总数、
// 统计供应商计数任何一步读取失败时都返回数据库错误，不以残缺数据返回成功。
func assertModelMetaStopsOnReadFailure(t *testing.T) {
	t.Helper()

	vendorID := testsupport.SeedVendor(t, "meta-vendor")
	exactID := seedModel(t, "meta-exact", map[string]any{"vendor_id": vendorID})
	seedModel(t, "meta-prefix", map[string]any{"vendor_id": vendorID, "name_rule": vendormetastore.NameRulePrefix})
	seedChannel(t, "meta-channel", "meta-exact")
	list := testsupport.Request{Method: http.MethodGet, Target: "/api/models/"}
	search := testsupport.Request{Method: http.MethodGet, Target: "/api/models/search?keyword=meta-exact"}
	detail := testsupport.Request{
		Method:  http.MethodGet,
		Pattern: "/api/models/:id",
		Target:  "/api/models/" + strconv.Itoa(exactID),
	}

	// 对照：列表带总数、供应商计数与精确模型的绑定渠道。
	healthy := testsupport.Call(t, modelcontroller.GetAllModelsMeta, list)
	testsupport.AssertAPISuccess(t, healthy)
	var data modelListData
	testsupport.DecodeData(t, healthy, &data)
	if data.Total != 2 || len(data.Items) != 2 {
		t.Errorf("列表 total = %d、条数 = %d, want 2、2", data.Total, len(data.Items))
	}
	if len(data.VendorCounts) != 1 || data.VendorCounts[strconv.Itoa(vendorID)] != 2 {
		t.Errorf("vendor_counts = %v, want 供应商 %d 计 2 个模型", data.VendorCounts, vendorID)
	}
	for _, item := range data.Items {
		if item.ModelName == "meta-exact" && len(item.BoundChannels) != 1 {
			t.Errorf("meta-exact 的绑定渠道 = %v, want 1 个", item.BoundChannels)
		}
	}
	testsupport.AssertAPISuccess(t, testsupport.Call(t, modelcontroller.SearchModelsMeta, search))
	testsupport.AssertAPISuccess(t, testsupport.Call(t, modelcontroller.GetModelMeta, detail))

	// 总数是对 models 表的 count(*) 读取。
	stop := testsupport.FailReads(t, testsupport.CountOf("models"))
	testsupport.AssertAPIFailure(t, testsupport.Call(t, modelcontroller.GetAllModelsMeta, list), i18n.MsgDatabaseError)
	stop()

	// 总数之后对 models 表的读取是供应商计数（Scan）。
	stop = testsupport.FailReads(t, testsupport.ReadsFrom("models", 3))
	testsupport.AssertAPIFailure(t, testsupport.Call(t, modelcontroller.GetAllModelsMeta, list), i18n.MsgDatabaseError)
	stop()

	// 绑定渠道是对 channels 表的读取，列表、搜索、详情共用同一填充逻辑。
	stop = testsupport.FailReads(t, testsupport.TableOf("channels"))
	testsupport.AssertAPIFailure(t, testsupport.Call(t, modelcontroller.GetAllModelsMeta, list), i18n.MsgDatabaseError)
	testsupport.AssertAPIFailure(t, testsupport.Call(t, modelcontroller.SearchModelsMeta, search), i18n.MsgDatabaseError)
	testsupport.AssertAPIFailure(t, testsupport.Call(t, modelcontroller.GetModelMeta, detail), i18n.MsgDatabaseError)
	stop()
}

// upstreamModel 是上游模型清单里的一条。
func upstreamModel(modelName, icon, tags, vendorName string) map[string]any {
	return map[string]any{
		"model_name":  modelName,
		"icon":        icon,
		"tags":        tags,
		"vendor_name": vendorName,
		"status":      1,
		"name_rule":   vendormetastore.NameRuleExact,
	}
}

// stubUpstream 用本地服务顶替上游清单：默认 locale 的模型与供应商地址分别返回 models、vendors。
func stubUpstream(t *testing.T, models, vendors []map[string]any) {
	t.Helper()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var items []map[string]any
		switch r.URL.Path {
		case "/api/newapi/models.json":
			items = models
		case "/api/newapi/vendors.json":
			items = vendors
		default:
			http.NotFound(w, r)
			return
		}
		body, err := jsonx.Marshal(map[string]any{"success": true, "data": items})
		if err != nil {
			t.Errorf("编码上游清单失败: %v", err)
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(body)
	}))
	t.Cleanup(server.Close)
	t.Setenv("SYNC_UPSTREAM_BASE", server.URL)
}

// upstreamVendorByName 是名称为 name 的上游供应商清单。
func upstreamVendors(name string) []map[string]any {
	return []map[string]any{{"name": name, "status": 1}}
}

// syncModels 请求同步上游，overwrite 是 overwrite 数组的内容。
func syncModels(t *testing.T, overwrite string) testsupport.APIResponse {
	t.Helper()

	return testsupport.Call(t, modelcontroller.SyncUpstreamModels, testsupport.Request{
		Method: http.MethodPost,
		Target: "/api/models/sync_upstream",
		Body:   `{"overwrite":[` + overwrite + `]}`,
	})
}

// overwriteOf 请求把 modelNames 的 fields 字段覆盖为上游值。
func overwriteOf(fields string, modelNames ...string) string {
	items := make([]string, 0, len(modelNames))
	for _, modelName := range modelNames {
		items = append(items, fmt.Sprintf(`{"model_name":%q,"fields":[%s]}`, modelName, fields))
	}
	return strings.Join(items, ",")
}

// syncFailure 是同步接口 data.failed 里的一条：没能处理的模型与失败原因。
type syncFailure struct {
	ModelName string `json:"model_name"`
	Reason    string `json:"reason"`
}

// syncResult 是同步接口 data 里与处理结果有关的字段。
type syncResult struct {
	CreatedModels  int           `json:"created_models"`
	CreatedVendors int           `json:"created_vendors"`
	UpdatedModels  int           `json:"updated_models"`
	SkippedModels  []string      `json:"skipped_models"`
	CreatedList    []string      `json:"created_list"`
	UpdatedList    []string      `json:"updated_list"`
	Failed         []syncFailure `json:"failed"`
}

// assertSyncList 断言顺序不作保证的列表 got 的内容恰为 want。
func assertSyncList(t *testing.T, name string, got, want []string) {
	t.Helper()

	if !slices.Equal(sorted(got), sorted(want)) {
		t.Errorf("%s = %v, want %v", name, got, sorted(want))
	}
}

// assertSyncResult 断言同步接口以成功返回且没有失败的模型：创建、更新、跳过的模型分别恰为三个 want。
func assertSyncResult(t *testing.T, got testsupport.APIResponse, wantCreated, wantUpdated, wantSkipped []string) {
	t.Helper()

	testsupport.AssertAPISuccess(t, got)
	var result syncResult
	testsupport.DecodeData(t, got, &result)
	assertSyncList(t, "created_list", result.CreatedList, wantCreated)
	if result.CreatedModels != len(wantCreated) {
		t.Errorf("created_models = %d, want %d", result.CreatedModels, len(wantCreated))
	}
	assertSyncList(t, "updated_list", result.UpdatedList, wantUpdated)
	if result.UpdatedModels != len(wantUpdated) {
		t.Errorf("updated_models = %d, want %d", result.UpdatedModels, len(wantUpdated))
	}
	assertSyncList(t, "skipped_models", result.SkippedModels, wantSkipped)
	assertSyncList(t, "failed", syncFailureNames(result.Failed), nil)
}

// assertSyncFailure 断言同步接口以失败回应：message 是部分失败提示；创建、更新、跳过的模型分别恰为
// 前三个 want，failed 里恰有 wantFailed 的模型且原因带着注入的错误。
func assertSyncFailure(t *testing.T, got testsupport.APIResponse, wantCreated, wantUpdated, wantSkipped, wantFailed []string) {
	t.Helper()

	testsupport.AssertAPIFailure(t, got, i18n.MsgModelSyncPartialFailure)
	var result syncResult
	testsupport.DecodeData(t, got, &result)
	assertSyncList(t, "created_list", result.CreatedList, wantCreated)
	assertSyncList(t, "updated_list", result.UpdatedList, wantUpdated)
	assertSyncList(t, "skipped_models", result.SkippedModels, wantSkipped)
	for _, failure := range result.Failed {
		if !strings.Contains(failure.Reason, testsupport.FaultError.Error()) {
			t.Errorf("模型 %s 的失败原因 = %q, want 含 %q", failure.ModelName, failure.Reason, testsupport.FaultError.Error())
		}
	}
	assertSyncList(t, "failed", syncFailureNames(result.Failed), wantFailed)
}

// syncFailureNames 返回失败列表里的模型名。
func syncFailureNames(failures []syncFailure) []string {
	names := make([]string, 0, len(failures))
	for _, failure := range failures {
		names = append(names, failure.ModelName)
	}
	return names
}

// assertSysErrorMentions 断言 SysError 的输出里出现了 want 的每一段文字。
func assertSysErrorMentions(t *testing.T, logs *bytes.Buffer, want ...string) {
	t.Helper()

	for _, text := range want {
		if !strings.Contains(logs.String(), text) {
			t.Errorf("SysError 未记录 %q，输出：%.300s", text, logs.String())
		}
	}
}

// assertSyncOverwriteFailureIsReported 覆盖更新在某一步因数据库错误失败时，同步以失败回应：
// 该模型带着原因计入 failed、本地字段保持原值，并留下错误详情。
func assertSyncOverwriteFailureIsReported(t *testing.T) {
	t.Helper()

	vendorID := testsupport.SeedVendor(t, "sync-vendor")
	seedModel(t, "sync-model", map[string]any{"vendor_id": vendorID, "icon": "local-icon", "tags": "local-tags"})
	stubUpstream(t, []map[string]any{upstreamModel("sync-model", "up-icon", "up-tags", "sync-vendor")}, upstreamVendors("sync-vendor"))

	// 对照：读取与写入正常时，所选字段按上游覆盖。
	assertSyncResult(t, syncModels(t, overwriteOf(`"icon"`, "sync-model")), nil, []string{"sync-model"}, nil)
	if model, found := loadModel(t, "sync-model"); !found || model.Icon != "up-icon" {
		t.Errorf("对照同步后图标未按上游覆盖（模型存在 %v）", found)
	}

	logs := testsupport.CaptureSysError(t)

	// 覆盖写入失败。
	stop := testsupport.FailUpdates(t, testsupport.TableOf("models"))
	assertSyncFailure(t, syncModels(t, overwriteOf(`"tags"`, "sync-model")), nil, nil, nil, []string{"sync-model"})
	stop()
	if model, found := loadModel(t, "sync-model"); !found || model.Tags != "local-tags" {
		t.Errorf("写入失败后标签被改写（模型存在 %v）", found)
	}
	assertSysErrorMentions(t, logs, "sync-model", testsupport.FaultError.Error())

	// 供应商查询失败：vendor 不被置空。
	stop = testsupport.FailReads(t, testsupport.NthReadOf("vendors", 1))
	assertSyncFailure(t, syncModels(t, overwriteOf(`"vendor"`, "sync-model")), nil, nil, nil, []string{"sync-model"})
	stop()
	if model, found := loadModel(t, "sync-model"); !found || model.VendorID != vendorID {
		t.Errorf("供应商查询失败后模型的供应商 = %d, want %d（模型存在 %v）", model.VendorID, vendorID, found)
	}

	// 本地模型查询失败。
	stop = testsupport.FailReads(t, testsupport.NthReadOf("models", 1))
	assertSyncFailure(t, syncModels(t, overwriteOf(`"tags"`, "sync-model")), nil, nil, nil, []string{"sync-model"})
	stop()
}

// updateOfModel 返回把名为 modelName 的模型整行写回的更新语句的判定。
func updateOfModel(modelName string) testsupport.StatementMatcher {
	return func(tx *gorm.DB) bool {
		model, ok := tx.Statement.Dest.(*vendormetastore.Model)
		return ok && model.ModelName == modelName
	}
}

// assertSyncOverwritePartialFailureIsReported 一批覆盖更新里只有部分模型失败时，成功的
// 计入更新列表，失败的带着原因计入 failed 并留下错误详情，同步以失败回应，失败模型的字段保持原值。
func assertSyncOverwritePartialFailureIsReported(t *testing.T) {
	t.Helper()

	vendorID := testsupport.SeedVendor(t, "sync-vendor")
	seedModel(t, "sync-good", map[string]any{"vendor_id": vendorID, "icon": "good-local"})
	seedModel(t, "sync-bad", map[string]any{"vendor_id": vendorID, "icon": "bad-local"})
	stubUpstream(t, []map[string]any{
		upstreamModel("sync-good", "good-up", "tags", "sync-vendor"),
		upstreamModel("sync-bad", "bad-up", "tags", "sync-vendor"),
	}, upstreamVendors("sync-vendor"))
	logs := testsupport.CaptureSysError(t)

	stop := testsupport.FailUpdates(t, updateOfModel("sync-bad"))
	assertSyncFailure(t, syncModels(t, overwriteOf(`"icon"`, "sync-good", "sync-bad")), nil, []string{"sync-good"}, nil, []string{"sync-bad"})
	stop()
	if model, found := loadModel(t, "sync-good"); !found || model.Icon != "good-up" {
		t.Errorf("写入成功的模型图标 = %q, want good-up（模型存在 %v）", model.Icon, found)
	}
	if model, found := loadModel(t, "sync-bad"); !found || model.Icon != "bad-local" {
		t.Errorf("写入失败的模型图标 = %q, want bad-local（模型存在 %v）", model.Icon, found)
	}
	assertSysErrorMentions(t, logs, "sync-bad", testsupport.FaultError.Error())
	if strings.Contains(logs.String(), "sync-good") {
		t.Errorf("写入成功的模型不应出现在错误记录里，输出：%.300s", logs.String())
	}
}

// assertSyncCreateStopsOnVendorLookupFailure 创建缺失模型时供应商查询失败：模型带着原因计入
// failed、不落库，同步以失败回应并留下错误详情；故障排除后照常创建。
func assertSyncCreateStopsOnVendorLookupFailure(t *testing.T) {
	t.Helper()

	testsupport.SeedVendor(t, "sync-vendor")
	seedChannel(t, "sync-channel", "create-a", "create-b")
	stubUpstream(t, []map[string]any{
		upstreamModel("create-a", "a-icon", "a-tags", "sync-vendor"),
		upstreamModel("create-b", "b-icon", "b-tags", "sync-vendor"),
	}, upstreamVendors("sync-vendor"))
	logs := testsupport.CaptureSysError(t)

	stop := testsupport.FailReads(t, testsupport.TableOf("vendors"))
	assertSyncFailure(t, syncModels(t, ""), nil, nil, nil, []string{"create-a", "create-b"})
	stop()
	for _, modelName := range []string{"create-a", "create-b"} {
		if _, found := loadModel(t, modelName); found {
			t.Errorf("供应商查询失败后模型 %s 仍被创建", modelName)
		}
	}
	assertSysErrorMentions(t, logs, "create-a", "create-b", testsupport.FaultError.Error())

	assertSyncResult(t, syncModels(t, ""), []string{"create-a", "create-b"}, nil, nil)
}

// assertSyncCreateStopsOnExistingLookupFailure 创建缺失模型前读取本地同名模型失败：
// 模型带着原因计入 failed，同步以失败回应并留下错误详情；故障排除后照常创建。
func assertSyncCreateStopsOnExistingLookupFailure(t *testing.T) {
	t.Helper()

	vendorID := testsupport.SeedVendor(t, "sync-vendor")
	seedChannel(t, "sync-channel", "create-a", "create-b")
	stubUpstream(t, []map[string]any{
		upstreamModel("create-a", "a-icon", "a-tags", "sync-vendor"),
		upstreamModel("create-b", "b-icon", "b-tags", "sync-vendor"),
	}, upstreamVendors("sync-vendor"))
	logs := testsupport.CaptureSysError(t)

	// 缺失清单是同步对 models 表的第 1 次读取，逐个模型的同名检查从第 2 次开始。
	stop := testsupport.FailReads(t, testsupport.ReadsFrom("models", 2))
	assertSyncFailure(t, syncModels(t, ""), nil, nil, nil, []string{"create-a", "create-b"})
	stop()
	for _, modelName := range []string{"create-a", "create-b"} {
		if _, found := loadModel(t, modelName); found {
			t.Errorf("同名检查失败后模型 %s 仍被创建", modelName)
		}
	}
	assertSysErrorMentions(t, logs, "create-a", "create-b", testsupport.FaultError.Error())

	assertSyncResult(t, syncModels(t, ""), []string{"create-a", "create-b"}, nil, nil)
	for _, modelName := range []string{"create-a", "create-b"} {
		if model, found := loadModel(t, modelName); !found || model.VendorID != vendorID {
			t.Errorf("重试创建的模型 %s 的供应商 = %d, want %d（模型存在 %v）", modelName, model.VendorID, vendorID, found)
		}
	}
}

// assertSyncCreateLogsInsertFailure 创建缺失模型的写入失败时，模型带着原因计入 failed，
// 同步以失败回应并留下错误详情。
func assertSyncCreateLogsInsertFailure(t *testing.T) {
	t.Helper()

	testsupport.SeedVendor(t, "sync-vendor")
	seedChannel(t, "sync-channel", "create-a", "create-b")
	stubUpstream(t, []map[string]any{
		upstreamModel("create-a", "a-icon", "a-tags", "sync-vendor"),
		upstreamModel("create-b", "b-icon", "b-tags", "sync-vendor"),
	}, upstreamVendors("sync-vendor"))
	logs := testsupport.CaptureSysError(t)

	stop := testsupport.FailCreates(t, testsupport.TableOf("models"))
	assertSyncFailure(t, syncModels(t, ""), nil, nil, nil, []string{"create-a", "create-b"})
	stop()
	assertSysErrorMentions(t, logs, "create-a", "create-b", testsupport.FaultError.Error())
}

// previewField 是预览里一个模型的差异字段；previewConflict 是一个模型的全部差异。
type previewField struct {
	Field    string `json:"field"`
	Local    string `json:"local"`
	Upstream string `json:"upstream"`
}

type previewConflict struct {
	ModelName string         `json:"model_name"`
	Fields    []previewField `json:"fields"`
}

// previewResult 是预览接口 data 里与读取有关的字段。
type previewResult struct {
	Missing   []string          `json:"missing"`
	Conflicts []previewConflict `json:"conflicts"`
}

// preview 请求预览默认 locale 的上游差异。
func preview(t *testing.T) testsupport.APIResponse {
	t.Helper()

	return testsupport.Call(t, modelcontroller.SyncUpstreamPreview, testsupport.Request{
		Method: http.MethodGet,
		Target: "/api/models/sync_upstream/preview",
	})
}

// assertPreviewStopsOnReadFailure 预览读取本地模型、供应商名称或缺失清单失败时返回失败，
// 不以「无差异」的结论返回成功。
func assertPreviewStopsOnReadFailure(t *testing.T) {
	t.Helper()

	vendorID := testsupport.SeedVendor(t, "pv-vendor")
	seedModel(t, "pv-local", map[string]any{"vendor_id": vendorID, "icon": "local-icon", "tags": "same-tags"})
	seedChannel(t, "pv-channel", "pv-missing")
	stubUpstream(t, []map[string]any{
		upstreamModel("pv-local", "up-icon", "same-tags", "pv-vendor"),
		upstreamModel("pv-missing", "m-icon", "m-tags", "pv-vendor"),
	}, upstreamVendors("pv-vendor"))

	// 对照：差异是 pv-local 的图标，缺失的是 pv-missing。
	healthy := preview(t)
	testsupport.AssertAPISuccess(t, healthy)
	var data previewResult
	testsupport.DecodeData(t, healthy, &data)
	if !slices.Equal(data.Missing, []string{"pv-missing"}) {
		t.Errorf("missing = %v, want [pv-missing]", data.Missing)
	}
	if len(data.Conflicts) != 1 || data.Conflicts[0].ModelName != "pv-local" ||
		!slices.Equal(data.Conflicts[0].Fields, []previewField{{Field: "icon", Local: "local-icon", Upstream: "up-icon"}}) {
		t.Errorf("conflicts = %+v, want 仅 pv-local 的图标差异", data.Conflicts)
	}

	// 本地模型清单是对 models 表的第 1 次读取。
	stop := testsupport.FailReads(t, testsupport.NthReadOf("models", 1))
	testsupport.AssertAPIFailure(t, preview(t), i18n.MsgModelSyncGetModelsFailed)
	stop()

	// 供应商名称映射是对 vendors 表的读取。
	stop = testsupport.FailReads(t, testsupport.NthReadOf("vendors", 1))
	testsupport.AssertAPIFailure(t, preview(t), i18n.MsgModelSyncGetModelsFailed)
	stop()

	// 缺失清单里已有模型的名称是对 models 表的第 2 次读取。
	stop = testsupport.FailReads(t, testsupport.NthReadOf("models", 2))
	testsupport.AssertAPIFailure(t, preview(t), i18n.MsgModelSyncGetModelsFailed)
	stop()
}

func TestModelMetaStopsOnReadFailure(t *testing.T) {
	openModelDBErrorTestDB(t)
	assertModelMetaStopsOnReadFailure(t)
}

func TestSyncOverwriteFailureIsReported(t *testing.T) {
	openModelDBErrorTestDB(t)
	assertSyncOverwriteFailureIsReported(t)
}

func TestSyncCreateStopsOnVendorLookupFailure(t *testing.T) {
	openModelDBErrorTestDB(t)
	assertSyncCreateStopsOnVendorLookupFailure(t)
}

func TestSyncCreateStopsOnExistingLookupFailure(t *testing.T) {
	openModelDBErrorTestDB(t)
	assertSyncCreateStopsOnExistingLookupFailure(t)
}

func TestSyncCreateLogsInsertFailure(t *testing.T) {
	openModelDBErrorTestDB(t)
	assertSyncCreateLogsInsertFailure(t)
}

func TestPreviewStopsOnReadFailure(t *testing.T) {
	openModelDBErrorTestDB(t)
	assertPreviewStopsOnReadFailure(t)
}

func TestSyncOverwritePartialFailureIsReported(t *testing.T) {
	openModelDBErrorTestDB(t)
	assertSyncOverwritePartialFailureIsReported(t)
}
