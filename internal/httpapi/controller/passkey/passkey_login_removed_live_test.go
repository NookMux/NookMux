package passkeycontroller_test

import "testing"

func TestLivePasskeyLoginFinishRejectsTheRemovedCredential(t *testing.T) {
	bootPasskeyControllerStore(t)
	t.Run("两次读取之间", func(t *testing.T) { assertPasskeyLoginFinishRejectsTheRemovedCredential(t, 1) })
	t.Run("读回之后写入之前", func(t *testing.T) { assertPasskeyLoginFinishRejectsTheRemovedCredential(t, 2) })
}

func TestLivePasskeyLoginFinishSeparatesUnknownCredentialFromLookupFailure(t *testing.T) {
	bootPasskeyControllerStore(t)
	assertPasskeyLoginFinishSeparatesUnknownCredentialFromLookupFailure(t)
}
