package secureverificationcontroller_test

import "testing"

func TestLiveUniversalVerifyReturnsDatabaseErrorWhenPasskeyLookupFails(t *testing.T) {
	bootUniversalVerifyStore(t)
	assertUniversalVerifyReturnsDatabaseErrorWhenPasskeyLookupFails(t)
}

func TestLiveUniversalVerifyPasswordIgnoresPasskeyTable(t *testing.T) {
	bootUniversalVerifyStore(t)
	assertUniversalVerifyPasswordIgnoresPasskeyTable(t)
}

func TestLiveUniversalVerifyReturnsDatabaseErrorWhenBackupCodeLookupFails(t *testing.T) {
	bootUniversalVerifyStore(t)
	assertUniversalVerifyReturnsDatabaseErrorWhenBackupCodeLookupFails(t)
}
