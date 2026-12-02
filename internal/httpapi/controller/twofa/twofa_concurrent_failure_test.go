package twofacontroller_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/NookMux/NookMux/internal/httpapi/controller/testsupport"
	twofacontroller "github.com/NookMux/NookMux/internal/httpapi/controller/twofa"
	"github.com/NookMux/NookMux/internal/i18n"
	"github.com/NookMux/NookMux/internal/infra/security"
	"github.com/NookMux/NookMux/pkg/jsonx"
	"github.com/gin-contrib/sessions"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// submitVerify2FALoginConcurrently 让 count 个请求同时各自以等待完成两步验证的登录会话提交 code，
// 返回各自的提示。
func submitVerify2FALoginConcurrently(t *testing.T, userID int, code string, count int) []string {
	t.Helper()

	testsupport.InitTranslations(t)
	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.Use(sessions.Sessions("session", testsupport.NewCookieSessionStore()))
	router.Use(func(c *gin.Context) {
		session := sessions.Default(c)
		session.Set("pending_user_id", userID)
		session.Set("pending_2fa_set_at", time.Now().Unix())
		_ = session.Save()
	})
	router.POST("/api/user/login/2fa", twofacontroller.Verify2FALogin)

	bodies := make([]string, count)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range bodies {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			recorder := httptest.NewRecorder()
			router.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/api/user/login/2fa", strings.NewReader(codeBody(code))))
			bodies[i] = recorder.Body.String()
		}()
	}
	close(start)
	wg.Wait()

	messages := make([]string, count)
	for i, body := range bodies {
		var response struct {
			Message string `json:"message"`
		}
		require.NoError(t, jsonx.Unmarshal([]byte(body), &response), "解析第 %d 个并发请求的响应", i)
		messages[i] = response.Message
	}
	return messages
}

// assertConcurrentFailuresStopAtTheLimit 同一账户并发提交 3×MaxFailAttempts 次不匹配的备用码：按验证码错误
// 回应的请求恰为 MaxFailAttempts-1 个，即失败次数逐次加一而没有锁定账户的那些；其余请求都回应锁定状态与
// 剩余等待秒数。落库的失败次数停在上限，账户锁定：并发的失败尝试不会绕过锁定。
func assertConcurrentFailuresStopAtTheLimit(t *testing.T) {
	t.Helper()

	testsupport.InitTranslations(t)
	userID := testsupport.SeedUser(t, "twofa-concurrent-failures", nil)
	seedBackupCode(t, userID)
	before := time.Now()

	messages := submitVerify2FALoginConcurrently(t, userID, "ZZZZ9999", 3*security.MaxFailAttempts)

	invalid := testsupport.MessageOf(t, i18n.MsgTwoFACodeInvalid)
	invalidCount := 0
	for _, message := range messages {
		if message == invalid {
			invalidCount++
			continue
		}
		testsupport.AssertTwoFALockedMessage(t, message, security.LockoutDuration-30, security.LockoutDuration)
	}
	assert.Equal(t, security.MaxFailAttempts-1, invalidCount, "按验证码错误回应的请求数")
	assertTwoFAFailureState(t, userID, security.MaxFailAttempts, true, before)
}

// 同一账户并发提交错误的备用码，失败次数停在上限、账户锁定，其余请求按锁定回应。
func TestConcurrentTwoFAFailuresStopAtTheLimit(t *testing.T) {
	openTwoFATestDB(t)
	assertConcurrentFailuresStopAtTheLimit(t)
}
