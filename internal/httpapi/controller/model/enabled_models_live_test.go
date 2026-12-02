package modelcontroller_test

import (
	"testing"
)

func TestLiveEnabledModelsRequestListsEnabledModels(t *testing.T) {
	bootModelDBErrorStore(t)
	assertEnabledModelsRequestListsEnabledModels(t)
}

func TestLiveEnabledModelsRequestStopsOnReadFailure(t *testing.T) {
	bootModelDBErrorStore(t)
	assertEnabledModelsRequestStopsOnReadFailure(t)
}
