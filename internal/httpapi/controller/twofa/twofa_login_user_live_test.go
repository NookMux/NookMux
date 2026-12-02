package twofacontroller_test

import "testing"

func TestLiveVerify2FALoginSeparatesMissingUserFromLookupFailure(t *testing.T) {
	bootTwoFAStore(t)
	assertVerify2FALoginSeparatesMissingUserFromLookupFailure(t)
}
