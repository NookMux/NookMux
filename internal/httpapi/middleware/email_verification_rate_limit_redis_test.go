package middleware

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/NookMux/NookMux/internal/infra/redis"
	"github.com/gin-gonic/gin"
)

// newEmailVerificationRouter 挂载邮件验证限流，放行的请求返回 204。
func newEmailVerificationRouter() *gin.Engine {
	router := gin.New()
	router.GET("/api/verification", EmailVerificationRateLimit(), func(c *gin.Context) {
		c.Status(http.StatusNoContent)
	})
	return router
}

// emailVerificationRetryAfter 是超限时 Retry-After 的取值：完整的窗口时长 30 秒。
const emailVerificationRetryAfter = "30"

// TestRedisEmailVerificationRateLimitCountsPerAddressUntilTheWindowEnds 邮箱验证限流在 Redis 模式下按
// 地址计数：额度内的请求放行，超出后 429、响应体为空、Retry-After 是完整的窗口时长。每次放行后计数键
// 都带着生存期，被拒的请求不计数、不延长它；窗口结束后计数到期消失、额度恢复，其他地址各自计数。
func TestRedisEmailVerificationRateLimitCountsPerAddressUntilTheWindowEnds(t *testing.T) {
	gin.SetMode(gin.TestMode)
	server, client, advance := useRateLimitRedis(t)

	router := newEmailVerificationRouter()
	const clientIP, otherIP = "192.0.2.52", "198.51.100.52"
	const key = "rateLimit:v2:ip:EV:192.0.2.52"
	const window = 30 * time.Second
	request := func(ip string) *httptest.ResponseRecorder {
		return serveFromClient(router, ip, "/api/verification")
	}
	stored := func() int64 {
		length, err := client.LLen(context.Background(), key).Result()
		if err != nil {
			t.Fatalf("LLEN %s: %v", key, err)
		}
		return length
	}

	// 额度内的请求放行；每个地址 30 秒内 2 次，放行后计数键的生存期是完整的窗口时长
	for i := 1; i <= EmailVerificationMaxRequests; i++ {
		if resp := request(clientIP); resp.Code != http.StatusNoContent {
			t.Fatalf("request %d within the quota: code = %d, want %d", i, resp.Code, http.StatusNoContent)
		}
		if got := server.TTL(key); got != window {
			t.Fatalf("TTL after request %d = %v, want %v", i, got, window)
		}
	}
	if got, want := stored(), int64(EmailVerificationMaxRequests); got != want {
		t.Fatalf("records under %s = %d, want %d", key, got, want)
	}

	// 超出额度：429、响应体为空、Retry-After 是完整的窗口时长；被拒的请求不计数、不延长窗口
	rejected := request(clientIP)
	if rejected.Code != http.StatusTooManyRequests || rejected.Body.Len() != 0 || rejected.Header().Get("Retry-After") != emailVerificationRetryAfter {
		t.Fatalf("request beyond the quota: code = %d, Retry-After = %q, body = %q, want 429 with Retry-After %s and an empty body", rejected.Code, rejected.Header().Get("Retry-After"), rejected.Body.String(), emailVerificationRetryAfter)
	}
	advance(12 * time.Second)
	if resp := request(clientIP); resp.Code != http.StatusTooManyRequests {
		t.Fatalf("request beyond the quota inside the window: code = %d, want %d", resp.Code, http.StatusTooManyRequests)
	}
	if got, want := server.TTL(key), window-12*time.Second; got != want {
		t.Fatalf("TTL after rejected requests = %v, want %v", got, want)
	}
	if got, want := stored(), int64(EmailVerificationMaxRequests); got != want {
		t.Fatalf("records under %s after rejected requests = %d, want %d", key, got, want)
	}

	// 窗口过后：计数到期消失，额度恢复；其他地址有自己的额度
	advance(window - 12*time.Second)
	if server.Exists(key) {
		t.Fatalf("the counter outlived its window (TTL = %v)", server.TTL(key))
	}
	if resp := request(clientIP); resp.Code != http.StatusNoContent {
		t.Fatalf("request after the window: code = %d, want %d", resp.Code, http.StatusNoContent)
	}
	if got := server.TTL(key); got != window {
		t.Fatalf("TTL after the window = %v, want %v", got, window)
	}
	if resp := request(otherIP); resp.Code != http.StatusNoContent {
		t.Fatalf("request from another address: code = %d, want %d", resp.Code, http.StatusNoContent)
	}
}

// TestRedisEmailVerificationRateLimitIgnoresCountersOfOlderFormats 旧格式的计数键不参与判定：没有生存期
// 的旧计数既不被读取也不被改写，地址的额度只由滑动窗口的记录决定，不会因为旧计数而一直被拒。
func TestRedisEmailVerificationRateLimitIgnoresCountersOfOlderFormats(t *testing.T) {
	gin.SetMode(gin.TestMode)
	server, _, _ := useRateLimitRedis(t)

	router := newEmailVerificationRouter()
	const clientIP = "192.0.2.57"
	const legacyKey = "emailVerification:EV:192.0.2.57"
	// 旧格式留下的计数：早已超过额度，没有生存期
	if err := server.Set(legacyKey, "99"); err != nil {
		t.Fatalf("seed the counter of the older format: %v", err)
	}

	for i := 1; i <= EmailVerificationMaxRequests; i++ {
		if resp := serveFromClient(router, clientIP, "/api/verification"); resp.Code != http.StatusNoContent {
			t.Fatalf("request %d within the quota: code = %d, want %d", i, resp.Code, http.StatusNoContent)
		}
	}
	if resp := serveFromClient(router, clientIP, "/api/verification"); resp.Code != http.StatusTooManyRequests {
		t.Fatalf("request beyond the quota: code = %d, want %d", resp.Code, http.StatusTooManyRequests)
	}
	if got, err := server.Get(legacyKey); err != nil || got != "99" {
		t.Fatalf("counter of the older format = %q (err = %v), want it left untouched at 99", got, err)
	}
	if got := server.TTL(legacyKey); got != 0 {
		t.Fatalf("TTL of the counter of the older format = %v, want 0 because it was left untouched", got)
	}
}

// TestRedisEmailVerificationRateLimitAdmitsTheQuotaUnderConcurrentRequests 同一地址并发发出首批请求：
// 放行的请求数恰为额度，其余请求被拒；窗口里只有放行请求的记录，生存期等于窗口长度。
func TestRedisEmailVerificationRateLimitAdmitsTheQuotaUnderConcurrentRequests(t *testing.T) {
	gin.SetMode(gin.TestMode)
	server, client, _ := useRateLimitRedis(t)

	router := newEmailVerificationRouter()
	const clientIP = "203.0.113.54"
	const key = "rateLimit:v2:ip:EV:203.0.113.54"
	const burst = 24
	codes := make([]int, burst)
	var wg sync.WaitGroup
	for i := range codes {
		wg.Add(1)
		go func() {
			defer wg.Done()
			codes[i] = serveFromClient(router, clientIP, "/api/verification").Code
		}()
	}
	wg.Wait()

	passed := 0
	for i, code := range codes {
		switch code {
		case http.StatusNoContent:
			passed++
		case http.StatusTooManyRequests:
		default:
			t.Fatalf("concurrent request %d: code = %d, want %d or %d", i, code, http.StatusNoContent, http.StatusTooManyRequests)
		}
	}
	if passed != EmailVerificationMaxRequests {
		t.Fatalf("requests admitted out of %d = %d, want %d", burst, passed, EmailVerificationMaxRequests)
	}
	if got, want := server.TTL(key), 30*time.Second; got != want {
		t.Fatalf("TTL after the concurrent burst = %v, want %v", got, want)
	}
	if got, err := client.LLen(context.Background(), key).Result(); err != nil || got != int64(EmailVerificationMaxRequests) {
		t.Fatalf("records under %s after the concurrent burst = %d (err = %v), want %d", key, got, err, EmailVerificationMaxRequests)
	}
}

// TestRedisEmailVerificationRateLimitRejectsWithInternalServerErrorWhenRedisIsUnavailable Redis 不可用时无法
// 判定额度：请求以 500 终止、响应体为空，错误写入错误日志。请求不退回本实例的内存计数，之后改用内存模式
// 判定时该地址的额度是完整的。
func TestRedisEmailVerificationRateLimitRejectsWithInternalServerErrorWhenRedisIsUnavailable(t *testing.T) {
	gin.SetMode(gin.TestMode)
	_, client, _ := useRateLimitRedis(t)
	if err := client.Close(); err != nil {
		t.Fatalf("close the embedded redis client: %v", err)
	}

	var logs bytes.Buffer
	previous := gin.DefaultErrorWriter
	gin.DefaultErrorWriter = &logs
	t.Cleanup(func() { gin.DefaultErrorWriter = previous })

	const clientIP = "192.0.2.53"
	router := newEmailVerificationRouter()
	request := func() *httptest.ResponseRecorder {
		return serveFromClient(router, clientIP, "/api/verification")
	}

	for i := 1; i <= EmailVerificationMaxRequests+1; i++ {
		resp := request()
		if resp.Code != http.StatusInternalServerError || resp.Body.Len() != 0 {
			t.Fatalf("request %d with redis unavailable: code = %d, body = %q, want 500 with an empty body", i, resp.Code, resp.Body.String())
		}
	}
	entry := logs.String()
	for _, want := range []string{"rate limit check failed (mark=" + EmailVerificationRateLimitMark + ")", "redis: client is closed"} {
		if !strings.Contains(entry, want) {
			t.Errorf("the error log lacks %q, log: %s", want, entry)
		}
	}

	// 改用内存模式判定：同一地址此前没有被计过数，额度完整
	redis.RedisEnabled = false
	router = newEmailVerificationRouter()
	for i := 1; i <= EmailVerificationMaxRequests; i++ {
		if resp := request(); resp.Code != http.StatusNoContent {
			t.Fatalf("request %d in memory mode: code = %d, want %d", i, resp.Code, http.StatusNoContent)
		}
	}
	rejected := request()
	if rejected.Code != http.StatusTooManyRequests || rejected.Body.Len() != 0 || rejected.Header().Get("Retry-After") != emailVerificationRetryAfter {
		t.Fatalf("request beyond the quota in memory mode: code = %d, Retry-After = %q, body = %q, want 429 with Retry-After %s and an empty body", rejected.Code, rejected.Header().Get("Retry-After"), rejected.Body.String(), emailVerificationRetryAfter)
	}
}

// TestMemoryEmailVerificationRateLimitRespondsLikeRedisMode 内存模式下邮箱验证限流的判定与超限回应
// 和 Redis 模式相同：额度内的请求放行，超出后 429、响应体为空、Retry-After 是完整的窗口时长。
func TestMemoryEmailVerificationRateLimitRespondsLikeRedisMode(t *testing.T) {
	gin.SetMode(gin.TestMode)
	previousEnabled := redis.RedisEnabled
	redis.RedisEnabled = false
	t.Cleanup(func() { redis.RedisEnabled = previousEnabled })

	router := newEmailVerificationRouter()
	const clientIP = "192.0.2.58"
	for i := 1; i <= EmailVerificationMaxRequests; i++ {
		if resp := serveFromClient(router, clientIP, "/api/verification"); resp.Code != http.StatusNoContent {
			t.Fatalf("request %d within the quota: code = %d, want %d", i, resp.Code, http.StatusNoContent)
		}
	}
	rejected := serveFromClient(router, clientIP, "/api/verification")
	if rejected.Code != http.StatusTooManyRequests || rejected.Body.Len() != 0 || rejected.Header().Get("Retry-After") != emailVerificationRetryAfter {
		t.Fatalf("request beyond the quota: code = %d, Retry-After = %q, body = %q, want 429 with Retry-After %s and an empty body", rejected.Code, rejected.Header().Get("Retry-After"), rejected.Body.String(), emailVerificationRetryAfter)
	}
}
