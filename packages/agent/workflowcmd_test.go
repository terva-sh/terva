//go:build terva_workflows

package agent

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"terva.sh/terva/packages/agent/tools"
)

func TestWorkflowCommandDispatch(t *testing.T) {
	if handled, _ := runWorkflowCommand([]string{"rpc"}, "test"); handled {
		t.Fatal("non-workflow argv must not be handled")
	}
	handled, err := runWorkflowCommand([]string{"workflow"}, "test")
	if !handled || err == nil || !strings.Contains(err.Error(), "usage:") {
		t.Fatalf("bare `terva workflow` should print usage, got handled=%v err=%v", handled, err)
	}
	handled, err = runWorkflowCommand([]string{"workflow", "run"}, "test")
	if !handled || err == nil || !strings.Contains(err.Error(), "exactly one script") {
		t.Fatalf("run without a script should error cleanly, got handled=%v err=%v", handled, err)
	}
	handled, err = runWorkflowCommand([]string{"workflow", "run", "/nonexistent/x.js"}, "test")
	if !handled || err == nil {
		t.Fatalf("missing script file should error, got handled=%v err=%v", handled, err)
	}
}

// A workflow tier resolves as swarm_spawn resolves it. On the anthropic
// provider, cheap is the model that `terva models tiers` prints for cheap.
func TestWorkflowTierResolvesAsTheTiersTableShows(t *testing.T) {
	names, picks, _ := tools.SwarmTierTable("anthropic", nil)
	want := picks[slices.Index(names, tools.TierCheap)]
	if want.Model == "" {
		t.Fatal("the anthropic table has no cheap rung")
	}
	route, err := tierRouteFor("anthropic", "claude-opus-5-5", nil, noCheck)("cheap")
	if err != nil {
		t.Fatal(err)
	}
	if route.Provider != "anthropic" || route.Model != want.Model || route.Reasoning != want.Reasoning {
		t.Errorf("cheap = %+v, want anthropic/%s at %q", route, want.Model, want.Reasoning)
	}
}

// The host cap holds for a workflow tier. A host that the cap ranks at weak
// gets the weak model when a script asks for strong.
func TestWorkflowTierStaysUnderTheHostCap(t *testing.T) {
	ladder, _ := tools.SwarmTierLadder("anthropic", nil)
	weak, strong := ladder[0].Model, ladder[2].Model
	if weak == "" || weak == strong {
		t.Fatalf("the anthropic ladder has no distinct weak rung: %+v", ladder)
	}
	route, err := tierRouteFor("anthropic", weak, nil, noCheck)("strong")
	if err != nil {
		t.Fatal(err)
	}
	if route.Model != weak {
		t.Errorf("strong under a weak host = %s, want %s", route.Model, weak)
	}
}

// A workflow tier on a rung of another provider runs on that provider. The
// test fails when the resolver keeps the model and drops the provider.
func TestWorkflowTierFollowsARungOnAnotherProvider(t *testing.T) {
	tiers := tools.SwarmTierMap{"kimi": {"weak": {Provider: "deepseek", Model: "deepseek-v4-flash"}}}
	route, err := tierRouteFor("kimi", "k3", tiers, noCheck)("weak")
	if err != nil {
		t.Fatal(err)
	}
	if route.Provider != "deepseek" || route.Model != "deepseek-v4-flash" {
		t.Errorf("weak = %s/%s, want deepseek/deepseek-v4-flash", route.Provider, route.Model)
	}

	// A rung whose provider cannot run fails the call, and the error names
	// the rung.
	refuse := func(string, string) error { return errors.New(`no credential for provider "deepseek"`) }
	if _, err := tierRouteFor("kimi", "k3", tiers, refuse)("weak"); err == nil || !strings.Contains(err.Error(), "swarm_tiers.kimi.weak") {
		t.Errorf("a rung that cannot run gave %v, want an error that names the rung", err)
	}
}

// noCheck passes every route.
func noCheck(string, string) error { return nil }

// A workflow tier on a rung that names another provider and no model fails the
// call before any check, and never runs on the host.
func TestWorkflowTierRefusesARungWithAProviderAndNoModel(t *testing.T) {
	tiers := tools.SwarmTierMap{"kimi": {"weak": {Provider: "nofamily"}}}
	if _, err := tierRouteFor("kimi", "k3", tiers, noCheck)("weak"); err == nil || !strings.Contains(err.Error(), "swarm_tiers.kimi.weak") {
		t.Errorf("err = %v, want an error that names the rung", err)
	}
}
