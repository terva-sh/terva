package dialogs

import (
	"strings"
	"testing"

	"terva.sh/terva/packages/tui"
)

func renderedText(lines []string) string {
	return ansiRE.ReplaceAllString(strings.Join(lines, "\n"), "")
}

// A person who files a bug reads the version off the settings view, at both
// levels, without a scroll and without a keypress.
func TestSettingsDialogShowsTheVersion(t *testing.T) {
	d := NewSettingsDialog()
	d.Version = "0.142.1 (abc1234, 2026-11-19)"
	d.Open(
		[]SettingsGroup{{ID: "a", Label: "Alpha"}, {ID: "b", Label: "Beta"}},
		[]SettingsItem{{Key: "x", Label: "X", Group: "a"}, {Key: "y", Label: "Y", Group: "b"}},
	)

	want := "version: 0.142.1 (abc1234, 2026-11-19)"
	if got := renderedText(d.Render(tui.Dark, 80)); !strings.Contains(got, want) {
		t.Fatalf("category level shows no %q:\n%s", want, got)
	}
	d.HandleKey(tui.Key{Kind: tui.KeyEnter})
	if got := renderedText(d.Render(tui.Dark, 80)); !strings.Contains(got, want) {
		t.Fatalf("item level shows no %q:\n%s", want, got)
	}
}

// A dev build carries the 0.0.0 sentinel. The row shows it rather than
// hiding, because "this is an unstamped build" is the answer a bug report
// needs.
func TestSettingsDialogShowsADevBuildVersion(t *testing.T) {
	for _, v := range []string{"0.0.0", ""} {
		d := NewSettingsDialog()
		d.Version = v
		d.Open(nil, []SettingsItem{{Key: "x", Label: "X"}})
		if got := renderedText(d.Render(tui.Dark, 80)); !strings.Contains(got, "version: 0.0.0") {
			t.Fatalf("Version %q: settings shows no dev version:\n%s", v, got)
		}
	}
}
