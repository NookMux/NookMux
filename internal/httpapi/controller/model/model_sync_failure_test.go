package modelcontroller_test

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/NookMux/NookMux/internal/config/operation"
	modelcontroller "github.com/NookMux/NookMux/internal/httpapi/controller/model"
	"github.com/NookMux/NookMux/internal/httpapi/controller/testsupport"
	"github.com/NookMux/NookMux/internal/i18n"
	"github.com/NookMux/NookMux/internal/infra/runtime"
	auditstore "github.com/NookMux/NookMux/internal/store/audit"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	"github.com/NookMux/NookMux/pkg/jsonx"
	"gorm.io/gorm/clause"
)

// syncModelsWithBody 以 body 为请求体请求同步上游。
func syncModelsWithBody(t *testing.T, body string) testsupport.APIResponse {
	t.Helper()

	return testsupport.Call(t, modelcontroller.SyncUpstreamModels, testsupport.Request{
		Method: http.MethodPost,
		Target: "/api/models/sync_upstream",
		Body:   body,
	})
}

// assertSyncSkipsStaySuccessful 上游没有的模型属于正常跳过：同步仍以成功回应，它计入
// skipped_models，failed 为空。
func assertSyncSkipsStaySuccessful(t *testing.T) {
	t.Helper()

	testsupport.SeedVendor(t, "skip-vendor")
	seedChannel(t, "skip-channel", "skip-create", "skip-not-upstream")
	stubUpstream(t, []map[string]any{upstreamModel("skip-create", "c-icon", "c-tags", "skip-vendor")}, upstreamVendors("skip-vendor"))

	assertSyncResult(t, syncModels(t, ""), []string{"skip-create"}, nil, []string{"skip-not-upstream"})
}

// enableAudit 打开审计并让它记录前后差异，测试结束后复原。
func enableAudit(t *testing.T) {
	t.Helper()

	setting := operation.GetAuditSetting()
	previous := *setting
	setting.Enabled, setting.RecordDiff = true, true
	t.Cleanup(func() { *setting = previous })
}

// syncAuditData 是「同步上游模型」审计记录 after-data 的形状。
type syncAuditData struct {
	Created int           `json:"created"`
	Updated int           `json:"updated"`
	Failed  []syncFailure `json:"failed"`
}

// latestModelAudit 返回模型模块最近一条审计记录的 after-data，还没有记录时 found 为 false。
func latestModelAudit(t *testing.T) (syncAuditData, bool) {
	t.Helper()

	runtime.WaitRelayTasks()
	var logs []auditstore.AuditLog
	if err := dbstore.DB.Where(clause.Eq{Column: clause.Column{Name: "module"}, Value: auditstore.AuditModuleModel}).Order(clause.OrderByColumn{Column: clause.Column{Name: "id"}, Desc: true}).Limit(1).Find(&logs).Error; err != nil {
		t.Fatalf("读取审计记录失败: %v", err)
	}
	if len(logs) == 0 {
		return syncAuditData{}, false
	}
	var data syncAuditData
	if err := jsonx.Unmarshal([]byte(logs[0].AfterData), &data); err != nil {
		t.Fatalf("解析审计记录的 after-data %q 失败: %v", logs[0].AfterData, err)
	}
	return data, true
}

// assertSyncFailureIsAudited 同步之后审计记录的 after-data 写入创建数、更新数与 failed：有模型
// 因数据库错误没能处理时 failed 带着模型名与原因，没有失败时 failed 是空列表。
func assertSyncFailureIsAudited(t *testing.T) {
	t.Helper()

	enableAudit(t)
	testsupport.SeedVendor(t, "audit-vendor")
	stubUpstream(t, []map[string]any{
		upstreamModel("audit-created", "c-icon", "c-tags", "audit-vendor"),
		upstreamModel("audit-failed", "f-icon", "f-tags", "audit-vendor"),
	}, upstreamVendors("audit-vendor"))

	seedChannel(t, "audit-channel", "audit-created")
	assertSyncResult(t, syncModels(t, ""), []string{"audit-created"}, nil, nil)
	if data, found := latestModelAudit(t); !found || data.Created != 1 || data.Updated != 0 || len(data.Failed) != 0 {
		t.Errorf("同步成功后的审计 after-data = %+v（记录存在 %v）, want created 1、updated 0、failed 为空", data, found)
	}

	seedChannel(t, "audit-channel-failed", "audit-failed")
	stop := testsupport.FailCreates(t, testsupport.TableOf("models"))
	assertSyncFailure(t, syncModels(t, ""), nil, nil, nil, []string{"audit-failed"})
	// 审计记录由后台任务写入：等它落库之后再撤销故障注入，回调的增删不能与后台任务的语句并发
	runtime.WaitRelayTasks()
	stop()
	data, found := latestModelAudit(t)
	if !found || data.Created != 0 || data.Updated != 0 {
		t.Errorf("同步失败后的审计 after-data = %+v（记录存在 %v）, want created 0、updated 0", data, found)
	}
	if !slices.Equal(syncFailureNames(data.Failed), []string{"audit-failed"}) {
		t.Errorf("同步失败后的审计 after-data.failed = %+v, want 模型 audit-failed", data.Failed)
	} else if !strings.Contains(data.Failed[0].Reason, testsupport.FaultError.Error()) {
		t.Errorf("审计 after-data.failed 的原因 = %q, want 含 %q", data.Failed[0].Reason, testsupport.FaultError.Error())
	}
}

// syncSource 是同步接口 data 里描述上游来源的部分，以及失败列表。
type syncSource struct {
	Failed []syncFailure `json:"failed"`
	Source struct {
		Locale string `json:"locale"`
	} `json:"source"`
}

// assertSyncRequestBodyDecoding 同步接口的请求体：空体等同于没有参数，合法的请求体照常解析，
// 残缺或类型不符的 JSON 按参数错误回应。
func assertSyncRequestBodyDecoding(t *testing.T) {
	t.Helper()

	// 没有缺失模型也没有覆盖项时，同步不请求上游，回应里带着请求体指定的 locale
	for _, tc := range []struct {
		name   string
		body   string
		locale string
	}{
		{name: "空体", body: "", locale: ""},
		{name: "只有空白", body: "   ", locale: ""},
		{name: "合法体", body: `{"locale":"en"}`, locale: "en"},
	} {
		got := syncModelsWithBody(t, tc.body)
		testsupport.AssertAPISuccess(t, got)
		var data syncSource
		testsupport.DecodeData(t, got, &data)
		if data.Source.Locale != tc.locale {
			t.Errorf("%s：data.source.locale = %q, want %q", tc.name, data.Source.Locale, tc.locale)
		}
		if len(data.Failed) != 0 {
			t.Errorf("%s：data.failed = %+v, want 空列表", tc.name, data.Failed)
		}
	}
	for _, tc := range []struct {
		name string
		body string
	}{
		{name: "残缺的 JSON", body: `{"locale":"en"`},
		{name: "截断的覆盖项", body: `{"overwrite":[{"model_name":"m","fields":["icon"]}`},
		{name: "类型不符", body: `{"overwrite":"m"}`},
		{name: "不是 JSON", body: `locale=en`},
	} {
		got := syncModelsWithBody(t, tc.body)
		testsupport.AssertAPIFailure(t, got, i18n.MsgInvalidParams)
		if len(got.Data) != 0 {
			t.Errorf("%s：响应带有 data %s, want 只有失败提示", tc.name, got.Data)
		}
	}
}

// upstreamListFailure 是上游一份清单的一种失败：list 与 path 是清单名与地址，status 与 body 是
// 它回应的状态码与响应体，detail 是失败原因里应出现的上游说明。
type upstreamListFailure struct {
	list   string
	path   string
	status int
	body   string
	detail string
}

// stubUpstreamListFailure 用本地服务顶替上游清单：failure 指向的清单按 status 与 body 回应，
// 另一份清单返回空清单。返回上游地址。
func stubUpstreamListFailure(t *testing.T, failure upstreamListFailure) string {
	t.Helper()

	empty, err := jsonx.Marshal(map[string]any{"success": true, "data": []any{}})
	if err != nil {
		t.Fatalf("编码空清单失败: %v", err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == failure.path {
			w.WriteHeader(failure.status)
			_, _ = w.Write([]byte(failure.body))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(empty)
	}))
	t.Cleanup(server.Close)
	t.Setenv("SYNC_UPSTREAM_BASE", server.URL)
	// 拉取失败不重试，用例不必等待退避
	t.Setenv("SYNC_HTTP_RETRY", "1")
	return server.URL
}

// assertUpstreamListFailure 断言 endpoint 对 upstreamURL 上 failure 这份清单的回应是拉取上游失败的
// 样式：success 为 false，message 以该提示开头、点名失败的清单地址并带上游说明，不带有 data。
func assertUpstreamListFailure(t *testing.T, endpoint string, got testsupport.APIResponse, failure upstreamListFailure, upstreamURL string) {
	t.Helper()

	label := endpoint + "遇到" + failure.list + " 清单失败"
	prefix := testsupport.MessageOf(t, i18n.MsgModelSyncFetchUpstreamFailed) + ": "
	if got.Success || !strings.HasPrefix(got.Message, prefix) {
		t.Errorf("%s：success = %v, message = %q, want 失败且提示以 %q 开头", label, got.Success, got.Message, prefix)
	}
	address := failure.list + " (" + upstreamURL + failure.path + ")"
	if !strings.Contains(got.Message, address) {
		t.Errorf("%s：message = %q, want 点名拉取失败的清单地址 %s", label, got.Message, address)
	}
	if !strings.Contains(got.Message, failure.detail) {
		t.Errorf("%s：message = %q, want 带上游说明 %q", label, got.Message, failure.detail)
	}
	if len(got.Data) != 0 {
		t.Errorf("%s：响应带有 data %s, want 不带 data", label, got.Data)
	}
}

// assertSyncStopsOnUpstreamListFailure 上游的模型清单或供应商清单任一拉取失败，或清单信封里
// success 为 false 时，同步与预览都以失败回应，不带着残缺的清单继续处理。
func assertSyncStopsOnUpstreamListFailure(t *testing.T) {
	t.Helper()

	seedChannel(t, "upstream-channel", "upstream-model")
	for _, failure := range []upstreamListFailure{
		{list: "vendors", path: "/api/newapi/vendors.json", status: http.StatusInternalServerError, body: "upstream list unavailable", detail: "Internal Server Error"},
		{list: "models", path: "/api/newapi/models.json", status: http.StatusInternalServerError, body: "upstream list unavailable", detail: "Internal Server Error"},
		// 信封报告失败并说明原因
		{list: "vendors", path: "/api/newapi/vendors.json", status: http.StatusOK, body: `{"success":false,"message":"upstream rate limited"}`, detail: "upstream rate limited"},
		{list: "models", path: "/api/newapi/models.json", status: http.StatusOK, body: `{"success":false,"message":"upstream rate limited"}`, detail: "upstream rate limited"},
		// 信封报告失败、没有说明，却仍带着清单内容
		{list: "models", path: "/api/newapi/models.json", status: http.StatusOK, body: `{"success":false,"data":[{"model_name":"upstream-model","vendor_name":"upstream-vendor"}]}`, detail: "upstream metadata source reported failure"},
	} {
		upstreamURL := stubUpstreamListFailure(t, failure)
		assertUpstreamListFailure(t, "同步", syncModels(t, ""), failure, upstreamURL)
		assertUpstreamListFailure(t, "预览", preview(t), failure, upstreamURL)
	}
	if _, found := loadModel(t, "upstream-model"); found {
		t.Errorf("上游清单拉取失败后模型仍被创建")
	}
}

func TestSyncSkipsStaySuccessful(t *testing.T) {
	openModelDBErrorTestDB(t)
	assertSyncSkipsStaySuccessful(t)
}

func TestSyncFailureIsAudited(t *testing.T) {
	openModelDBErrorTestDB(t)
	assertSyncFailureIsAudited(t)
}

func TestSyncRequestBodyDecoding(t *testing.T) {
	openModelDBErrorTestDB(t)
	assertSyncRequestBodyDecoding(t)
}

func TestSyncStopsOnUpstreamListFailure(t *testing.T) {
	openModelDBErrorTestDB(t)
	assertSyncStopsOnUpstreamListFailure(t)
}
