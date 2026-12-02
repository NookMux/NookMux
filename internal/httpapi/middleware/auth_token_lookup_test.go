package middleware

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/NookMux/NookMux/internal/common"
	"github.com/NookMux/NookMux/internal/httpapi/controller/testsupport"
	"github.com/NookMux/NookMux/internal/i18n"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	tokenstore "github.com/NookMux/NookMux/internal/store/token"
	"github.com/NookMux/NookMux/pkg/jsonx"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// seedEnabledToken 以 map 行为用户 userID 写入一把启用、不限额度、不过期的令牌，令牌 key 是 key。
func seedEnabledToken(t *testing.T, userID int, key string) {
	t.Helper()

	row := map[string]any{
		"user_id": userID, "key": key, "name": "token-lookup-" + key, "status": common.TokenStatusEnabled,
		"expired_time": -1, "remain_quota": 100, "unlimited_quota": true,
	}
	if err := dbstore.DB.Model(&tokenstore.Token{}).Create(row).Error; err != nil {
		t.Fatalf("写入令牌失败: %v", err)
	}
}

// openAIErrorMessage 返回中继接口错误响应 error.message 里的提示。
func openAIErrorMessage(t *testing.T, recorder *httptest.ResponseRecorder) string {
	t.Helper()

	var body struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	require.NoError(t, jsonx.Unmarshal(recorder.Body.Bytes(), &body), "解析错误响应")
	return body.Error.Message
}

// assertTokenAuthReadOnlySeparatesDatabaseErrorFromInvalidToken 只读令牌认证按令牌 key 查询令牌：查询被数据库拒绝时请求
// 回应数据库错误并留下带原因的系统错误日志，响应里不带数据库返回的原因，不按令牌无效回应；令牌确实不存在时照常按
// 无效令牌回应，不留系统错误日志；查询恢复后照常通过。
func assertTokenAuthReadOnlySeparatesDatabaseErrorFromInvalidToken(t *testing.T, tokenKey string) {
	t.Helper()

	testsupport.InitTranslations(t)
	router := gin.New()
	router.GET("/protected", TokenAuthReadOnly(), func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"success": true})
	})
	logs := testsupport.CaptureSysError(t)
	visit := func(key string) testsupport.APIResponse {
		request := httptest.NewRequest(http.MethodGet, "/protected", nil)
		request.Header.Set("Authorization", "Bearer "+key)
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, request)
		return testsupport.DecodeResponse(t, recorder)
	}

	stop := testsupport.FailReads(t, testsupport.TableOf("tokens"))
	failed := visit(tokenKey)
	stop()
	assert.Equal(t, http.StatusInternalServerError, failed.Status, "查询令牌被拒绝时的状态码")
	assert.Equal(t, testsupport.MessageOf(t, i18n.MsgDatabaseError), failed.Message, "查询令牌被拒绝时的提示")
	assert.False(t, strings.Contains(failed.Body, testsupport.FaultError.Error()), "查询令牌被拒绝时的响应不应带出数据库返回的原因：%s", failed.Body)
	assert.Contains(t, logs.String(), "TokenAuthReadOnly token lookup error", "系统错误日志应说明是查询令牌失败")
	assert.Contains(t, logs.String(), testsupport.FaultError.Error(), "系统错误日志应带着原因")

	logs.Reset()
	rejected := visit(tokenKey + "-unknown")
	assert.Equal(t, http.StatusUnauthorized, rejected.Status, "令牌不存在时的状态码")
	assert.Equal(t, testsupport.MessageOf(t, i18n.MsgInvalidToken), rejected.Message, "令牌不存在时的提示")
	assert.Empty(t, logs.String(), "令牌不存在是拒绝请求的原因，不是系统错误")

	allowed := visit(tokenKey)
	assert.Equal(t, http.StatusOK, allowed.Status, "查询恢复后的状态码")
	assert.True(t, allowed.Success, "查询恢复后请求照常通过：%s", allowed.Body)
}

// assertTokenAuthReportsDatabaseErrorWhenAdminCheckFails 令牌以「-渠道 ID」后缀指定渠道时，要读取令牌所属用户判断是不是
// 管理员：读取被数据库拒绝时请求回应数据库错误并留下带原因的系统错误日志，不按无权指定渠道回应；普通用户的令牌照常
// 被拒绝指定渠道。tokenKey 属于普通用户。
func assertTokenAuthReportsDatabaseErrorWhenAdminCheckFails(t *testing.T, tokenKey string) {
	t.Helper()

	testsupport.InitTranslations(t)
	router := gin.New()
	router.GET("/v1/responses", TokenAuth(), func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"success": true})
	})
	logs := testsupport.CaptureSysError(t)
	visit := func() *httptest.ResponseRecorder {
		request := httptest.NewRequest(http.MethodGet, "/v1/responses", nil)
		request.Header.Set("Authorization", "Bearer "+tokenKey+"-7")
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, request)
		return recorder
	}

	// 这次请求第二次读取用户表：读取令牌所属用户的角色
	stop := testsupport.FailReads(t, testsupport.NthReadOf("users", 2))
	failed := visit()
	stop()
	if failed.Code != http.StatusInternalServerError {
		t.Fatalf("读取令牌所属用户的角色被拒绝时的状态码 = %d, want %d（响应 %s）", failed.Code, http.StatusInternalServerError, failed.Body.String())
	}
	assert.Contains(t, openAIErrorMessage(t, failed), testsupport.MessageOf(t, i18n.MsgDatabaseError), "读取令牌所属用户的角色被拒绝时的提示")
	assert.False(t, strings.Contains(failed.Body.String(), testsupport.FaultError.Error()), "读取被拒绝时的响应不应带出数据库返回的原因：%s", failed.Body.String())
	assert.Contains(t, logs.String(), testsupport.FaultError.Error(), "系统错误日志应带着原因")

	logs.Reset()
	rejected := visit()
	if rejected.Code != http.StatusForbidden {
		t.Fatalf("普通用户指定渠道时的状态码 = %d, want %d（响应 %s）", rejected.Code, http.StatusForbidden, rejected.Body.String())
	}
	assert.Contains(t, openAIErrorMessage(t, rejected), testsupport.MessageOf(t, i18n.MsgAuthSpecificChannelDenied), "普通用户指定渠道时的提示")
	assert.NotContains(t, logs.String(), testsupport.FaultError.Error(), "普通用户的令牌被拒绝指定渠道时没有读取出错")
}

// 只读令牌认证查询令牌被数据库拒绝时回应数据库错误；令牌不存在时照常按无效令牌回应。
func TestTokenAuthReadOnlySeparatesDatabaseErrorFromInvalidToken(t *testing.T) {
	setupAuthAccessTokenTestDB(t)
	const tokenKey = "token-lookup-readonly"
	seedEnabledToken(t, testsupport.SeedUser(t, "token-lookup-owner", nil), tokenKey)
	assertTokenAuthReadOnlySeparatesDatabaseErrorFromInvalidToken(t, tokenKey)
}

// 令牌指定渠道时读取令牌所属用户的角色被数据库拒绝：回应数据库错误，不按无权指定渠道回应。
func TestTokenAuthReportsDatabaseErrorWhenAdminCheckFails(t *testing.T) {
	setupAuthAccessTokenTestDB(t)
	const tokenKey = "token-lookup-channel"
	seedEnabledToken(t, testsupport.SeedUser(t, "token-lookup-common", nil), tokenKey)
	assertTokenAuthReportsDatabaseErrorWhenAdminCheckFails(t, tokenKey)
}
