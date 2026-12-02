package userstore_test

import "testing"

// 在当前库上 BumpAuthVersionTx 只跟着外层事务生效。
func TestLiveBumpAuthVersionTxFollowsTheEnclosingTransaction(t *testing.T) {
	bootUserErrorStore(t)
	assertBumpAuthVersionTxFollowsTheEnclosingTransaction(t)
}

// 在当前库上事务内变更登录凭证与递增凭证版本号同成同败。
func TestLiveCredentialChangeAndAuthVersionShareTheTransaction(t *testing.T) {
	bootUserErrorStore(t)
	assertCredentialChangeAndAuthVersionShareTheTransaction(t)
}

// 在当前库上按邮箱重置口令与递增凭证版本号同成同败。
func TestLiveResetUserPasswordByEmailStopsOnFailure(t *testing.T) {
	bootUserErrorStore(t)
	assertResetUserPasswordByEmailStopsOnFailure(t)
}
