package optionstore_test

import (
	"bytes"
	"strings"
	"testing"

	"github.com/NookMux/NookMux/internal/common"
	"github.com/NookMux/NookMux/internal/httpapi/controller/testsupport"
	dbstore "github.com/NookMux/NookMux/internal/store/db"
	optionstore "github.com/NookMux/NookMux/internal/store/option"
	"github.com/NookMux/NookMux/pkg/jsonx"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// invalidRatioOptionValue 是不合法定义的模型倍率取值：不是 JSON。
const invalidRatioOptionValue = "not-json"

// seedInvalidOptionRows 写入两行配置：取值不合法定义的模型倍率，以及一行取值合法的公告。
func seedInvalidOptionRows(t *testing.T) {
	t.Helper()

	for key, value := range map[string]string{"ModelRatio": invalidRatioOptionValue, "Notice": "keep"} {
		if err := dbstore.DB.Model(&optionstore.Option{}).Create(map[string]any{"key": key, "value": value}).Error; err != nil {
			t.Fatalf("写入配置项 %s 失败: %v", key, err)
		}
	}
}

// captureRegularLog 把 common.SysLog 的输出接到返回的缓冲区，测试结束后复原。
func captureRegularLog(t *testing.T) *bytes.Buffer {
	t.Helper()

	var buffer bytes.Buffer
	previous := gin.DefaultWriter
	gin.DefaultWriter = &buffer
	t.Cleanup(func() { gin.DefaultWriter = previous })
	return &buffer
}

// assertInvalidOptionValueLoggedAsError 加载配置时遇到取值不合法定义的配置项：加载不中断、返回成功，这一项的失败
// 原因记入系统错误日志，取值合法的配置项照常加载，普通日志里没有这条失败原因。
func assertInvalidOptionValueLoggedAsError(t *testing.T) {
	t.Helper()

	restoreLegacyLoadState(t)
	logs, regular := captureLegacyLoadSysError(t), captureRegularLog(t)

	require.NoError(t, optionstore.InitOptionMap(), "取值不合法定义的配置项不应中断加载")

	var ratios map[string]float64
	parseErr := jsonx.Unmarshal([]byte(invalidRatioOptionValue), &ratios)
	require.Error(t, parseErr, "准备不合法定义的取值")
	want := "failed to update option map: " + parseErr.Error()
	if !strings.Contains(logs.String(), want) {
		t.Errorf("取值不合法定义的配置项应把失败原因记入系统错误日志，want 含 %q，得到: %q", want, logs.String())
	}
	if strings.Contains(regular.String(), "failed to update option map") {
		t.Errorf("失败原因不应只记在普通日志里，普通日志: %q", regular.String())
	}
	common.OptionMapRWMutex.RLock()
	notice := common.OptionMap["Notice"]
	common.OptionMapRWMutex.RUnlock()
	if notice != "keep" {
		t.Errorf("取值合法的配置项应照常加载，Notice = %q, want keep", notice)
	}
}

// 配置项的取值不合法定义时：加载不中断、返回成功，失败原因记入系统错误日志，取值合法的配置项照常加载。
func TestInitOptionMapRecordsInvalidOptionValueAsError(t *testing.T) {
	testsupport.OpenTestDB(t, &optionstore.Option{})
	seedInvalidOptionRows(t)
	assertInvalidOptionValueLoggedAsError(t)
}
