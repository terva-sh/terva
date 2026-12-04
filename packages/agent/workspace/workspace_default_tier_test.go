package workspace

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"terva.sh/terva/packages/agent/config"
	"terva.sh/terva/packages/agent/tools"
)

// A session that the workspace builds holds both readers of the default tier,
// and both read the setting at the call. The spawn tool and the status report
// then agree, and a change in settings needs no new session.
//
// 🔑 The readers are asked through the session's own registry. A fix that
// keeps the functions and stops wiring them fails here.
func TestASessionReadsTheDefaultTierAtEachCall(t *testing.T) {
	w, s := trustSession(t)

	tl, ok := s.agent.LookupTool("swarm_spawn")
	if !ok {
		t.Fatal("swarm_spawn is not in the agent's registry")
	}
	spawn, ok := tl.(*tools.SwarmSpawnTool)
	if !ok {
		t.Fatalf("swarm_spawn is %T, want *tools.SwarmSpawnTool", tl)
	}
	if spawn.DefaultTier == nil {
		t.Fatal("swarm_spawn has no default-tier reader, so swarm_default_tier reaches no spawn")
	}

	report := func() (string, string) {
		t.Helper()
		res, err := w.SessionStatus(context.Background(), s.id)
		if err != nil {
			t.Fatalf("SessionStatus: %v", err)
		}
		var d struct {
			SwarmDefaultTier *string `json:"swarm_default_tier"`
		}
		if err := json.Unmarshal(res.Details, &d); err != nil || d.SwarmDefaultTier == nil {
			t.Fatalf("the report holds no swarm_default_tier (err=%v): %s", err, res.Details)
		}
		return res.Text, *d.SwarmDefaultTier
	}

	if got := spawn.DefaultTier(); got != "" {
		t.Fatalf("precondition: no default is set, and the spawn tool reads %q", got)
	}
	if text, tier := report(); tier != "" || strings.Contains(text, "swarm default tier") {
		t.Fatalf("precondition: no default is set, and the report holds %q:\n%s", tier, text)
	}

	if err := config.MutateConfig(func(c *config.Config) { c.SwarmDefaultTier = "cheap" }); err != nil {
		t.Fatalf("set the default tier: %v", err)
	}
	if got := spawn.DefaultTier(); got != "cheap" {
		t.Errorf("after the setting changed, the spawn tool of the same session reads %q, want cheap", got)
	}
	if text, tier := report(); tier != "cheap" || !strings.Contains(text, "swarm default tier: cheap") {
		t.Errorf("after the setting changed, the report of the same session holds %q:\n%s", tier, text)
	}
}
