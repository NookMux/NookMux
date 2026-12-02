package twofacontroller_test

import "testing"

func TestLiveTwoFAEntriesAcceptTheRightCode(t *testing.T) {
	bootTwoFAStore(t)
	runTwoFAHistoryCases(t, assertTwoFAEntryAcceptsTheRightCode)
}
