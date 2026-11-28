package dialogs

import (
	"strings"
	"testing"

	"terva.sh/terva/packages/agent/modelreg"
	"terva.sh/terva/packages/provider"
	"terva.sh/terva/packages/tui"
)

func openRescueForTest(t *testing.T) *RescueDialog {
	t.Helper()
	modelreg.ResetCatalogLayers()
	t.Cleanup(modelreg.ResetCatalogLayers)
	modelreg.SetUserModels([]provider.Model{
		{Provider: "alpha", ID: "a-1"}, {Provider: "alpha", ID: "a-2"},
		{Provider: "beta", ID: "b-1"},
	})
	d := NewRescueDialog()
	d.Open("a-1", []string{"alpha", "beta"}, "alpha", "a-1", "rate limited", "do the thing")
	return d
}

// A transient failure is often fixed by sending the same turn again, so the
// picker opens on a row that retries the failed pair, and enter takes it.
func TestRescueDialogRetryRowSendsTheFailedPair(t *testing.T) {
	d := openRescueForTest(t)

	if got := strings.Join(d.Render(tui.Theme{}, 80), "\n"); !strings.Contains(got, "alpha/a-1") {
		t.Fatalf("rescue picker shows no retry row for alpha/a-1:\n%s", got)
	}
	act := d.HandleKey(tui.Key{Kind: tui.KeyEnter})
	if !act.Select || !act.Retry {
		t.Fatalf("enter on the first row should retry, got %+v", act)
	}
	if act.Provider != "alpha" || act.Model != "a-1" || act.Prompt != "do the thing" {
		t.Fatalf("retry row sent %s/%s %q, want alpha/a-1 \"do the thing\"", act.Provider, act.Model, act.Prompt)
	}
}

// The other rows still offer the remaining models, and the failed pair is not
// one of them.
func TestRescueDialogOtherRowsOfferRemainingModels(t *testing.T) {
	d := openRescueForTest(t)

	for _, m := range d.p.all {
		if m.Provider == "alpha" && m.ID == "a-1" {
			t.Fatal("the failed pair belongs to the retry row, not the model list")
		}
	}
	if len(d.p.all) != 2 {
		t.Fatalf("model list = %d rows, want the 2 remaining models", len(d.p.all))
	}
	d.HandleKey(tui.Key{Kind: tui.KeyDown})
	act := d.HandleKey(tui.Key{Kind: tui.KeyEnter})
	if !act.Select || act.Retry {
		t.Fatalf("enter on a model row should switch, not retry: %+v", act)
	}
	if act.Provider != "alpha" || act.Model != "a-2" {
		t.Fatalf("first model row sent %s/%s, want alpha/a-2", act.Provider, act.Model)
	}
}

// Up from the top model row returns to the retry row.
func TestRescueDialogUpReturnsToRetryRow(t *testing.T) {
	d := openRescueForTest(t)

	d.HandleKey(tui.Key{Kind: tui.KeyDown})
	d.HandleKey(tui.Key{Kind: tui.KeyUp})
	if act := d.HandleKey(tui.Key{Kind: tui.KeyEnter}); !act.Retry {
		t.Fatalf("up from the top model row should land on the retry row, got %+v", act)
	}
}

// A filter searches the other models, so typing hides the retry row and enter
// picks the match.
func TestRescueDialogFilterLeavesRetryRow(t *testing.T) {
	d := openRescueForTest(t)

	d.HandleKey(tui.Key{Kind: tui.KeyRune, Rune: 'b'})
	if got := strings.Join(d.Render(tui.Theme{}, 80), "\n"); strings.Contains(got, "↻") {
		t.Fatalf("a filter should hide the retry row:\n%s", got)
	}
	act := d.HandleKey(tui.Key{Kind: tui.KeyEnter})
	if act.Retry || act.Provider != "beta" || act.Model != "b-1" {
		t.Fatalf("enter under a filter sent %+v, want beta/b-1", act)
	}
}
