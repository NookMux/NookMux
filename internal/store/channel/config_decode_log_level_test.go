package channelstore

import (
	"testing"

	"github.com/NookMux/NookMux/internal/common/logtest"
	"github.com/NookMux/NookMux/pkg/jsonx"
	"github.com/stretchr/testify/require"
)

// TestChannelConfigDecodeFailuresLoggedAsError 渠道的 JSON 配置列（other_info、请求参数覆写、请求头覆写）不是
// 合法的 JSON：读取时按空配置返回，解析失败的原因连同渠道主键记入系统错误日志。
func TestChannelConfigDecodeFailuresLoggedAsError(t *testing.T) {
	var raw map[string]any
	cause := jsonx.UnmarshalJsonStr(corruptSettingJSON, &raw)
	require.Error(t, cause, "准备解析不了的渠道配置")

	channel := &Channel{
		Id:             41,
		Name:           "corrupt-config",
		OtherInfo:      corruptSettingJSON,
		ParamOverride:  channelCacheTestStringPtr(corruptSettingJSON),
		HeaderOverride: channelCacheTestStringPtr(corruptSettingJSON),
	}

	cases := []struct {
		name string
		call func() map[string]any
		want string // 应记入系统错误日志的失败原因
	}{
		{
			name: "渠道附加信息",
			call: channel.GetOtherInfo,
			want: "failed to unmarshal other info: channel_id=41, tag=, name=corrupt-config, error=" + cause.Error(),
		},
		{
			name: "请求参数覆写",
			call: channel.GetParamOverride,
			want: "failed to unmarshal param override: channel_id=41, error=" + cause.Error(),
		},
		{
			name: "请求头覆写",
			call: channel.GetHeaderOverride,
			want: "failed to unmarshal header override: channel_id=41, error=" + cause.Error(),
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			regular, failures := logtest.CaptureSysWriters(t)

			config := tc.call()

			require.Empty(t, config, "配置解析失败时应按空配置返回")
			logtest.AssertFailureLoggedAsError(t, regular, failures, tc.want)
		})
	}
}
