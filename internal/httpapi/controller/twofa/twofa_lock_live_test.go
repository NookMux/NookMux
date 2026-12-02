package twofacontroller_test

import "testing"

func TestLiveTwoFAEntriesLockOnTheLastAllowedFailure(t *testing.T) {
	bootTwoFAStore(t)
	runTwoFAEntryCases(t, wrongTwoFACodes, assertLocksOnTheLastAllowedFailure)
}

func TestLiveTwoFAEntriesReportDatabaseErrorWhenFailureCountIsNotRecorded(t *testing.T) {
	bootTwoFAStore(t)
	runTwoFAEntryCases(t, wrongTwoFACodes, assertReportsDatabaseErrorWhenFailureCountIsNotRecorded)
}

func TestLiveTwoFAEntriesReportDatabaseErrorWhenUsageIsNotRecorded(t *testing.T) {
	bootTwoFAStore(t)
	runTwoFAEntryCases(t, rightTwoFACodes, assertReportsDatabaseErrorWhenUsageIsNotRecorded)
}
