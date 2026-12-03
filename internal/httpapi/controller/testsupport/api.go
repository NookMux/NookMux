package testsupport

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/NookMux/NookMux/internal/httpapi"
	"github.com/NookMux/NookMux/internal/i18n"
	"github.com/NookMux/NookMux/internal/infra/runtime"
	"github.com/NookMux/NookMux/pkg/jsonx"
	"github.com/gin-gonic/gin"
)

// APIResponse 是一次控制器调用的结果。Status 是 HTTP 状态码，Body 是原始响应体，
// Success、Message 取自统一响应结构；Data 保留原始 JSON，经 DecodeData 二次解析。
type APIResponse struct {
	Status  int
	Body    string
	Success bool            `json:"success"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data"`
}

// Request 描述一次控制器调用。Pattern 是路由形状，Target 含路径参数时提供；
// Values 写入 gin 上下文（id、role 等）。
type Request struct {
	Method  string
	Pattern string
	Target  string
	Body    string
	Values  map[string]any
}

// Call 经路由调用处理器并解析统一响应。
func Call(t testing.TB, handler gin.HandlerFunc, req Request) APIResponse {
	t.Helper()

	gin.SetMode(gin.TestMode)
	initI18n(t)
	path, _, _ := strings.Cut(req.Target, "?")
	pattern := req.Pattern
	if pattern == "" {
		pattern = path
	}
	router := gin.New()
	router.Use(func(c *gin.Context) {
		for key, value := range req.Values {
			c.Set(key, value)
		}
		c.Next()
	})
	router.Handle(req.Method, pattern, handler)
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, httptest.NewRequest(req.Method, req.Target, strings.NewReader(req.Body)))
	return DecodeResponse(t, recorder)
}

// DecodeResponse 解析经路由调用得到的统一响应。
func DecodeResponse(t testing.TB, recorder *httptest.ResponseRecorder) APIResponse {
	t.Helper()

	initI18n(t)
	var response APIResponse
	if err := jsonx.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
		t.Fatalf("解析响应失败: %v（状态码 %d，响应 %.200s）", err, recorder.Code, recorder.Body.String())
	}
	response.Status, response.Body = recorder.Code, recorder.Body.String()
	return response
}

// DecodeData 把响应的 data 解析到 out。
func DecodeData(t testing.TB, got APIResponse, out any) {
	t.Helper()

	if err := jsonx.Unmarshal(got.Data, out); err != nil {
		t.Fatalf("解析响应 data 失败: %v（响应 %.200s）", err, got.Body)
	}
}

// initI18n 让本进程里的响应提示走真实翻译，而不是原样的消息 key。
func initI18n(t testing.TB) {
	t.Helper()

	if err := i18n.Init(); err != nil {
		t.Fatalf("初始化 i18n 失败: %v", err)
	}
}

// MessageOf 用处理器同一套翻译机制渲染消息 key（args 是译文模板的数据），得到响应 message 的期望值。
func MessageOf(t testing.TB, key string, args ...map[string]any) string {
	t.Helper()

	initI18n(t)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodGet, "/", nil)
	return httpapi.TranslateMessage(c, key, args...)
}

// AssertAPISuccess 断言响应为成功。
func AssertAPISuccess(t testing.TB, got APIResponse) {
	t.Helper()

	if !got.Success {
		t.Errorf("响应为失败（状态码 %d，message = %q），want 成功", got.Status, got.Message)
	}
}

// AssertAPIFailure 断言响应为失败，且提示与 key 的译文一致。
func AssertAPIFailure(t testing.TB, got APIResponse, key string) {
	t.Helper()

	if got.Success {
		t.Errorf("响应为成功（状态码 %d），want 失败且提示为 %q：%.300s", got.Status, MessageOf(t, key), got.Body)
		return
	}
	if want := MessageOf(t, key); got.Message != want {
		t.Errorf("message = %q, want %q", got.Message, want)
	}
}

// CaptureSysError 把 common.SysError 的输出接到返回的缓冲区，测试结束后复原。
// 切换与复原前都先排空后台任务，后台协程不会读写到换进换出的写入端。
func CaptureSysError(t testing.TB) *bytes.Buffer {
	t.Helper()

	return captureWriter(t, &gin.DefaultErrorWriter)
}

// CaptureSysLog 把 common.SysLog 的输出接到返回的缓冲区，测试结束后复原。
// 切换与复原前都先排空后台任务，后台协程不会读写到换进换出的写入端。
func CaptureSysLog(t testing.TB) *bytes.Buffer {
	t.Helper()

	return captureWriter(t, &gin.DefaultWriter)
}

// captureWriter 把系统日志的输出端 writer 换成返回的缓冲区，测试结束后复原。
// 切换与复原前都先排空后台任务：后台协程若在切换或复原的那一刻写日志，会写到换进换出的
// 写入端，前一个用例的日志落进后一个用例的缓冲区，或者该被捕获的日志直接进了标准输出。
func captureWriter(t testing.TB, writer *io.Writer) *bytes.Buffer {
	t.Helper()

	runtime.WaitRelayTasks()
	var buffer bytes.Buffer
	previous := *writer
	*writer = &buffer
	t.Cleanup(func() {
		runtime.WaitRelayTasks()
		*writer = previous
	})
	return &buffer
}
