package dbcleanup

import (
	"github.com/NookMux/NookMux/internal/store/channel"
	"strings"
	"testing"
)

func TestChannelValidateSettingsRejectsRemovedMultimodalFields(t *testing.T) {
	tests := []struct {
		name          string
		otherSettings string
		wantContains  string
	}{
		{
			name:          "legacy bool field",
			otherSettings: `{"image_auto_convert_to_url":true}`,
			wantContains:  `image_auto_convert_to_url`,
		},
		{
			name:          "removed third party mode",
			otherSettings: `{"image_auto_convert_to_url_mode":"third_party_model"}`,
			wantContains:  `third_party_model`,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			channel := &channelstore.Channel{OtherSettings: tc.otherSettings}
			err := channel.ValidateSettings()
			if err == nil {
				t.Fatal("expected removed field to be rejected")
			}
			if !strings.Contains(err.Error(), tc.wantContains) {
				t.Fatalf("expected error to contain %q, got %q", tc.wantContains, err.Error())
			}
		})
	}
}
