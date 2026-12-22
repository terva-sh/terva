package dialogs

import (
	"strings"
	"testing"

	"terva.sh/terva/packages/tui"
)

// An item with an input gets a "custom…" row after its options, and the row
// opens a one-line entry checked against the bounds
// (TKT-01MABQ3RD46KPH282C2BATQYXP).
func capDialog(t *testing.T) *SettingsDialog {
	t.Helper()
	d := NewSettingsDialog()
	d.Open(nil, []SettingsItem{{
		Key: "stage_cap.suggest", Label: "Suggest a reply: length",
		Options: []SettingsOption{{Value: "0", Label: "1200 (default)"}, {Value: "4800", Label: "4800"}},
		Input:   &SettingsInput{Min: 64, Max: 131072, Unit: "tokens"},
	}})
	d.HandleKey(key(tui.KeyEnter)) // open the option list
	return d
}

func typeDigits(d *SettingsDialog, s string) {
	for _, r := range s {
		d.HandleKey(tui.Key{Kind: tui.KeyRune, Rune: r})
	}
}

func TestSettingsCustomRowSendsATypedValue(t *testing.T) {
	d := capDialog(t)
	d.HandleKey(key(tui.KeyEnd))
	if !strings.Contains(strings.Join(d.Render(tui.Dark, 80), "\n"), "custom… (64 to 131072 tokens)") {
		t.Fatalf("no custom row:\n%s", strings.Join(d.Render(tui.Dark, 80), "\n"))
	}
	d.HandleKey(key(tui.KeyEnter)) // open the entry
	typeDigits(d, "6x55a36")       // only digits go in
	d.HandleKey(key(tui.KeyBackspace))
	typeDigits(d, "6")
	act := d.HandleKey(key(tui.KeyEnter))
	if !act.Toggle || !act.Enum || act.Key != "stage_cap.suggest" || act.StringValue != "65536" {
		t.Fatalf("action = %+v, want stage_cap.suggest=65536", act)
	}
	if d.typing || d.selecting {
		t.Error("the entry stayed open after a value was sent")
	}
}

func TestSettingsCustomRowRefusesAValueOutsideTheBounds(t *testing.T) {
	d := capDialog(t)
	d.HandleKey(key(tui.KeyEnd))
	d.HandleKey(key(tui.KeyEnter))
	for _, bad := range []string{"10", "131073", ""} {
		d.typed = ""
		typeDigits(d, bad)
		if act := d.HandleKey(key(tui.KeyEnter)); act.Toggle {
			t.Errorf("%q was sent: %+v", bad, act)
		}
		if !strings.Contains(strings.Join(d.Render(tui.Dark, 80), "\n"), "from 64 to 131072") {
			t.Errorf("%q: no reason shown", bad)
		}
	}
	// Esc goes back to the options, not out of the dialog.
	d.HandleKey(key(tui.KeyEsc))
	if d.typing || !d.selecting {
		t.Errorf("esc: typing=%v selecting=%v, want the option list", d.typing, d.selecting)
	}
}

func TestSettingsItemWithoutInputHasNoCustomRow(t *testing.T) {
	d := NewSettingsDialog()
	d.Open(nil, []SettingsItem{{Key: "theme", Label: "Theme", Options: []SettingsOption{{Value: "a", Label: "a"}, {Value: "b", Label: "b"}}}})
	d.HandleKey(key(tui.KeyEnter))
	d.HandleKey(key(tui.KeyEnd))
	if act := d.HandleKey(key(tui.KeyEnter)); act.StringValue != "b" || d.typing {
		t.Errorf("End+Enter = %+v typing=%v, want the last option", act, d.typing)
	}
	if strings.Contains(strings.Join(d.Render(tui.Dark, 80), "\n"), "custom…") {
		t.Error("a fixed list showed a custom row")
	}
}
