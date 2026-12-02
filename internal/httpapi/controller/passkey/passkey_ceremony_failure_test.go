package passkeycontroller

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/NookMux/NookMux/internal/httpapi/controller/testsupport"
	"github.com/NookMux/NookMux/internal/i18n"
	"github.com/gin-gonic/gin"
)

// TestRespondPasskeyConfigFailureNamesTheFailingStep 仪式开始时依赖库拒绝选项（登录仪式开始不了）：回应配置类提示，
// 系统错误日志说明失败的是哪一步并带着原因，不回应数据库错误。
func TestRespondPasskeyConfigFailureNamesTheFailingStep(t *testing.T) {
	testsupport.InitTranslations(t)
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodPost, "/", nil)
	logs := testsupport.CaptureSysError(t)
	cause := errors.New("error applying login option: the challenge must be at least 16 bytes")

	respondPasskeyConfigFailure(c, "begin passkey discoverable login failed", cause)

	response := testsupport.DecodeResponse(t, recorder)
	testsupport.AssertAPIFailure(t, response, i18n.MsgPasskeyConfigInvalid)
	if want := "begin passkey discoverable login failed: " + cause.Error(); !strings.Contains(logs.String(), want) {
		t.Errorf("系统错误日志里没有 %q，日志：%s", want, logs.String())
	}
}
