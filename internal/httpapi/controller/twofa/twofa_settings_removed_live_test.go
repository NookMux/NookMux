package twofacontroller_test

import "testing"

func TestLiveTwoFAEntriesLeaveRemovedSettingsDeleted(t *testing.T) {
	bootTwoFAStore(t)
	runTwoFAWriteCases(t, assertTwoFAEntryLeavesRemovedSettingsDeleted)
}
