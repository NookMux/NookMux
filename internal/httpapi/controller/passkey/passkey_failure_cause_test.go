package passkeycontroller_test

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/NookMux/NookMux/internal/common/logtest"
	"github.com/NookMux/NookMux/internal/config/system"
	passkeycontroller "github.com/NookMux/NookMux/internal/httpapi/controller/passkey"
	"github.com/NookMux/NookMux/internal/httpapi/controller/testsupport"
	"github.com/NookMux/NookMux/internal/i18n"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	userstore "github.com/NookMux/NookMux/internal/store/user"
	"github.com/gin-contrib/sessions"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm/clause"
)

// withPasskeySetting 在 Passkey 设置的 field 取 value 期间执行 call，执行完复原这个字段。
func withPasskeySetting(t *testing.T, field string, value string, call func()) {
	t.Helper()

	settings := system.GetPasskeySettings()
	previous := *settings
	t.Cleanup(func() { *settings = previous })
	switch field {
	case "RPID":
		settings.RPID = value
	case "Origins":
		settings.Origins = value
	default:
		t.Fatalf("未知的 Passkey 设置字段: %s", field)
	}
	call()
	*settings = previous
}

// softDeleteUser 软删除用户 userID：此后的查询读不到这个用户，他名下的凭据保持登记。
func softDeleteUser(t *testing.T, userID int) {
	t.Helper()

	require.NoError(t, dbstore.DB.Model(&userstore.User{}).Where(clause.Eq{Column: clause.Column{Name: "id"}, Value: userID}).Update("deleted_at", time.Now()).Error, "软删除用户")
}

// callSignedIn 以登录用户 userID 的会话经带 cookie 会话存储的路由调用 handler；verified 为 true 时会话里带有「刚以
// Passkey 方式通过安全验证」的字段。req 里的路径参数照常解析。
func callSignedIn(t *testing.T, userID int, verified bool, req testsupport.Request, handler gin.HandlerFunc) testsupport.APIResponse {
	t.Helper()

	testsupport.InitTranslations(t)
	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.Use(sessions.Sessions("session", testsupport.NewCookieSessionStore()))
	router.Use(func(c *gin.Context) {
		session := sessions.Default(c)
		session.Set("id", userID)
		if verified {
			for key, value := range passkeyVerifiedSession(userID) {
				session.Set(key, value)
			}
		}
		_ = session.Save()
		c.Next()
	})
	router.Handle(req.Method, req.Pattern, handler)

	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, httptest.NewRequest(req.Method, req.Target, strings.NewReader(req.Body)))
	return testsupport.DecodeResponse(t, recorder)
}

// selfPasskeyRequest 是登录用户对自己名下路径为 target 的 Passkey 资源发出的请求。
func selfPasskeyRequest(method, pattern, target, body string) testsupport.Request {
	return testsupport.Request{Method: method, Pattern: pattern, Target: target, Body: body}
}

// passkeyDeleteRequest 是登录用户解绑 Passkey id 的请求。
func passkeyDeleteRequest(id int) testsupport.Request {
	return testsupport.Request{
		Method: http.MethodDelete, Pattern: "/api/user/self/passkey/:id", Target: "/api/user/self/passkey/" + strconv.Itoa(id),
	}
}

// passkeyUpdateRequest 是登录用户把 Passkey id 的设备名改成「新设备」的请求。
func passkeyUpdateRequest(id int) testsupport.Request {
	return testsupport.Request{
		Method: http.MethodPut, Pattern: "/api/user/self/passkey/:id", Target: "/api/user/self/passkey/" + strconv.Itoa(id),
		Body: `{"device_name":"新设备"}`,
	}
}

// assertPasskeyLoginBeginReportsConfigAndSessionCauses Passkey 登录开始：依赖方的 ID 不是域名，或者配置的 Origin 不安全时，
// WebAuthn 依赖方建立不起来，这是 Passkey 设置的问题：回应配置类提示并留下带原因的系统错误日志，不按数据库错误
// 回应；登录选项保存不进会话时回应无法保存会话信息。排除之后照常开始登录。
func assertPasskeyLoginBeginReportsConfigAndSessionCauses(t *testing.T) {
	t.Helper()

	usePasskeySettings(t, 5)
	testsupport.InitTranslations(t)
	browser := newPasskeyBrowser(t)
	logs := testsupport.CaptureSysError(t)

	var failed testsupport.APIResponse
	withPasskeySetting(t, "RPID", "192.168.1.1", func() {
		failed = browser.post(t, passkeyLoginBeginPath, nil)
	})
	testsupport.AssertAPIFailure(t, failed, i18n.MsgPasskeyConfigInvalid)
	logtest.AssertSysErrorContains(t, logs, "build webauthn failed")
	logtest.AssertSysErrorContains(t, logs, "RPID")

	withPasskeySetting(t, "Origins", "http://"+passkeyRPID, func() {
		failed = browser.post(t, passkeyLoginBeginPath, nil)
	})
	testsupport.AssertAPIFailure(t, failed, i18n.MsgPasskeyConfigInvalid)
	logtest.AssertSysErrorContains(t, logs, "build webauthn failed")
	logtest.AssertSysErrorContains(t, logs, "Origin")

	logs.Reset()
	browser.poison.AtRequestStart()
	failed = browser.post(t, passkeyLoginBeginPath, nil)
	testsupport.AssertAPIFailure(t, failed, i18n.MsgUserSessionSaveFailed)
	logtest.AssertSysErrorContains(t, logs, "save passkey login session failed")
	logtest.AssertSysErrorContains(t, logs, testsupport.SessionSaveFailure)

	startPasskeyLogin(t, browser)
}

// assertPasskeyVerifyBeginReportsConfigAndSessionCauses Passkey 安全验证开始：依赖方的 ID 不是域名时 WebAuthn 依赖方
// 建立不起来，回应配置类提示并留下带原因的系统错误日志；验证选项保存不进会话时回应无法保存会话信息。排除之后照常
// 开始验证。
func assertPasskeyVerifyBeginReportsConfigAndSessionCauses(t *testing.T) {
	t.Helper()

	usePasskeySettings(t, 5)
	testsupport.InitTranslations(t)
	userID := testsupport.SeedUser(t, "passkey-verify-begin-cause", nil)
	seedAuthenticatorPasskey(t, userID, newSoftAuthenticator(t))
	browser := newPasskeyBrowser(t)
	browser.signIn(t, userID, false)
	logs := testsupport.CaptureSysError(t)

	var failed testsupport.APIResponse
	withPasskeySetting(t, "RPID", "192.168.1.1", func() {
		failed = browser.post(t, passkeyVerifyBeginPath, nil)
	})
	testsupport.AssertAPIFailure(t, failed, i18n.MsgPasskeyConfigInvalid)
	logtest.AssertSysErrorContains(t, logs, "build webauthn failed")
	logtest.AssertSysErrorContains(t, logs, "RPID")

	logs.Reset()
	browser.poison.AtRequestStart()
	failed = browser.post(t, passkeyVerifyBeginPath, nil)
	testsupport.AssertAPIFailure(t, failed, i18n.MsgUserSessionSaveFailed)
	logtest.AssertSysErrorContains(t, logs, "save passkey verify session failed")
	logtest.AssertSysErrorContains(t, logs, testsupport.SessionSaveFailure)

	startPasskeyVerify(t, browser)
}

// assertPasskeyRegistrationReportsConfigFailure Passkey 注册：配置的 Origin 不安全，或者依赖方的 ID 不是域名时，WebAuthn
// 依赖方建立不起来，回应配置类提示并留下带原因的系统错误日志，不按无法创建凭证回应。排除之后照常开始注册。
func assertPasskeyRegistrationReportsConfigFailure(t *testing.T) {
	t.Helper()

	usePasskeySettings(t, 5)
	testsupport.InitTranslations(t)
	browser := newPasskeyBrowser(t)
	browser.signIn(t, testsupport.SeedUser(t, "passkey-register-cause", nil), false)
	logs := testsupport.CaptureSysError(t)

	var failed testsupport.APIResponse
	withPasskeySetting(t, "Origins", "http://"+passkeyRPID, func() {
		failed = browser.post(t, passkeyRegisterBeginPath, nil)
	})
	testsupport.AssertAPIFailure(t, failed, i18n.MsgPasskeyConfigInvalid)
	logtest.AssertSysErrorContains(t, logs, "build webauthn failed")
	logtest.AssertSysErrorContains(t, logs, "Origin")

	logs.Reset()
	withPasskeySetting(t, "RPID", "192.168.1.1", func() {
		failed = browser.post(t, passkeyRegisterBeginPath, nil)
	})
	testsupport.AssertAPIFailure(t, failed, i18n.MsgPasskeyConfigInvalid)
	logtest.AssertSysErrorContains(t, logs, "build webauthn failed")
	logtest.AssertSysErrorContains(t, logs, "RPID")

	startRegistration(t, browser)
}

// assertPasskeyVerifyFinishSeparatesUnknownCredentialFromRejectedAssertion Passkey 安全验证收尾：断言报出的凭证没有
// 登记在当前用户名下时回应未找到凭证，不记系统错误日志；断言报出登记在用户名下的凭证却由另一位密钥签名，或者针对
// 的是上一次仪式的 challenge 时，都是断言没有通过校验，回应用户可见的校验未通过提示并留下带原因的系统错误日志，
// 不按数据库错误回应，凭据的使用记录不变。校验通过的断言照常通过。
func assertPasskeyVerifyFinishSeparatesUnknownCredentialFromRejectedAssertion(t *testing.T) {
	t.Helper()

	usePasskeySettings(t, 5)
	testsupport.InitTranslations(t)
	userID := testsupport.SeedUser(t, "passkey-verify-rejected", nil)
	authenticator := newSoftAuthenticator(t)
	seedAuthenticatorPasskey(t, userID, authenticator)
	other := newSoftAuthenticator(t)
	browser := newPasskeyBrowser(t)
	browser.signIn(t, userID, false)
	logs := testsupport.CaptureSysError(t)

	challenge := startPasskeyVerify(t, browser)
	refused := browser.post(t, passkeyVerifyFinishPath, other.assertion(t, challenge, userID))
	testsupport.AssertAPIFailure(t, refused, i18n.MsgPasskeyCredentialNotFound)
	assert.Empty(t, logs.String(), "断言里的凭证没有登记是拒绝验证的原因，不是系统错误")

	// 登记在用户名下的凭证 ID，由另一位密钥签名
	forged := &softAuthenticator{key: other.key, credentialID: authenticator.credentialID}
	challenge = startPasskeyVerify(t, browser)
	refused = browser.post(t, passkeyVerifyFinishPath, forged.assertion(t, challenge, userID))
	testsupport.AssertAPIFailure(t, refused, i18n.MsgPasskeyVerifyFailed)
	logtest.AssertSysErrorContains(t, logs, "finish passkey verification failed")

	// 针对上一次仪式的 challenge
	staleChallenge := startPasskeyVerify(t, browser)
	startPasskeyVerify(t, browser)
	refused = browser.post(t, passkeyVerifyFinishPath, authenticator.assertion(t, staleChallenge, userID))
	testsupport.AssertAPIFailure(t, refused, i18n.MsgPasskeyVerifyFailed)
	assert.NotContains(t, logs.String(), testsupport.FaultError.Error(), "断言没有通过校验不是数据库错误")
	assertPasskeyUsageUnchanged(t, authenticator)

	challenge = startPasskeyVerify(t, browser)
	testsupport.AssertAPISuccess(t, browser.post(t, passkeyVerifyFinishPath, authenticator.assertion(t, challenge, userID)))
}

// assertPasskeyLoginFinishReportsMissingUserAfterFindingCredential 凭据所属的用户已不存在：Passkey 登录收尾按凭证 ID
// 找到凭据之后读不到用户，回应用户信息获取失败并留下带原因的系统错误日志，不回应数据库错误，登录不完成。
func assertPasskeyLoginFinishReportsMissingUserAfterFindingCredential(t *testing.T) {
	t.Helper()

	usePasskeySettings(t, 5)
	testsupport.InitTranslations(t)
	userID := testsupport.SeedUser(t, "passkey-login-user-missing", nil)
	authenticator := newSoftAuthenticator(t)
	seedAuthenticatorPasskey(t, userID, authenticator)
	softDeleteUser(t, userID)
	browser := newPasskeyBrowser(t)
	logs := testsupport.CaptureSysError(t)

	challenge := startPasskeyLogin(t, browser)
	refused := browser.post(t, passkeyLoginFinishPath, authenticator.assertion(t, challenge, userID))
	testsupport.AssertAPIFailure(t, refused, i18n.MsgPasskeyUserInfoFailed)
	logtest.AssertSysErrorContains(t, logs, "finish passkey login failed")
	assert.NotContains(t, logs.String(), testsupport.FaultError.Error(), "用户不存在不是数据库错误")
	assertPasskeyNotLoggedIn(t, browser, refused)
}

// signedInPasskeyEntry 是登录用户的一个 Passkey 入口。passkeyLookupRead 是这个入口按主键查询 Passkey 凭据时，对凭据表的
// 第几次读取（从 1 计）；0 表示入口不按主键查询凭据，此时 missingRequest 为零值。missingRequest 是指向一个不存在的
// 凭据主键的同类请求。
type signedInPasskeyEntry struct {
	name              string
	request           testsupport.Request
	missingRequest    testsupport.Request
	handler           gin.HandlerFunc
	verified          bool
	passkeyLookupRead int
}

// signedInPasskeyEntries 是登录用户的全部 Passkey 入口。
var signedInPasskeyEntries = []signedInPasskeyEntry{
	{"Passkey 状态", selfPasskeyRequest(http.MethodGet, passkeyStatusPath, passkeyStatusPath, ""), testsupport.Request{}, passkeycontroller.PasskeyStatus, false, 0},
	{"注册开始", selfPasskeyRequest(http.MethodPost, passkeyRegisterBeginPath, passkeyRegisterBeginPath, ""), testsupport.Request{}, passkeycontroller.PasskeyRegisterBegin, false, 0},
	{"注册收尾", selfPasskeyRequest(http.MethodPost, passkeyRegisterFinishPath, passkeyRegisterFinishPath, ""), testsupport.Request{}, passkeycontroller.PasskeyRegisterFinish, false, 0},
	{"解绑", passkeyDeleteRequest(1), passkeyDeleteRequest(999000), passkeycontroller.PasskeyDelete, true, 2},
	{"安全验证开始", selfPasskeyRequest(http.MethodPost, passkeyVerifyBeginPath, passkeyVerifyBeginPath, ""), testsupport.Request{}, passkeycontroller.PasskeyVerifyBegin, false, 0},
	{"安全验证收尾", selfPasskeyRequest(http.MethodPost, passkeyVerifyFinishPath, passkeyVerifyFinishPath, ""), testsupport.Request{}, passkeycontroller.PasskeyVerifyFinish, false, 0},
	{"修改", passkeyUpdateRequest(1), passkeyUpdateRequest(999000), passkeycontroller.PasskeyUpdate, false, 1},
}

// assertPasskeyEntriesSeparateSessionUserLookupFailureFromRejection 登录用户的每个 Passkey 入口都要读取会话里的用户：
// 读取被数据库拒绝时回应数据库错误并留下带原因的系统错误日志，不按未登录回应；读取恢复后同一个会话照常读到用户。
func assertPasskeyEntriesSeparateSessionUserLookupFailureFromRejection(t *testing.T) {
	t.Helper()

	usePasskeySettings(t, 5)
	testsupport.InitTranslations(t)
	userID := testsupport.SeedUser(t, "passkey-session-user", nil)
	seedPasskey(t, userID)
	logs := testsupport.CaptureSysError(t)

	for _, entry := range signedInPasskeyEntries {
		t.Run(entry.name, func(t *testing.T) {
			logs.Reset()
			stop := testsupport.FailReads(t, testsupport.TableOf(passkeyUsersTable))
			failed := callSignedIn(t, userID, entry.verified, entry.request, entry.handler)
			stop()
			if failed.Status == http.StatusUnauthorized {
				t.Fatalf("读取会话里的用户被拒绝时按未登录回应了（响应 %s）", failed.Body)
			}
			testsupport.AssertAPIFailure(t, failed, i18n.MsgDatabaseError)
			logtest.AssertSysErrorContains(t, logs, "failed to get session user by id")
			logtest.AssertSysErrorContains(t, logs, testsupport.FaultError.Error())
		})
	}

	status := signedInPasskeyEntries[0]
	testsupport.AssertAPISuccess(t, callSignedIn(t, userID, status.verified, status.request, status.handler))
}

// assertPasskeyEntriesSeparateMissingUserFromDatabaseError 会话里的用户已不存在时，Passkey 入口以 401 回应用户信息
// 获取失败，不回应数据库错误。
func assertPasskeyEntriesSeparateMissingUserFromDatabaseError(t *testing.T) {
	t.Helper()

	usePasskeySettings(t, 5)
	testsupport.InitTranslations(t)
	userID := testsupport.SeedUser(t, "passkey-session-missing", nil)
	softDeleteUser(t, userID)
	logs := testsupport.CaptureSysError(t)

	status := signedInPasskeyEntries[0]
	failed := callSignedIn(t, userID, status.verified, status.request, status.handler)
	if failed.Status != http.StatusUnauthorized {
		t.Fatalf("会话里的用户不存在时的状态码 = %d, want %d（响应 %s）", failed.Status, http.StatusUnauthorized, failed.Body)
	}
	testsupport.AssertAPIFailure(t, failed, i18n.MsgPasskeyUserInfoFailed)
	assert.NotContains(t, logs.String(), testsupport.FaultError.Error(), "用户不存在不是数据库错误")
}

// assertPasskeyManagementSeparatesMissingCredentialFromDatabaseError 登录用户解绑或修改一条不存在的 Passkey 凭据时
// 回应未找到凭证，不留系统错误日志；按主键查询凭据被数据库拒绝时回应数据库错误并留下带原因的系统错误日志。
func assertPasskeyManagementSeparatesMissingCredentialFromDatabaseError(t *testing.T) {
	t.Helper()

	usePasskeySettings(t, 5)
	testsupport.InitTranslations(t)
	userID := testsupport.SeedUser(t, "passkey-manage-cause", nil)
	seedPasskey(t, userID)
	logs := testsupport.CaptureSysError(t)

	for _, entry := range signedInPasskeyEntries {
		if entry.passkeyLookupRead == 0 {
			continue
		}
		t.Run(entry.name+"：凭据不存在", func(t *testing.T) {
			logs.Reset()
			testsupport.AssertAPIFailure(t, callSignedIn(t, userID, entry.verified, entry.missingRequest, entry.handler), i18n.MsgPasskeyCredentialNotFound)
			assert.Empty(t, logs.String(), "凭据不存在是拒绝请求的原因，不是系统错误")
		})
		t.Run(entry.name+"：查询凭据被拒绝", func(t *testing.T) {
			logs.Reset()
			stop := testsupport.FailReads(t, testsupport.NthReadOf(passkeyTable, entry.passkeyLookupRead))
			failed := callSignedIn(t, userID, entry.verified, entry.request, entry.handler)
			stop()
			testsupport.AssertAPIFailure(t, failed, i18n.MsgDatabaseError)
			logtest.AssertSysErrorContains(t, logs, "get passkey by id failed")
			logtest.AssertSysErrorContains(t, logs, testsupport.FaultError.Error())
		})
	}
}

// assertAdminResetPasskeySeparatesMissingUserFromDatabaseError 管理员重置用户的 Passkey：目标用户不存在时回应
// 用户不存在，不留系统错误日志；读取目标用户被数据库拒绝时回应数据库错误并留下带原因的系统错误日志，凭据保持
// 绑定。排除之后重置成功。
func assertAdminResetPasskeySeparatesMissingUserFromDatabaseError(t *testing.T) {
	t.Helper()

	testsupport.InitTranslations(t)
	adminID := testsupport.SeedUser(t, "passkey-reset-admin", nil)
	logs := testsupport.CaptureSysError(t)

	missing := testsupport.Call(t, passkeycontroller.AdminResetPasskey, adminResetPasskey(adminID, 999000))
	testsupport.AssertAPIFailure(t, missing, i18n.MsgUserNotExists)
	assert.Empty(t, logs.String(), "目标用户不存在是拒绝请求的原因，不是系统错误")

	userID := testsupport.SeedUser(t, "passkey-reset-target", nil)
	seedPasskey(t, userID)
	stop := testsupport.FailReads(t, testsupport.TableOf(passkeyUsersTable))
	failed := testsupport.Call(t, passkeycontroller.AdminResetPasskey, adminResetPasskey(adminID, userID))
	stop()
	testsupport.AssertAPIFailure(t, failed, i18n.MsgDatabaseError)
	logtest.AssertSysErrorContains(t, logs, "fill user by id failed")
	logtest.AssertSysErrorContains(t, logs, testsupport.FaultError.Error())
	assert.Equal(t, int64(1), countPasskeys(t, userID), "读取被拒绝后凭据保持绑定")

	testsupport.AssertAPISuccess(t, testsupport.Call(t, passkeycontroller.AdminResetPasskey, adminResetPasskey(adminID, userID)))
	assert.Zero(t, countPasskeys(t, userID), "重置成功后凭据被删除")
}

func TestPasskeyLoginBeginReportsConfigAndSessionCauses(t *testing.T) {
	assertPasskeyLoginBeginReportsConfigAndSessionCauses(t)
}

func TestPasskeyVerifyBeginReportsConfigAndSessionCauses(t *testing.T) {
	openPasskeyTestDB(t)
	assertPasskeyVerifyBeginReportsConfigAndSessionCauses(t)
}

func TestPasskeyRegistrationReportsConfigFailure(t *testing.T) {
	openPasskeyTestDB(t)
	assertPasskeyRegistrationReportsConfigFailure(t)
}

func TestPasskeyVerifyFinishSeparatesUnknownCredentialFromRejectedAssertion(t *testing.T) {
	openPasskeyTestDB(t)
	assertPasskeyVerifyFinishSeparatesUnknownCredentialFromRejectedAssertion(t)
}

func TestPasskeyLoginFinishReportsMissingUserAfterFindingCredential(t *testing.T) {
	openPasskeyTestDB(t)
	assertPasskeyLoginFinishReportsMissingUserAfterFindingCredential(t)
}

func TestPasskeyEntriesSeparateSessionUserLookupFailureFromRejection(t *testing.T) {
	openPasskeyTestDB(t)
	assertPasskeyEntriesSeparateSessionUserLookupFailureFromRejection(t)
}

func TestPasskeyEntriesSeparateMissingUserFromDatabaseError(t *testing.T) {
	openPasskeyTestDB(t)
	assertPasskeyEntriesSeparateMissingUserFromDatabaseError(t)
}

func TestPasskeyManagementSeparatesMissingCredentialFromDatabaseError(t *testing.T) {
	openPasskeyTestDB(t)
	assertPasskeyManagementSeparatesMissingCredentialFromDatabaseError(t)
}

func TestAdminResetPasskeySeparatesMissingUserFromDatabaseError(t *testing.T) {
	openPasskeyTestDB(t)
	assertAdminResetPasskeySeparatesMissingUserFromDatabaseError(t)
}
