package optioncontroller_test

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/NookMux/NookMux/internal/common/logtest"
	"github.com/NookMux/NookMux/internal/config/operation"
	optioncontroller "github.com/NookMux/NookMux/internal/httpapi/controller/option"
	"github.com/NookMux/NookMux/internal/i18n"
	"github.com/NookMux/NookMux/pkg/jsonx"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// TestUpdateOptionLogsInvalidTokenKeyPrefixAsError 系统设置接口收到不合法的密钥前缀：配置项不保存，响应说明密钥前缀无效，
// 具体哪条规则不满足记入系统错误日志。
func TestUpdateOptionLogsInvalidTokenKeyPrefixAsError(t *testing.T) {
	if err := i18n.Init(); err != nil {
		t.Fatalf("加载界面语言失败: %v", err)
	}
	gin.SetMode(gin.TestMode)

	for _, prefix := range []string{"sk_", "abcdefghijklmnopq-"} {
		t.Run(prefix, func(t *testing.T) {
			regular, failures := logtest.CaptureSysWriters(t)
			wantCause := operation.ValidateTokenKeyPrefix(prefix)
			require.Error(t, wantCause, "准备不合法的密钥前缀")

			body, err := jsonx.Marshal(map[string]any{"key": "general_setting.token_key_prefix", "value": prefix})
			require.NoError(t, err)
			recorder := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(recorder)
			c.Request = httptest.NewRequest(http.MethodPut, "/api/option/", bytes.NewReader(body))
			c.Request.Header.Set("Content-Type", "application/json")
			c.Request.Header.Set("Accept-Language", "zh")

			optioncontroller.UpdateOption(c)

			var response struct {
				Success bool   `json:"success"`
				Message string `json:"message"`
			}
			require.NoError(t, jsonx.Unmarshal(recorder.Body.Bytes(), &response), "解析响应体")
			wantMessage := i18n.Translate(i18n.LangZh, i18n.MsgOptionTokenKeyPrefixInvalid)
			if recorder.Code != http.StatusOK || response.Success || response.Message != wantMessage {
				t.Fatalf("响应 = %d %s，want %d 与 success=false、message=%q", recorder.Code, recorder.Body.String(), http.StatusOK, wantMessage)
			}
			logtest.AssertFailureLoggedAsError(t, regular, failures, "invalid token key prefix option: "+wantCause.Error())
		})
	}
}
