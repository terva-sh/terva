package dialogs

import (
	"errors"
	"strings"
	"testing"
	"time"

	"terva.sh/terva/packages/agent/swarm"
	"terva.sh/terva/packages/provider"
	"terva.sh/terva/packages/tui"
)

// pickFake puts one selectable model under the picker's cursor, as the spawn
// picker test does, so a test needs no provider catalog.
func pickFake(d *SwarmDialog, prov, id string) {
	d.modelPicker.stage = stageModel
	d.modelPicker.single = true
	d.modelPicker.p.all = []provider.Model{{Provider: prov, ID: id}}
	d.modelPicker.p.view = d.modelPicker.p.all
	d.modelPicker.p.cursor = 0
}

// 'm' opens the model picker for the selected agent, and a selection hands
// that agent's id and the chosen model to the remodel callback. The dialog
// returns to the list, not to the spawn editor.
func TestSwarmDialogMKeyMovesTheSelectedAgent(t *testing.T) {
	rows := []swarm.AgentSnapshot{
		{ID: "first", Status: swarm.StatusRunning, Started: time.Now(), Model: "claude-opus-5-5"},
		{ID: "limited", Status: swarm.StatusRunning, Started: time.Now(), Model: "claude-opus-5-5"},
	}
	var gotID, gotModel, gotProv string
	d := NewSwarmDialog()
	d.SetRemodel(func(id, model, prov string) error { gotID, gotModel, gotProv = id, model, prov; return nil })
	d.Open(staticSnapshots(rows...), nil, nil, nil, nil, nil, "")
	d.HandleKey(tui.Key{Kind: tui.KeyDown})
	d.HandleKey(tui.Key{Kind: tui.KeyRune, Rune: 'm'})
	if !d.pickingModel || d.remodelTargetID != "limited" {
		t.Fatalf("picking %v for %q, want the picker for limited", d.pickingModel, d.remodelTargetID)
	}
	if out := strings.Join(d.Render(tui.Theme{}, 100), "\n"); !strings.Contains(out, "select a model for limited") {
		t.Errorf("picker hint does not name the agent:\n%s", out)
	}

	// The cursor moving under the picker must not move the change elsewhere.
	d.cursor = 0
	pickFake(d, "openai", "gpt-5")
	_, msg, errMsg := d.HandleKey(tui.Key{Kind: tui.KeyEnter})
	if errMsg != "" {
		t.Fatalf("err: %s", errMsg)
	}
	if gotID != "limited" || gotModel != "gpt-5" || gotProv != "openai" {
		t.Errorf("remodel got (%q,%q,%q), want (limited, gpt-5, openai)", gotID, gotModel, gotProv)
	}
	if !strings.Contains(msg, "limited") || !strings.Contains(msg, "gpt-5") {
		t.Errorf("status %q does not name the agent and the model", msg)
	}
	if d.pickingModel || d.spawning || d.remodelTargetID != "" {
		t.Errorf("after the pick: picking %v spawning %v target %q, want the list", d.pickingModel, d.spawning, d.remodelTargetID)
	}
}

// Esc leaves the agent alone, and a refused change reaches the status bar.
func TestSwarmDialogModelPickerCancelAndRefusal(t *testing.T) {
	rows := []swarm.AgentSnapshot{{ID: "a1", Status: swarm.StatusFailed, Started: time.Now()}}
	calls := 0
	d := NewSwarmDialog()
	d.SetRemodel(func(string, string, string) error { calls++; return errors.New("cannot run it") })
	d.Open(staticSnapshots(rows...), nil, nil, nil, nil, nil, "")

	d.HandleKey(tui.Key{Kind: tui.KeyRune, Rune: 'm'})
	d.HandleKey(tui.Key{Kind: tui.KeyEsc})
	if calls != 0 || d.pickingModel || d.spawning {
		t.Fatalf("esc: calls %d picking %v spawning %v, want no change and the list", calls, d.pickingModel, d.spawning)
	}

	d.HandleKey(tui.Key{Kind: tui.KeyRune, Rune: 'm'})
	pickFake(d, "openai", "gpt-5")
	_, _, errMsg := d.HandleKey(tui.Key{Kind: tui.KeyEnter})
	if calls != 1 || !strings.Contains(errMsg, "cannot run it") {
		t.Errorf("refusal: calls %d err %q", calls, errMsg)
	}
}

// Without a remodel callback the key does nothing, and PickModelFor says so.
func TestSwarmDialogModelKeyNeedsACallback(t *testing.T) {
	rows := []swarm.AgentSnapshot{{ID: "a1", Status: swarm.StatusRunning, Started: time.Now()}}
	d := NewSwarmDialog()
	d.Open(staticSnapshots(rows...), nil, nil, nil, nil, nil, "")
	d.HandleKey(tui.Key{Kind: tui.KeyRune, Rune: 'm'})
	if d.pickingModel {
		t.Error("'m' opened a picker with no remodel callback")
	}
	if d.PickModelFor("a1") {
		t.Error("PickModelFor reported a picker with no remodel callback")
	}
	d.SetRemodel(func(string, string, string) error { return nil })
	if d.PickModelFor("nobody") {
		t.Error("PickModelFor matched an unknown id")
	}
	if !d.PickModelFor("a1") || d.remodelTargetID != "a1" {
		t.Error("PickModelFor did not open the picker for a1")
	}
}

// A failed agent's prompt hint offers the model change, since a model is a
// common reason to fail.
func TestFailedAgentHintOffersTheModelChange(t *testing.T) {
	if got := promptDisabledHint(swarm.StatusFailed); !strings.Contains(got, "m to resume on another model") {
		t.Errorf("hint %q does not offer the model change", got)
	}
}
