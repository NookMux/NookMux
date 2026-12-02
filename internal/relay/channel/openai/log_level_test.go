package openai

import (
	"testing"

	"github.com/NookMux/NookMux/internal/common/logtest"
	"github.com/NookMux/NookMux/internal/domain/shared"
	relaycommon "github.com/NookMux/NookMux/internal/relay/common"
	relayconstant "github.com/NookMux/NookMux/internal/relay/constant"
	"github.com/NookMux/NookMux/pkg/jsonx"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// convertedStreamFormats 是下游协议与上游不同的两种格式：转发上游的流式帧之前要先把帧解析成 OpenAI 流式响应。
var convertedStreamFormats = []struct {
	name   string
	format relayconstant.RelayFormat
}{
	{name: "Claude", format: relayconstant.RelayFormatClaude},
	{name: "Gemini", format: relayconstant.RelayFormatGemini},
}

// newConvertedStreamInfo 返回下游协议为 format 的中继信息。
func newConvertedStreamInfo(format relayconstant.RelayFormat) *relaycommon.RelayInfo {
	info := testRelayInfo("alias-model", "real-model")
	info.RelayFormat = format
	if format == relayconstant.RelayFormatClaude {
		info.ClaudeConvertInfo = &relaycommon.ClaudeConvertInfo{}
	}
	return info
}

// parseStreamFrameFailure 给出一帧上游数据解析成 OpenAI 流式响应时的失败原因，数据本身须解析不了。
func parseStreamFrameFailure(t *testing.T, frame string) error {
	t.Helper()

	var streamResponse shared.ChatCompletionsStreamResponse
	err := jsonx.UnmarshalJsonStr(frame, &streamResponse)
	require.Error(t, err, "准备解析不了的上游帧")
	return err
}

// TestOaiStreamHandlerLogsStreamFormatFailureAsError 下游协议是 Claude 或 Gemini 时，上游的一帧不是合法的 OpenAI 流式
// 响应：这一帧没有转发给客户端，转发失败的原因记入系统错误日志。
func TestOaiStreamHandlerLogsStreamFormatFailureAsError(t *testing.T) {
	const undecodableFrame = `{"id":"chatcmpl_1","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"content":"say "hi" out loud"},"finish_reason":null}]}`
	const lastFrame = `{"id":"chatcmpl_1","object":"chat.completion.chunk","model":"real-model","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`

	gin.SetMode(gin.TestMode)
	for _, tc := range convertedStreamFormats {
		t.Run(tc.name, func(t *testing.T) {
			regular, failures := logtest.CaptureSysWriters(t)
			c, _ := newStreamErrorTestContext(t, "/v1/messages")

			// 每一帧在下一帧到来时转发，所以读不出的那一帧之后还要有一帧
			usage, apiErr := OaiStreamHandler(c, newConvertedStreamInfo(tc.format), newSSEStreamResponse(undecodableFrame, lastFrame))

			require.Nil(t, apiErr, "转发失败只影响这一帧，流照常结束")
			require.NotNil(t, usage)
			logtest.AssertFailureLoggedAsError(t, regular, failures, "error handling stream format: "+parseStreamFrameFailure(t, undecodableFrame).Error())
		})
	}
}

// TestHandleFinalResponseLogsUnmarshalFailureAsError 流结束时 Claude 与 Gemini 格式的结束消息由上游最后一帧转换而来，
// 这一帧不是合法的 OpenAI 流式响应：结束消息没有发给客户端，解析失败的原因记入系统错误日志。
func TestHandleFinalResponseLogsUnmarshalFailureAsError(t *testing.T) {
	const undecodableFrame = `{"id":"chatcmpl_1","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"content":"say "hi" out loud"},"finish_reason":"stop"}]}`

	gin.SetMode(gin.TestMode)
	for _, tc := range convertedStreamFormats {
		t.Run(tc.name, func(t *testing.T) {
			regular, failures := logtest.CaptureSysWriters(t)
			c, recorder := newStreamErrorTestContext(t, "/v1/messages")

			HandleFinalResponse(c, newConvertedStreamInfo(tc.format), undecodableFrame, "chatcmpl_1", 1710000000, "real-model", "",
				&shared.Usage{}, false)

			if recorder.Body.Len() != 0 {
				t.Fatalf("结束消息发不出去时不应向客户端写出内容，得到: %q", recorder.Body.String())
			}
			logtest.AssertFailureLoggedAsError(t, regular, failures, "error unmarshalling stream response: "+parseStreamFrameFailure(t, undecodableFrame).Error())
		})
	}
}
