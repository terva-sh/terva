package modes

import (
	"testing"

	"terva.sh/terva/packages/agent/ctrlproto"
)

// The wire's bounds reach the dialog row, so /config offers "custom…"
// (TKT-01MABQ3RD46KPH282C2BATQYXP).
func TestWireToSettingsItemCarriesTheInput(t *testing.T) {
	it := wireToSettingsItem(ctrlproto.SettingItem{
		Key: "stage_cap.voice", Type: "enum", Value: "2400",
		Options: []ctrlproto.SettingOption{{Value: "0", Label: "1200 (default)"}, {Value: "2400", Label: "2400"}},
		Input:   &ctrlproto.SettingInput{Min: 64, Max: 131072, Unit: "tokens"},
	})
	if it.Input == nil || it.Input.Min != 64 || it.Input.Max != 131072 || it.Input.Unit != "tokens" {
		t.Fatalf("input = %+v", it.Input)
	}
	if it.Choice != 1 {
		t.Errorf("choice = %d, want the current 2400", it.Choice)
	}
	if plain := wireToSettingsItem(ctrlproto.SettingItem{Key: "theme", Type: "enum"}); plain.Input != nil {
		t.Errorf("an enum without bounds got %+v", plain.Input)
	}
}
