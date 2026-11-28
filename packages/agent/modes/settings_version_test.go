package modes

import (
	"strings"
	"testing"

	"terva.sh/terva/packages/agent/modes/dialogs"
)

// /settings shows the version the binary was started with, so a person who
// files a bug copies it from the pane they already have open.
func TestSettingsShowsTheRunningVersion(t *testing.T) {
	i := newCtrlprotoTestInteractive()
	i.settingsDialog = dialogs.NewSettingsDialog()
	i.cfg.Version = "0.142.1 (abc1234, 2026-11-19)"

	i.openSettingsDialog()
	if !i.settingsDialog.Active() {
		t.Fatal("/settings did not open")
	}
	got := strings.Join(i.settingsDialog.Render(i.cfg.Theme, 100), "\n")
	if !strings.Contains(got, "0.142.1 (abc1234, 2026-11-19)") {
		t.Fatalf("/settings shows no running version:\n%s", got)
	}
}
