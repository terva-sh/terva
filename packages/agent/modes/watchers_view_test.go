package modes

import (
	"strings"
	"testing"

	"terva.sh/terva/packages/agent/ctrlproto"
)

// /watchers cancel <id> asks the daemon's pane to cancel that watcher.
func TestSlashWatchersCancelsThroughThePane(t *testing.T) {
	fc := newFakeCarrier()
	i := newCtrlprotoTestInteractive()
	i.cfg.Carrier = fc
	i.cfg.CarrierSession = "s1"
	i.slashWatchers([]string{"/watchers", "cancel", "w-0123456789ab"})
	select {
	case a := <-fc.surfActs:
		if a.id != "watchers" || a.action != "action" || a.args["id"] != "cancel:w-0123456789ab" {
			t.Fatalf("the cancel reached the daemon as %+v", a)
		}
	default:
		t.Fatal("the cancel did not reach the daemon")
	}
}

// The panel shows each watcher's rows, and no line for a button.
func TestWidgetLinesFlattenThePane(t *testing.T) {
	got := strings.Join(widgetLines([]ctrlproto.Widget{
		{Type: "group", Label: "w-1  the run ends", Children: []ctrlproto.Widget{
			{Type: "keyvalue", Rows: []ctrlproto.KV{{Key: "command", Value: "gh run list"}}},
			{Type: "note", Text: "next check now"},
			{Type: "action", Label: "Cancel", ActionID: "cancel:w-1"},
		}},
	}, ""), "\n")
	want := "w-1  the run ends\n  command: gh run list\n  next check now"
	if got != want {
		t.Fatalf("lines:\n%s\nwant:\n%s", got, want)
	}
}
