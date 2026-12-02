package passkey

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-contrib/sessions"
	"github.com/gin-contrib/sessions/cookie"
	"github.com/gin-gonic/gin"
	webauthn "github.com/go-webauthn/webauthn/webauthn"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// sessionCalls 记录路由里对会话数据的调用结果。
type sessionCalls struct {
	saveErr error
	popErr  error
	popped  *webauthn.SessionData
}

// newSessionDataRouter 起一个带 cookie 会话存储的路由：POST /save 往 key 下写入一份仪式数据，
// POST /pop 取走它。poisonSaves 为 true 时请求一开始会话里就带着一个无法编码的值，此后这次请求里的
// 会话保存全部失败。
func newSessionDataRouter(calls *sessionCalls, poisonSaves *bool) *gin.Engine {
	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.Use(sessions.Sessions("session", cookie.NewStore([]byte("test-secret"))))
	router.Use(func(c *gin.Context) {
		if *poisonSaves {
			sessions.Default(c).Set("test:unencodable-session-value", make(chan int))
		}
		c.Next()
	})
	router.POST("/save", func(c *gin.Context) {
		calls.saveErr = SaveSessionData(c, "key", &webauthn.SessionData{Challenge: "challenge"})
		c.Status(http.StatusNoContent)
	})
	router.POST("/pop", func(c *gin.Context) {
		calls.popped, calls.popErr = PopSessionData(c, "key")
		c.Status(http.StatusNoContent)
	})
	return router
}

// post 经 router 发出 POST target，带上 cookies。
func post(t *testing.T, router *gin.Engine, target string, cookies []*http.Cookie) []*http.Cookie {
	t.Helper()

	request := httptest.NewRequest(http.MethodPost, target, nil)
	for _, cookie := range cookies {
		request.AddCookie(cookie)
	}
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, request)
	require.Equal(t, http.StatusNoContent, recorder.Code, "POST %s 的状态码", target)
	return recorder.Result().Cookies()
}

// 保存不了会话时写入与取走仪式数据都返回会话存储的错误：取走仪式数据不交出数据。
func TestSessionDataReturnsErrorWhenSessionCannotBeSaved(t *testing.T) {
	calls := &sessionCalls{}
	poisonSaves := false
	router := newSessionDataRouter(calls, &poisonSaves)

	cookies := post(t, router, "/save", nil)
	require.NoError(t, calls.saveErr, "保存仪式数据")
	post(t, router, "/pop", cookies)
	require.NoError(t, calls.popErr, "取走仪式数据")
	require.NotNil(t, calls.popped, "取走的仪式数据")
	assert.Equal(t, "challenge", calls.popped.Challenge)

	poisonSaves = true
	post(t, router, "/save", cookies)
	require.Error(t, calls.saveErr, "保存不了会话时写入仪式数据")
	assert.True(t, strings.Contains(calls.saveErr.Error(), "gob: type not registered for interface: chan int"),
		"写入仪式数据的错误应带着会话存储的原因：%v", calls.saveErr)

	calls.popped = nil
	post(t, router, "/pop", cookies)
	require.Error(t, calls.popErr, "保存不了会话时取走仪式数据")
	assert.Nil(t, calls.popped, "取不走仪式数据时不应交出数据")
	assert.True(t, strings.Contains(calls.popErr.Error(), "gob: type not registered for interface: chan int"),
		"取走仪式数据的错误应带着会话存储的原因：%v", calls.popErr)
}
