package passkeycontroller_test

import "testing"

// 在当前库上 Passkey 登录收尾对已被禁用的用户在断言通过签名校验之后回应用户已被禁用，不记系统错误日志。
func TestLivePasskeyLoginFinishRejectsDisabledUserAfterVerification(t *testing.T) {
	bootPasskeyControllerStore(t)
	assertPasskeyLoginFinishRejectsDisabledUserAfterVerification(t)
}

// 在当前库上 Passkey 登录收尾对 userHandle 与凭据所属用户不一致的断言回应用户句柄与凭证不匹配，不记系统错误日志。
func TestLivePasskeyLoginFinishRejectsMismatchingUserHandle(t *testing.T) {
	bootPasskeyControllerStore(t)
	assertPasskeyLoginFinishRejectsMismatchingUserHandle(t)
}

// 在当前库上 Passkey 登录收尾读取凭据所属用户被数据库拒绝时回应数据库错误并留下带原因的系统错误日志。
func TestLivePasskeyLoginFinishSeparatesUserLookupFailureFromSystemFailure(t *testing.T) {
	bootPasskeyControllerStore(t)
	assertPasskeyLoginFinishSeparatesUserLookupFailureFromSystemFailure(t)
}

// 在当前库上 Passkey 登录收尾不会在签名校验之前说明用户已被禁用。
func TestLivePasskeyLoginFinishDoesNotDiscloseDisabledUserBeforeVerification(t *testing.T) {
	bootPasskeyControllerStore(t)
	assertPasskeyLoginFinishDoesNotDiscloseDisabledUserBeforeVerification(t)
}
