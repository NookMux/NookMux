package checkinstore_test

import (
	"testing"
)

func TestLiveCheckinStatsReportQueryFailure(t *testing.T) {
	const award = 5000
	bootCheckin(t, award)
	assertCheckinStatsReportQueryFailure(t, award)
}
