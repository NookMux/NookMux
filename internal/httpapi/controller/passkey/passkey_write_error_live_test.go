package passkeycontroller_test

import "testing"

// 在当前库上写入 Passkey 凭据出错时入口回应数据库错误，系统错误日志带存储层返回的原因。
func TestLivePasskeyEntriesReportTheCauseWhenWritingCredentialsFails(t *testing.T) {
	bootPasskeyControllerStore(t)
	t.Run("注册收尾", assertPasskeyRegisterFinishReportsTheWriteCause)
	t.Run("登录收尾", assertPasskeyLoginFinishReportsTheWriteCause)
}
