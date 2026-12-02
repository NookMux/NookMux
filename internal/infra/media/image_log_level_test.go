package media

import (
	"encoding/base64"
	"testing"

	"github.com/NookMux/NookMux/internal/common/logtest"
	"github.com/stretchr/testify/require"
)

// TestDecodeBase64ImageDataLogsDecodeFailureAsError base64 图片数据解码失败：错误返回给调用方，解码失败的原因记入
// 系统错误日志。
func TestDecodeBase64ImageDataLogsDecodeFailureAsError(t *testing.T) {
	regular, failures := logtest.CaptureSysWriters(t)

	const data = "%%% not base64 %%%"
	_, wantCause := base64.StdEncoding.DecodeString(data)
	require.Error(t, wantCause, "准备解码不了的图片数据")

	_, _, _, err := DecodeBase64ImageData(data)

	require.Error(t, err, "图片数据解码失败时应返回错误")
	logtest.AssertFailureLoggedAsError(t, regular, failures, "failed to decode base64 string: "+wantCause.Error())
}
