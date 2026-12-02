package middleware

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/NookMux/NookMux/internal/common"
	"github.com/NookMux/NookMux/internal/common/logtest"
	"github.com/NookMux/NookMux/internal/httpapi/controller/testsupport"
	"github.com/NookMux/NookMux/internal/i18n"
	"github.com/NookMux/NookMux/internal/infra/cache/limiter"
	"github.com/NookMux/NookMux/pkg/jsonx"
	"github.com/gin-contrib/sessions"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// captureStandardOutput 把标准输出接到缓冲区。返回的函数给出调用之前写到标准输出的全部内容，调用后标准输出
// 复原；测试结束时尚未调用过时由测试收尾调用。
func captureStandardOutput(t *testing.T) (output func() string) {
	t.Helper()

	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatalf("建立标准输出的管道失败: %v", err)
	}
	previous := os.Stdout
	os.Stdout = writer
	done := make(chan string, 1)
	go func() {
		data, _ := io.ReadAll(reader)
		done <- string(data)
	}()

	var once sync.Once
	var written string
	finish := func() string {
		once.Do(func() {
			os.Stdout = previous
			if err := writer.Close(); err != nil {
				t.Errorf("关闭标准输出管道的写端失败: %v", err)
			}
			written = <-done
			_ = reader.Close()
		})
		return written
	}
	t.Cleanup(func() { _ = finish() })
	return finish
}

// TestRelayPanicRecoverLogsPanicAsError 处理请求的过程中 panic：请求以 500 终止，panic 与堆栈记入系统错误日志。
func TestRelayPanicRecoverLogsPanicAsError(t *testing.T) {
	gin.SetMode(gin.TestMode)
	regular, failures := logtest.CaptureSysWriters(t)
	router := gin.New()
	router.GET("/relay", RelayPanicRecover(), func(c *gin.Context) { panic("upstream broke") })

	resp := httptest.NewRecorder()
	router.ServeHTTP(resp, httptest.NewRequest(http.MethodGet, "/relay", nil))

	if resp.Code != http.StatusInternalServerError {
		t.Fatalf("panic 之后的响应状态码 = %d, want %d", resp.Code, http.StatusInternalServerError)
	}
	logtest.AssertFailureLoggedAsError(t, regular, failures, "panic detected: upstream broke")
	logtest.AssertFailureLoggedAsError(t, regular, failures, "stacktrace from panic: goroutine ")
}

// roundTripperFunc 让测试决定发往 Turnstile 验证服务的请求得到什么结果。
type roundTripperFunc func(*http.Request) (*http.Response, error)

func (f roundTripperFunc) RoundTrip(request *http.Request) (*http.Response, error) {
	return f(request)
}

// TestTurnstileCheckLogsFailuresAsError 人机验证没有完成的三种情形：向 Turnstile 验证服务发请求失败、验证服务的
// 响应解析不了、验证通过但会话保存失败。请求都被拒绝，失败原因记入系统错误日志。
func TestTurnstileCheckLogsFailuresAsError(t *testing.T) {
	gin.SetMode(gin.TestMode)
	previousEnabled := common.TurnstileCheckEnabled
	common.TurnstileCheckEnabled = true
	t.Cleanup(func() { common.TurnstileCheckEnabled = previousEnabled })
	previousTransport := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = previousTransport })

	// 请求失败时标准库把失败原因包在 url.Error 里，带上请求方法与地址
	requestFailure := errors.New("turnstile server is unreachable")
	requestFailureLog := `turnstile verify request failed: Post "https://challenges.cloudflare.com/turnstile/v0/siteverify": `
	var undecodable turnstileCheckResponse
	decodeFailure := jsonx.DecodeJson(strings.NewReader("not json"), &undecodable)
	require.Error(t, decodeFailure, "准备解析不了的验证服务响应")

	cases := []struct {
		name             string
		respond          roundTripperFunc
		breakSessionSave bool   // 验证通过后会话保存失败
		wantMessage      string // 响应里的说明
		wantLog          string // 应记入系统错误日志的失败原因的开头
		wantCause        string // 失败原因里带的原因
	}{
		{
			name:        "请求失败",
			respond:     func(*http.Request) (*http.Response, error) { return nil, requestFailure },
			wantMessage: i18n.Translate(i18n.LangZh, i18n.MsgAuthTurnstileRequestFailed),
			wantLog:     requestFailureLog,
			wantCause:   requestFailure.Error(),
		},
		{
			name: "响应解析失败",
			respond: func(*http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("not json"))}, nil
			},
			wantMessage: i18n.Translate(i18n.LangZh, i18n.MsgAuthTurnstileRequestFailed),
			wantLog:     "failed to decode turnstile verify response: ",
			wantCause:   decodeFailure.Error(),
		},
		{
			name: "会话保存失败",
			respond: func(*http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"success":true}`))}, nil
			},
			breakSessionSave: true,
			wantMessage:      i18n.Translate(i18n.LangZh, i18n.MsgUserSessionSaveFailed),
			wantLog:          "failed to save turnstile session: ",
			wantCause:        testsupport.SessionSaveFailure,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			regular, failures := logtest.CaptureSysWriters(t)
			http.DefaultTransport = tc.respond
			poison := &testsupport.SessionPoison{}
			reached := false
			router := gin.New()
			router.Use(sessions.Sessions("session", testsupport.NewCookieSessionStore()))
			router.Use(poison.Middleware())
			router.GET("/api/status", TurnstileCheck(), func(c *gin.Context) {
				reached = true
				c.Status(http.StatusNoContent)
			})
			request := httptest.NewRequest(http.MethodGet, "/api/status?turnstile=response-token", nil)
			request.Header.Set("Accept-Language", "zh")
			if tc.breakSessionSave {
				poison.AtRequestStart()
			}
			resp := httptest.NewRecorder()

			router.ServeHTTP(resp, request)

			if reached {
				t.Fatal("人机验证没有完成时请求不应到达处理函数")
			}
			var body struct {
				Success bool   `json:"success"`
				Message string `json:"message"`
			}
			require.NoError(t, jsonx.Unmarshal(resp.Body.Bytes(), &body), "解析响应体")
			if resp.Code != http.StatusOK || body.Success || body.Message != tc.wantMessage {
				t.Fatalf("响应 = %d %s，want %d 与 success=false、message=%q", resp.Code, resp.Body.String(), http.StatusOK, tc.wantMessage)
			}
			// 原因外面包着哪一层由会话存储与标准库决定，这里只看失败原因里带上了原因
			logtest.AssertFailureLoggedAsError(t, regular, failures, tc.wantLog)
			logtest.AssertFailureLoggedAsError(t, regular, failures, tc.wantCause)
		})
	}
}

// TestModelRequestRateLimitRedisHandlerLogsCheckFailureAsError Redis 不可用时无法判定额度：成功请求数与请求数的
// 检查失败都以 500 终止请求，检查失败的原因记入系统错误日志，标准输出不输出。
func TestModelRequestRateLimitRedisHandlerLogsCheckFailureAsError(t *testing.T) {
	gin.SetMode(gin.TestMode)
	regular, failures := logtest.CaptureSysWriters(t)
	standardOutput := captureStandardOutput(t)
	_, client, _ := useRateLimitRedis(t)
	if err := client.Close(); err != nil {
		t.Fatalf("关闭内嵌 Redis 的客户端失败: %v", err)
	}
	// 两项检查在 Redis 不可用时各自的失败原因
	_, reserveFailure := limiter.SlidingWindowReserve(context.Background(), client, "log-level", 1, time.Minute)
	_, takeFailure := limiter.SlidingWindowTake(context.Background(), client, "log-level", 1, time.Minute)
	require.Error(t, reserveFailure, "Redis 不可用时成功请求数的占位应失败")
	require.Error(t, takeFailure, "Redis 不可用时请求数的判定应失败")

	reached := false
	router := gin.New()
	setUser := func(c *gin.Context) { c.Set("id", 73) }
	admit := func(c *gin.Context) {
		reached = true
		c.Status(http.StatusOK)
	}
	router.GET("/success-limit", setUser, redisRateLimitHandler(60, 0, 1), admit)
	router.GET("/total-limit", setUser, redisRateLimitHandler(60, 1, 0), admit)

	wantMessage := i18n.Translate(i18n.LangZh, i18n.MsgRateLimitCheckFailed)
	checks := []struct {
		target  string
		wantLog string // 应记入系统错误日志的检查失败原因
	}{
		{target: "/success-limit", wantLog: "检查成功请求数限制失败: " + reserveFailure.Error()},
		{target: "/total-limit", wantLog: "检查总请求数限制失败: " + takeFailure.Error()},
	}
	for _, check := range checks {
		reached = false
		resp := serveFromClient(router, "192.0.2.73", check.target)
		if resp.Code != http.StatusInternalServerError || reached || !strings.Contains(resp.Body.String(), wantMessage) {
			t.Fatalf("Redis 不可用时 GET %s: code = %d, reached the handler = %v, body = %q, want 500、不到达处理函数、说明检查失败",
				check.target, resp.Code, reached, resp.Body.String())
		}
		logtest.AssertFailureLoggedAsError(t, regular, failures, check.wantLog)
	}

	if output := standardOutput(); output != "" {
		t.Errorf("标准输出不应承担错误日志，得到: %q", output)
	}
}
