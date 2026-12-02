package passkeycontroller_test

import "testing"

// 在当前库上 Passkey 安全验证收尾把「断言里的凭证没有登记」与「断言没有通过校验」分开回应。
func TestLivePasskeyVerifyFinishSeparatesUnknownCredentialFromRejectedAssertion(t *testing.T) {
	bootPasskeyControllerStore(t)
	assertPasskeyVerifyFinishSeparatesUnknownCredentialFromRejectedAssertion(t)
}

// 在当前库上凭据所属的用户已不存在时 Passkey 登录收尾回应用户信息获取失败，不回应数据库错误。
func TestLivePasskeyLoginFinishReportsMissingUserAfterFindingCredential(t *testing.T) {
	bootPasskeyControllerStore(t)
	assertPasskeyLoginFinishReportsMissingUserAfterFindingCredential(t)
}

// 在当前库上登录用户的 Passkey 入口读取会话里的用户被数据库拒绝时回应数据库错误，不按未登录回应。
func TestLivePasskeyEntriesSeparateSessionUserLookupFailureFromRejection(t *testing.T) {
	bootPasskeyControllerStore(t)
	assertPasskeyEntriesSeparateSessionUserLookupFailureFromRejection(t)
}

// 在当前库上会话里的用户已不存在时 Passkey 入口回应用户信息获取失败，不回应数据库错误。
func TestLivePasskeyEntriesSeparateMissingUserFromDatabaseError(t *testing.T) {
	bootPasskeyControllerStore(t)
	assertPasskeyEntriesSeparateMissingUserFromDatabaseError(t)
}

// 在当前库上解绑与修改 Passkey 把「凭据不存在」与「查询凭据被数据库拒绝」分开回应。
func TestLivePasskeyManagementSeparatesMissingCredentialFromDatabaseError(t *testing.T) {
	bootPasskeyControllerStore(t)
	assertPasskeyManagementSeparatesMissingCredentialFromDatabaseError(t)
}

// 在当前库上管理员重置 Passkey 把「目标用户不存在」与「读取用户被数据库拒绝」分开回应。
func TestLiveAdminResetPasskeySeparatesMissingUserFromDatabaseError(t *testing.T) {
	bootPasskeyControllerStore(t)
	assertAdminResetPasskeySeparatesMissingUserFromDatabaseError(t)
}
