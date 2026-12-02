package secureverificationcontroller_test

import "testing"

func TestLiveUniversalVerifyLocksOnTheLastAllowedFailure(t *testing.T) {
	bootUniversalVerifyStore(t)
	runVerifyTwoFACodeCases(t, assertUniversalVerifyLocksOnTheLastAllowedFailure)
}

func TestLiveUniversalVerifyReportsDatabaseErrorWhenFailureCountIsNotRecorded(t *testing.T) {
	bootUniversalVerifyStore(t)
	runVerifyTwoFACodeCases(t, assertUniversalVerifyReportsDatabaseErrorWhenFailureCountIsNotRecorded)
}

func TestLiveUniversalVerifyReportsDatabaseErrorWhenUsageIsNotRecorded(t *testing.T) {
	bootUniversalVerifyStore(t)
	runVerifyTwoFACodeCases(t, assertUniversalVerifyReportsDatabaseErrorWhenUsageIsNotRecorded)
}
