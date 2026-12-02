package claude

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/NookMux/NookMux/internal/common/logtest"
	"github.com/NookMux/NookMux/internal/domain/shared"
	relaycommon "github.com/NookMux/NookMux/internal/relay/common"
	relayconstant "github.com/NookMux/NookMux/internal/relay/constant"
	"github.com/NookMux/NookMux/pkg/jsonx"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestHandleStreamResponseDataLogsUnmarshalFailureAsError 上游的流式数据不是合法的 Claude 响应：错误返回给调用方，
// 解析失败的原因记入系统错误日志。
func TestHandleStreamResponseDataLogsUnmarshalFailureAsError(t *testing.T) {
	regular, failures := logtest.CaptureSysWriters(t)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())

	streamErr := HandleStreamResponseData(c, &relaycommon.RelayInfo{}, &ClaudeResponseInfo{Usage: &shared.Usage{}}, "{not json")

	require.NotNil(t, streamErr, "上游数据解析失败时应返回错误")
	var response shared.ClaudeResponse
	parseErr := jsonx.UnmarshalJsonStr("{not json", &response)
	require.Error(t, parseErr, "准备解析不了的上游数据")
	logtest.AssertFailureLoggedAsError(t, regular, failures, "error unmarshalling stream response: "+parseErr.Error())
}

// TestHandleStreamFinalResponseLogsSendFailureAsError 流结束时向客户端补发用量失败：失败原因记入系统错误日志。OpenAI
// 格式的响应写不进客户端连接；Responses 格式的响应在客户端已经断开时发不出去。
func TestHandleStreamFinalResponseLogsSendFailureAsError(t *testing.T) {
	completeUsage := func() *ClaudeResponseInfo {
		return &ClaudeResponseInfo{Usage: &shared.Usage{PromptTokens: 3, CompletionTokens: 2}, Done: true}
	}

	t.Run("OpenAI", func(t *testing.T) {
		regular, failures := logtest.CaptureSysWriters(t)
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Writer = nil
		info := &relaycommon.RelayInfo{RelayFormat: relayconstant.RelayFormatOpenAI, ShouldIncludeUsage: true}

		HandleStreamFinalResponse(c, info, completeUsage())

		logtest.AssertFailureLoggedAsError(t, regular, failures, "send final response failed: context or writer is nil")
	})

	t.Run("OpenAIResponses", func(t *testing.T) {
		regular, failures := logtest.CaptureSysWriters(t)
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil).WithContext(ctx)
		info := &relaycommon.RelayInfo{RelayFormat: relayconstant.RelayFormatOpenAIResponses}

		HandleStreamFinalResponse(c, info, completeUsage())

		logtest.AssertFailureLoggedAsError(t, regular, failures, "send final responses response failed: request context done: context canceled")
	})
}

// TestRequestOpenAI2ClaudeMessageLogsInvalidToolCallArgumentsAsError 请求里的工具调用参数不是 JSON 对象：这个工具调用的
// 输入按空对象转发，参数解析失败的原因记入系统错误日志。
func TestRequestOpenAI2ClaudeMessageLogsInvalidToolCallArgumentsAsError(t *testing.T) {
	regular, failures := logtest.CaptureSysWriters(t)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	assistant := shared.Message{Role: "assistant"}
	assistant.SetToolCalls([]map[string]any{{
		"id": "call_1", "type": "function",
		"function": map[string]any{"name": "lookup", "arguments": "not-json"},
	}})
	request := shared.GeneralOpenAIRequest{Model: "claude-sonnet", Messages: []shared.Message{assistant}}

	claudeRequest, err := RequestOpenAI2ClaudeMessage(c, &relaycommon.RelayInfo{}, request)

	require.NoError(t, err, "工具调用参数解析失败不应中断请求转换")
	// 转换出的消息依次是补在开头的占位用户消息与这条工具调用消息。
	require.Len(t, claudeRequest.Messages, 2)
	toolUseMessage := claudeRequest.Messages[1]
	assert.Equal(t, "assistant", toolUseMessage.Role)
	blocks, ok := toolUseMessage.Content.([]shared.ClaudeMediaMessage)
	require.True(t, ok, "工具调用消息的内容应是内容块数组")
	require.Len(t, blocks, 1)
	assert.Equal(t, "tool_use", blocks[0].Type)
	assert.Empty(t, blocks[0].Input, "解析不了的参数按空对象转发")
	logtest.AssertFailureLoggedAsError(t, regular, failures, "tool call function arguments is not a map[string]any: not-json")
}
