package twofacontroller_test

import "testing"

func TestLiveSetup2FAReportsDatabaseErrorWhenPasskeyLookupFails(t *testing.T) {
	bootTwoFAStore(t)
	assertSetup2FAReportsDatabaseErrorWhenPasskeyLookupFails(t)
}

func TestLiveDisable2FAReportsDatabaseErrorWhenBackupCodeLookupFails(t *testing.T) {
	bootTwoFAStore(t)
	assertDisable2FAReportsDatabaseErrorWhenBackupCodeLookupFails(t)
}

func TestLiveVerify2FALoginReportsDatabaseErrorWhenBackupCodeLookupFails(t *testing.T) {
	bootTwoFAStore(t)
	assertVerify2FALoginReportsDatabaseErrorWhenBackupCodeLookupFails(t)
}

func TestLiveGet2FAStatusReportsDatabaseErrorWhenBackupCodeCountFails(t *testing.T) {
	bootTwoFAStore(t)
	assertGet2FAStatusReportsDatabaseErrorWhenBackupCodeCountFails(t)
}
