package passkeycontroller_test

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/NookMux/NookMux/internal/common/logtest"
	passkeycontroller "github.com/NookMux/NookMux/internal/httpapi/controller/passkey"
	"github.com/NookMux/NookMux/internal/httpapi/controller/testsupport"
	"github.com/NookMux/NookMux/internal/i18n"
	passkeystore "github.com/NookMux/NookMux/internal/store/passkey"
	"github.com/gin-contrib/sessions"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// passkeySelfPath 是用户管理自己 Passkey 的路径：不带主键时作用于全部凭据，带主键时作用于那一条凭据。
const passkeySelfPath = "/api/user/self/passkey"

// renamedPasskeyDevice 是修改设备名的用例提交的新设备名。
const renamedPasskeyDevice = "改名后的设备"

// passkeyWriteCase 是一个写入 Passkey 凭据的入口在用例里的准备与断言。
type passkeyWriteCase struct {
	// tag 拼进用例用户的用户名，各入口的用户互不相同。
	tag string
	// failureLog 是写入被数据库拒绝时系统错误日志里说明这一步的文字。
	failureLog string
	// fail 让此后对 Passkey 凭据表的写入在执行前失败，返回的函数撤销故障。
	fail func(t *testing.T) (stop func())
	// prepare 为用户 userID 准备凭据与调用入口要用的上下文，返回三个函数：调用入口、断言凭据保持原样、
	// 断言入口成功后的效果。
	prepare func(t *testing.T, userID int) (call func() testsupport.APIResponse, unchanged func(t *testing.T), done func(t *testing.T))
}

// credentialOf 返回用户 userID 绑定的那一条 Passkey 凭据。
func credentialOf(t *testing.T, userID int) *passkeystore.PasskeyCredential {
	t.Helper()

	credential, err := passkeystore.GetPasskeyByUserID(userID)
	require.NoError(t, err, "读回用户绑定的 Passkey 凭据")
	return credential
}

// callWithPasskeySession 以用户 userID 的身份调用 handler：会话是登录态，并带着「刚以 Passkey 方式通过安全
// 验证」的标记。请求为 method target，正文取 body。
func callWithPasskeySession(t *testing.T, userID int, handler gin.HandlerFunc, method, target, body string) testsupport.APIResponse {
	t.Helper()

	testsupport.InitTranslations(t)
	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.Use(sessions.Sessions("session", testsupport.NewCookieSessionStore()))
	router.Use(func(c *gin.Context) {
		session := sessions.Default(c)
		session.Set("id", userID)
		for key, value := range passkeyVerifiedSession(userID) {
			session.Set(key, value)
		}
		c.Next()
	})
	router.Handle(method, passkeySelfPath, handler)
	router.Handle(method, passkeySelfPath+"/:id", handler)
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, httptest.NewRequest(method, target, strings.NewReader(body)))
	return testsupport.DecodeResponse(t, recorder)
}

// assertPasskeyDeviceNameIs 断言用户 userID 绑定的凭据的设备名是 deviceName。
func assertPasskeyDeviceNameIs(t *testing.T, userID int, deviceName string) {
	t.Helper()

	assert.Equal(t, deviceName, credentialOf(t, userID).DeviceName, "用户 %d 的 Passkey 设备名", userID)
}

// passkeyWriteCases 列出注册与登录收尾之外写入 Passkey 凭据的入口：修改设备名、按主键解绑、解绑全部、
// 管理员重置、安全验证收尾。
func passkeyWriteCases() map[string]passkeyWriteCase {
	return map[string]passkeyWriteCase{
		"修改设备名": {
			tag:        "update",
			failureLog: "update passkey credential failed",
			fail:       func(t *testing.T) (stop func()) { return testsupport.FailUpdates(t, testsupport.TableOf(passkeyTable)) },
			prepare: func(t *testing.T, userID int) (func() testsupport.APIResponse, func(*testing.T), func(*testing.T)) {
				seedPasskey(t, userID)
				return func() testsupport.APIResponse {
						return callWithPasskeySession(t, userID, passkeycontroller.PasskeyUpdate, http.MethodPut,
							passkeySelfPath+"/"+strconv.Itoa(credentialOf(t, userID).ID),
							"{\"device_name\":\""+renamedPasskeyDevice+"\"}")
					},
					func(t *testing.T) { assertPasskeyDeviceNameIs(t, userID, "") },
					func(t *testing.T) { assertPasskeyDeviceNameIs(t, userID, renamedPasskeyDevice) }
			},
		},
		"按主键解绑": {
			tag:        "delete-one",
			failureLog: "delete passkey by id failed",
			fail:       func(t *testing.T) (stop func()) { return testsupport.FailDeletes(t, testsupport.TableOf(passkeyTable)) },
			prepare: func(t *testing.T, userID int) (func() testsupport.APIResponse, func(*testing.T), func(*testing.T)) {
				seedPasskey(t, userID)
				return func() testsupport.APIResponse {
						return callWithPasskeySession(t, userID, passkeycontroller.PasskeyDelete, http.MethodDelete,
							passkeySelfPath+"/"+strconv.Itoa(credentialOf(t, userID).ID), "")
					},
					func(t *testing.T) {
						assert.Equal(t, int64(1), countPasskeys(t, userID), "解绑被拒绝后凭据应保持绑定")
					},
					func(t *testing.T) { assert.Zero(t, countPasskeys(t, userID), "解绑后凭据应被删除") }
			},
		},
		"解绑全部": {
			tag:        "delete-all",
			failureLog: "delete passkey by user id failed",
			fail:       func(t *testing.T) (stop func()) { return testsupport.FailDeletes(t, testsupport.TableOf(passkeyTable)) },
			prepare: func(t *testing.T, userID int) (func() testsupport.APIResponse, func(*testing.T), func(*testing.T)) {
				seedPasskey(t, userID)
				return func() testsupport.APIResponse {
						return callWithPasskeySession(t, userID, passkeycontroller.PasskeyDelete, http.MethodDelete, passkeySelfPath, "")
					},
					func(t *testing.T) {
						assert.Equal(t, int64(1), countPasskeys(t, userID), "解绑被拒绝后凭据应保持绑定")
					},
					func(t *testing.T) { assert.Zero(t, countPasskeys(t, userID), "解绑后凭据应被删除") }
			},
		},
		"管理员重置": {
			tag:        "admin-reset",
			failureLog: "delete passkey by user id failed",
			fail:       func(t *testing.T) (stop func()) { return testsupport.FailDeletes(t, testsupport.TableOf(passkeyTable)) },
			prepare: func(t *testing.T, userID int) (func() testsupport.APIResponse, func(*testing.T), func(*testing.T)) {
				seedPasskey(t, userID)
				adminID := testsupport.SeedUser(t, "passkey-write-admin-"+strconv.Itoa(userID), nil)
				return func() testsupport.APIResponse {
						return testsupport.Call(t, passkeycontroller.AdminResetPasskey, adminResetPasskey(adminID, userID))
					},
					func(t *testing.T) {
						assert.Equal(t, int64(1), countPasskeys(t, userID), "重置被拒绝后凭据应保持绑定")
					},
					func(t *testing.T) { assert.Zero(t, countPasskeys(t, userID), "重置后凭据应被删除") }
			},
		},
		"安全验证收尾": {
			tag:        "verify",
			failureLog: "update passkey credential failed",
			fail:       func(t *testing.T) (stop func()) { return testsupport.FailUpdates(t, testsupport.TableOf(passkeyTable)) },
			prepare: func(t *testing.T, userID int) (func() testsupport.APIResponse, func(*testing.T), func(*testing.T)) {
				usePasskeySettings(t, 5)
				authenticator := newSoftAuthenticator(t)
				seedAuthenticatorPasskey(t, userID, authenticator)
				browser := newPasskeyBrowser(t)
				browser.signIn(t, userID, false)
				return func() testsupport.APIResponse {
						challenge := startPasskeyVerify(t, browser)
						return browser.post(t, passkeyVerifyFinishPath, authenticator.assertion(t, challenge, userID))
					},
					func(t *testing.T) {
						assert.Nil(t, credentialOf(t, userID).LastUsedAt, "验证被拒绝后最后使用时间不应更新")
					},
					func(t *testing.T) {
						assert.NotNil(t, credentialOf(t, userID).LastUsedAt, "验证通过后应更新最后使用时间")
					}
			},
		},
	}
}

// assertPasskeyWriteCaseReportsTheCause 入口写入 Passkey 凭据被数据库拒绝：回应数据库错误，系统错误日志记着是
// 哪一步并带上数据库的原因，凭据保持原样；故障排除后同一操作回应成功并生效。
func assertPasskeyWriteCaseReportsTheCause(t *testing.T, writeCase passkeyWriteCase) {
	t.Helper()

	userID := testsupport.SeedUser(t, "passkey-write-"+writeCase.tag, nil)
	call, unchanged, done := writeCase.prepare(t, userID)
	logs := testsupport.CaptureSysError(t)

	stop := writeCase.fail(t)
	failed := call()
	stop()
	testsupport.AssertAPIFailure(t, failed, i18n.MsgDatabaseError)
	logtest.AssertSysErrorContains(t, logs, writeCase.failureLog)
	logtest.AssertSysErrorContains(t, logs, testsupport.FaultError.Error())
	unchanged(t)

	testsupport.AssertAPISuccess(t, call())
	done(t)
}

// 修改设备名、解绑、管理员重置与安全验证收尾写入 Passkey 凭据被数据库拒绝时回应数据库错误，系统错误日志带
// 着数据库的原因，凭据保持原样；故障排除后同一操作照常成功。
func TestPasskeyWriteEntriesReportTheCauseWhenWritingFails(t *testing.T) {
	openPasskeyAuthVersionTestDB(t)
	for name, writeCase := range passkeyWriteCases() {
		t.Run(name, func(t *testing.T) { assertPasskeyWriteCaseReportsTheCause(t, writeCase) })
	}
}
