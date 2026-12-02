package userstore

import (
	"testing"

	"github.com/NookMux/NookMux/internal/common/logtest"
	"github.com/NookMux/NookMux/internal/domain/shared"
	"github.com/NookMux/NookMux/pkg/jsonx"
	"github.com/stretchr/testify/require"
)

// corruptSettingJSON 是无法解析成用户设置的 JSON 文本。
const corruptSettingJSON = "{not json"

// settingDecodeFailure 给出 corruptSettingJSON 解析成用户设置时的失败原因，数据本身须解析不了。
func settingDecodeFailure(t *testing.T) error {
	t.Helper()

	var setting shared.UserSetting
	err := jsonx.UnmarshalJsonStr(corruptSettingJSON, &setting)
	require.Error(t, err, "准备解析不了的用户设置")
	return err
}

// TestUserGetSettingLogsDecodeFailureAsError 用户的 setting 不是合法的 JSON：GetSetting 按空设置返回，解析失败的原因
// 记入系统错误日志。
func TestUserGetSettingLogsDecodeFailureAsError(t *testing.T) {
	regular, failures := logtest.CaptureSysWriters(t)
	user := &User{Setting: corruptSettingJSON}

	setting := user.GetSetting()

	require.Equal(t, shared.UserSetting{}, setting, "setting 解析失败时应按空设置返回")
	logtest.AssertFailureLoggedAsError(t, regular, failures, "failed to unmarshal setting: "+settingDecodeFailure(t).Error())
}

// TestUserBaseGetSettingLogsDecodeFailureAsError 用户缓存快照里的 setting 不是合法的 JSON：GetSetting 按空设置返回，
// 解析失败的原因记入系统错误日志。
func TestUserBaseGetSettingLogsDecodeFailureAsError(t *testing.T) {
	regular, failures := logtest.CaptureSysWriters(t)
	base := &UserBase{Setting: corruptSettingJSON}

	setting := base.GetSetting()

	require.Equal(t, shared.UserSetting{}, setting, "setting 解析失败时应按空设置返回")
	logtest.AssertFailureLoggedAsError(t, regular, failures, "failed to unmarshal setting: "+settingDecodeFailure(t).Error())
}
