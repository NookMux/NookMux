package secureverificationcontroller_test

import "testing"

func TestLiveUniversalVerifyAcceptsTheRightTwoFACode(t *testing.T) {
	bootUniversalVerifyStore(t)
	for _, history := range verifyTwoFAHistories {
		for _, code := range verifyTwoFACodes {
			t.Run(history.name+"/"+code.name, func(t *testing.T) {
				assertUniversalVerifyAcceptsTheRightCode(t, history, code)
			})
		}
	}
}
