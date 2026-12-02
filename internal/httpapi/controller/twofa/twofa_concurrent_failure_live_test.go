package twofacontroller_test

import "testing"

func TestLiveConcurrentTwoFAFailuresStopAtTheLimit(t *testing.T) {
	bootTwoFAStore(t)
	assertConcurrentFailuresStopAtTheLimit(t)
}
