package dialogs

import (
	"testing"

	"terva.sh/terva/packages/agent/modelreg"
	"terva.sh/terva/packages/provider"
	"terva.sh/terva/packages/tui"
)

// ctrl+r asks the host to re-list the provider under the cursor, and in the
// model stage the provider in scope. The ★ favorites row spans every
// provider, so it asks for all of them with the empty name. The dialog stays
// open in every case: the new rows arrive through the catalog revision.
func TestModelDialogCtrlRRefreshesTheProviderInFocus(t *testing.T) {
	modelreg.ResetCatalogLayers()
	defer modelreg.ResetCatalogLayers()
	modelreg.SetUserModels([]provider.Model{
		{Provider: "alpha", ID: "a-1"}, {Provider: "beta", ID: "b-1"},
	})
	d := NewModelDialog()
	d.Open("", []string{"alpha", "beta"}, []string{"beta/b-1"}, nil)
	ctrlR := tui.Key{Kind: tui.KeyCtrlR}

	if act := d.HandleKey(ctrlR); !act.Refresh || act.Provider != "" {
		t.Fatalf("ctrl+r on ★ favorites = %+v, want a refresh of every provider", act)
	}
	d.HandleKey(tui.Key{Kind: tui.KeyDown}) // alpha
	if act := d.HandleKey(ctrlR); !act.Refresh || act.Provider != "alpha" {
		t.Fatalf("ctrl+r on alpha = %+v, want a refresh of alpha", act)
	}

	d.HandleKey(tui.Key{Kind: tui.KeyEnter}) // into alpha's models
	if act := d.HandleKey(ctrlR); !act.Refresh || act.Provider != "alpha" {
		t.Fatalf("ctrl+r in alpha's models = %+v, want a refresh of alpha", act)
	}
	if !d.Active() || d.stage != stageModel {
		t.Fatal("ctrl+r closed the picker or left the model stage")
	}

	// New rows land without a reopen. This is the half the host relies on.
	modelreg.SetUserModels([]provider.Model{
		{Provider: "alpha", ID: "a-1"}, {Provider: "alpha", ID: "a-2"}, {Provider: "beta", ID: "b-1"},
	})
	d.Render(tui.Dark, 100)
	if len(d.p.all) != 2 {
		t.Fatalf("after the catalog grew, alpha's list holds %d models, want 2", len(d.p.all))
	}
}
