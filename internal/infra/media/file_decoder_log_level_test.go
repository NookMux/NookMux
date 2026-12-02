package media

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/NookMux/NookMux/internal/common"
	"github.com/NookMux/NookMux/internal/common/logtest"
	"github.com/NookMux/NookMux/internal/config/system"
	httpclient "github.com/NookMux/NookMux/internal/infra/httpclient"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// signedURLQuery 是带签名参数的地址的查询串：一个是签名，一个是有效期。
const signedURLQuery = "?X-Amz-Signature=signature-value-7f3a&Expires=1700000000"

// signedURLQueryValues 是 signedURLQuery 里两个参数的值，系统日志与系统错误日志里都不得出现其中任何一个。
var signedURLQueryValues = []string{"signature-value-7f3a", "1700000000"}

// newFileTypeTestContext 返回按地址取文件类型时使用的请求上下文。
func newFileTypeTestContext(t *testing.T) *gin.Context {
	t.Helper()

	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	return c
}

// allowLoopbackAnyPort 让出站请求可以访问回环地址与任意端口，测试结束后复原。
func allowLoopbackAnyPort(t *testing.T) {
	t.Helper()

	setting := system.GetFetchSetting()
	previousAllowPrivate, previousPorts := setting.AllowPrivateIp, setting.AllowedPorts
	setting.AllowPrivateIp, setting.AllowedPorts = true, nil
	t.Cleanup(func() { setting.AllowPrivateIp, setting.AllowedPorts = previousAllowPrivate, previousPorts })
}

// assertNoQueryValues 断言系统日志与系统错误日志里都没有地址的查询参数的值。
func assertNoQueryValues(t *testing.T, regular, failures *bytes.Buffer) {
	t.Helper()

	for _, value := range signedURLQueryValues {
		if strings.Contains(regular.String(), value) || strings.Contains(failures.String(), value) {
			t.Errorf("日志里出现了地址的查询参数值 %q，系统日志: %q，系统错误日志: %q", value, regular.String(), failures.String())
		}
	}
}

// TestGetFileTypeFromUrlMasksAddressQueryWhenDownloadRejected 按地址取文件类型时下载请求在发出之前被出站校验拒绝：失败
// 原因记入系统错误日志，日志里的地址经过脱敏，查询参数只留参数名。
func TestGetFileTypeFromUrlMasksAddressQueryWhenDownloadRejected(t *testing.T) {
	httpclient.InitHttpClient()
	regular, failures := logtest.CaptureSysWriters(t)

	_, err := GetFileTypeFromUrl(newFileTypeTestContext(t), undownloadableURL+signedURLQuery)

	require.Error(t, err, "下载请求被拒绝时应返回错误")
	logtest.AssertFailureLoggedAsError(t, regular, failures, "fail to get file type from url: "+common.MaskSensitiveInfo(undownloadableURL)+"?Expires=***&X-Amz-Signature=***")
	assertNoQueryValues(t, regular, failures)
}

// TestGetFileTypeFromUrlMasksAddressQueryWhenRequestFails 下载请求本身失败：标准库的请求错误里带着完整地址，失败原因记入
// 系统错误日志时，原因里的地址同样只留查询参数名。
func TestGetFileTypeFromUrlMasksAddressQueryWhenRequestFails(t *testing.T) {
	httpclient.InitHttpClient()
	allowLoopbackAnyPort(t)
	regular, failures := logtest.CaptureSysWriters(t)

	// 端口号超出取值范围，请求在建立连接之前就失败，不访问网络。
	_, err := GetFileTypeFromUrl(newFileTypeTestContext(t), "http://127.0.0.1:99999/image.png"+signedURLQuery)

	require.Error(t, err, "下载请求失败时应返回错误")
	require.True(t, strings.Contains(err.Error(), "signature-value-7f3a"), "用例前提：请求错误里带着完整地址，得到: %q", err.Error())
	logtest.AssertFailureLoggedAsError(t, regular, failures, "fail to get file type from url: ")
	logtest.AssertFailureLoggedAsError(t, regular, failures, "dial tcp: address 99999: invalid port")
	assertNoQueryValues(t, regular, failures)
}

// TestGetFileTypeFromUrlMasksAddressQueryWhenStatusIsNotOK 下载到的响应状态码不是 200：按地址取文件类型以错误结束，错误日志里
// 的地址经过脱敏，查询参数只留参数名。
func TestGetFileTypeFromUrlMasksAddressQueryWhenStatusIsNotOK(t *testing.T) {
	httpclient.InitHttpClient()
	allowLoopbackAnyPort(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusForbidden)
	}))
	t.Cleanup(server.Close)
	regular, failures := logtest.CaptureSysWriters(t)

	_, err := GetFileTypeFromUrl(newFileTypeTestContext(t), server.URL+"/image.png"+signedURLQuery)

	require.EqualError(t, err, "failed to download file, status code: 403")
	logtest.AssertFailureLoggedAsError(t, regular, failures, "failed to download file from ")
	logtest.AssertFailureLoggedAsError(t, regular, failures, "status code: 403")
	assertNoQueryValues(t, regular, failures)
}
