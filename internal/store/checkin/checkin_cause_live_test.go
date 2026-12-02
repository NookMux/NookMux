package checkinstore_test

import "testing"

func TestLiveCheckinErrorsCarryCause(t *testing.T) {
	const award = 5000
	bootCheckin(t, award)
	assertCheckinErrorsCarryCause(t)
}
