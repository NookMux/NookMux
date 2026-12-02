package media

import (
	"bytes"
	"net/http/httptest"
	"testing"

	"github.com/NookMux/NookMux/internal/common"
	"github.com/NookMux/NookMux/internal/common/logtest"
	httpclient "github.com/NookMux/NookMux/internal/infra/httpclient"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// undownloadableURL 是下载不了的地址：回环地址不在出站请求允许访问的范围里。
const undownloadableURL = "http://127.0.0.1:1/image.png"

// TestDecodeUrlImageDataLogsDownloadFailureAsError 按地址取图片时下载失败：错误返回给调用方，失败原因记入系统错误日志。
func TestDecodeUrlImageDataLogsDownloadFailureAsError(t *testing.T) {
	httpclient.InitHttpClient()
	regular, failures := logtest.CaptureSysWriters(t)

	_, _, err := DecodeUrlImageData(undownloadableURL)

	require.Error(t, err, "下载失败时应返回错误")
	logtest.AssertFailureLoggedAsError(t, regular, failures, "fail to get image from url: "+err.Error())
}

// TestGetFileTypeFromUrlLogsDownloadFailureAsError 按地址取文件类型时下载失败：错误返回给调用方，失败原因记入系统错误日志。
func TestGetFileTypeFromUrlLogsDownloadFailureAsError(t *testing.T) {
	httpclient.InitHttpClient()
	regular, failures := logtest.CaptureSysWriters(t)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())

	_, err := GetFileTypeFromUrl(c, undownloadableURL)

	require.Error(t, err, "下载失败时应返回错误")
	logtest.AssertFailureLoggedAsError(t, regular, failures, "fail to get file type from url: "+common.MaskSensitiveInfo(undownloadableURL)+", error: ")
}

// TestGetImageConfigKeepsFormatProbingMissesOnRegularLog 图片按格式依次尝试解码器，前几种解码器读不出只是探测过程的一步：
// HEIC 图片 Go 标准库与 WebP 解码器都读不出，随后由 HEIF 解析得到尺寸，这两次读不出只记普通日志；各种解码器都读不出的
// 数据把错误返回给调用方。两种情形都不留系统错误日志。
func TestGetImageConfigKeepsFormatProbingMissesOnRegularLog(t *testing.T) {
	regular, failures := logtest.CaptureSysWriters(t)

	config, format, err := getImageConfig(bytes.NewReader(buildHEIFTestFile("heic", 1536, 1024, false)))
	require.NoError(t, err, "HEIC 图片应由 HEIF 解析得到尺寸")
	assert.Equal(t, "heic", format)
	assert.Equal(t, 1536, config.Width)
	assert.Equal(t, 1024, config.Height)

	_, _, err = getImageConfig(bytes.NewReader([]byte("not an image")))
	require.Error(t, err, "各种解码器都读不出时应返回错误")

	for _, miss := range []string{"fail to decode image config(gif, jpg, png)", "fail to decode image config(webp)"} {
		assert.Contains(t, regular.String(), miss, "探测过程中的读不出记在普通日志里")
	}
	assert.Empty(t, failures.String(), "探测过程中的读不出不是系统错误")
}
