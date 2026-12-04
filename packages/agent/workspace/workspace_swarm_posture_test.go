package workspace

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"terva.sh/terva/packages/agent/tools"
)

// A session whose prompt holds the orchestrator text reports the posture: in
// the text and the details of status.get, and as a read-only item of its
// settings surface, which the TUI badge and the web panel read. The surface
// refuses a change.
func TestASessionShowsItsOrchestratorPosture(t *testing.T) {
	w, s := advisorSession(t, `{"auto_swarm_enabled": true, "swarm_posture": "orchestrator"}`)

	res, err := w.SessionStatus(context.Background(), s.id)
	if err != nil {
		t.Fatalf("SessionStatus: %v", err)
	}
	if !strings.Contains(res.Text, "swarm posture: orchestrator") {
		t.Errorf("the status report does not name the posture:\n%s", res.Text)
	}
	var d struct {
		SwarmPosture *string `json:"swarm_posture"`
	}
	if err := json.Unmarshal(res.Details, &d); err != nil || d.SwarmPosture == nil || *d.SwarmPosture != "orchestrator" {
		t.Errorf("details swarm_posture = %v (%v), want orchestrator: %s", d.SwarmPosture, err, res.Details)
	}

	it, ok := settingsItem(s.settingsView(), "swarm_posture")
	if !ok {
		t.Fatal("the settings surface has no swarm_posture item")
	}
	if it.Value != "orchestrator" || len(it.Options) != 1 {
		t.Errorf("swarm_posture item = %q with options %v, want orchestrator alone", it.Value, it.Options)
	}
	err = s.settingsAction("set", map[string]string{"key": "swarm_posture", "value": "parallel"})
	if err == nil || !strings.Contains(err.Error(), "user config.json") {
		t.Fatalf("a change of the posture from the surface gave %v, want a refusal that names the user file", err)
	}
}

// A session on the parallel default, and one with auto-swarm off, show no
// posture: the status line is absent, the details key is empty, and the
// settings surface has no item.
func TestASessionOnTheParallelDefaultShowsNoPosture(t *testing.T) {
	for _, c := range []struct{ name, config string }{
		{"parallel", `{"auto_swarm_enabled": true}`},
		{"auto-swarm off", `{"auto_swarm_enabled": false, "swarm_posture": "orchestrator"}`},
	} {
		t.Run(c.name, func(t *testing.T) {
			w, s := advisorSession(t, c.config)
			res, err := w.SessionStatus(context.Background(), s.id)
			if err != nil {
				t.Fatalf("SessionStatus: %v", err)
			}
			if strings.Contains(res.Text, "swarm posture") {
				t.Errorf("the status report names a posture:\n%s", res.Text)
			}
			if !strings.Contains(string(res.Details), `"swarm_posture":""`) {
				t.Errorf("details want an empty swarm_posture key: %s", res.Details)
			}
			if it, ok := settingsItem(s.settingsView(), "swarm_posture"); ok {
				t.Errorf("the settings surface shows a posture item: %+v", it)
			}
		})
	}
}

// A session under the delegate posture shows it, and its spawn tool and its
// status report take cheap for a spawn with no tier when the user set no
// default. A default the user set wins. An orchestrator session keeps no
// fallback, so the measured baseline does not move.
func TestADelegateSessionFallsBackToCheap(t *testing.T) {
	for _, c := range []struct{ name, config, posture, want string }{
		{"delegate", `{"auto_swarm_enabled": true, "swarm_posture": "delegate"}`, "delegate", "cheap"},
		{"delegate with a default", `{"auto_swarm_enabled": true, "swarm_posture": "delegate", "swarm_default_tier": "weak"}`, "delegate", "weak"},
		{"orchestrator", `{"auto_swarm_enabled": true, "swarm_posture": "orchestrator"}`, "orchestrator", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			w, s := advisorSession(t, c.config)
			res, err := w.SessionStatus(context.Background(), s.id)
			if err != nil {
				t.Fatalf("SessionStatus: %v", err)
			}
			if !strings.Contains(res.Text, "swarm posture: "+c.posture) {
				t.Errorf("the status report does not name the %s posture:\n%s", c.posture, res.Text)
			}
			tl, ok := s.agent.LookupTool("swarm_spawn")
			if !ok {
				t.Fatal("the session has no swarm_spawn")
			}
			spawn := tl.(*tools.SwarmSpawnTool)
			if got := spawn.DefaultTier(); got != c.want {
				t.Errorf("spawn default tier = %q, want %q", got, c.want)
			}
			var d struct {
				SwarmDefaultTier string `json:"swarm_default_tier"`
			}
			if err := json.Unmarshal(res.Details, &d); err != nil || d.SwarmDefaultTier != c.want {
				t.Errorf("status default tier = %q (%v), want %q", d.SwarmDefaultTier, err, c.want)
			}
		})
	}
}
