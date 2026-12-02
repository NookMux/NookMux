package testsupport

import (
	"io"
	"os"
	"sync/atomic"

	"github.com/gin-contrib/sessions"
	"github.com/gin-contrib/sessions/cookie"
	"github.com/gin-contrib/sessions/filesystem"
	"github.com/gin-gonic/gin"
)

// SessionSaveFailure 是 SessionPoison 让会话保存失败时错误里的原因。
const SessionSaveFailure = "gob: type not registered for interface: chan int"

// sessionStoreKey 是测试用会话存储的签名密钥。
var sessionStoreKey = []byte("test-secret")

// sessionPoisonModes 是 SessionPoison 开关的取值：不干预、请求一开始即让保存失败、请求体第一次被读取后让保存失败。
const (
	sessionPoisonOff = iota
	sessionPoisonAtRequestStart
	sessionPoisonOnBodyRead
)

// FileSessionStoreFailure 是 NewFileSessionStore 的会话目录被删除后保存会话的错误里的原因。
const FileSessionStoreFailure = "no such file or directory"

// SessionPoison 让请求里的会话保存失败，配套的中间件由 Middleware 给出，须挂在会话中间件之后。会话存储
// 在保存时编码会话里的全部值，中间件向会话里放入一个无法编码的值，此后这次请求里的每次保存都以编码错误
// 失败，读取不受影响。开关只作用于紧接着经过中间件的一个请求。
type SessionPoison struct {
	mode atomic.Int32
}

// AtRequestStart 让下一个请求从一开始就无法保存会话。
func (p *SessionPoison) AtRequestStart() {
	p.mode.Store(sessionPoisonAtRequestStart)
}

// OnBodyRead 让下一个请求在请求体第一次被读取之后无法保存会话，读取之前完成的保存照常。用来让请求里的
// 第二次保存失败：Passkey 仪式收尾先取走仪式数据并保存，再读取请求体完成校验。
func (p *SessionPoison) OnBodyRead() {
	p.mode.Store(sessionPoisonOnBodyRead)
}

// Middleware 返回挂在会话中间件之后的 gin 中间件。
func (p *SessionPoison) Middleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		poison := func() {
			sessions.Default(c).Set("test:unencodable-session-value", make(chan int))
		}
		switch p.mode.Swap(sessionPoisonOff) {
		case sessionPoisonAtRequestStart:
			poison()
		case sessionPoisonOnBodyRead:
			c.Request.Body = io.NopCloser(&sessionPoisonReader{inner: c.Request.Body, poison: poison})
		}
		c.Next()
	}
}

// sessionPoisonReader 是第一次被读取时调用 poison 的请求体。
type sessionPoisonReader struct {
	inner  io.Reader
	poison func()
	read   bool
}

func (r *sessionPoisonReader) Read(p []byte) (int, error) {
	if !r.read {
		r.read = true
		r.poison()
	}
	return r.inner.Read(p)
}

// NewCookieSessionStore 返回测试用的 cookie 会话存储。
func NewCookieSessionStore() cookie.Store {
	return cookie.NewStore(sessionStoreKey)
}

// NewFileSessionStore 返回把会话写在 dir 下的服务端文件会话存储。
func NewFileSessionStore(dir string) filesystem.Store {
	return filesystem.NewStore(dir, sessionStoreKey)
}

// BreakSessionSaves 返回挂在会话中间件之后的 gin 中间件：先读出这次请求的会话，再删除保存会话的目录 dir。
// 此后这次请求里的每次会话保存都以文件系统的错误失败，读取照常。用于会话被整个清空之后的保存：
// 清空会一并去掉 SessionPoison 放入的值。
func BreakSessionSaves(dir string) gin.HandlerFunc {
	return func(c *gin.Context) {
		sessions.Default(c).Get("id")
		if err := os.RemoveAll(dir); err != nil {
			panic("删除会话目录失败: " + err.Error())
		}
		c.Next()
	}
}
