package checkinstore_test

import "testing"

func TestLiveCheckinCacheSyncFailureIsLogged(t *testing.T) {
	const award = 5000
	bootCheckin(t, award)
	assertCheckinCacheSyncFailureIsLogged(t)
}
