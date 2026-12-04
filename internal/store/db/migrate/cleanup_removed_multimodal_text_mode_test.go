package dbmigrate

import (
	"testing"

	"github.com/NookMux/NookMux/pkg/jsonx"
)

func TestNormalizeRemovedMultimodalChannelOtherSettingsJSON(t *testing.T) {
	raw := `{"claude_beta_query":true,"image_auto_convert_to_url":true,"image_auto_convert_to_url_mode":"third_party_model"}`

	normalized, changed, err := normalizeRemovedMultimodalChannelOtherSettingsJSON(raw)
	if err != nil {
		t.Fatalf("expected err=nil, got %v", err)
	}
	if !changed {
		t.Fatal("expected changed=true")
	}

	var got map[string]interface{}
	if err := jsonx.Unmarshal([]byte(normalized), &got); err != nil {
		t.Fatalf("expected normalized JSON to be valid, got %v", err)
	}
	if got["image_auto_convert_to_url_mode"] != "mcp" {
		t.Fatalf("expected image_auto_convert_to_url_mode=mcp, got %#v", got["image_auto_convert_to_url_mode"])
	}
	if _, ok := got["image_auto_convert_to_url"]; ok {
		t.Fatalf("expected legacy image_auto_convert_to_url to be removed, got %#v", got)
	}
	if got["claude_beta_query"] != true {
		t.Fatalf("expected unrelated settings to be preserved, got %#v", got)
	}
}

func TestNormalizeRemovedMultimodalChannelOtherSettingsJSONRejectsInvalidType(t *testing.T) {
	_, _, err := normalizeRemovedMultimodalChannelOtherSettingsJSON(`{"image_auto_convert_to_url_mode":123}`)
	if err == nil {
		t.Fatal("expected invalid mode type to fail")
	}
}
