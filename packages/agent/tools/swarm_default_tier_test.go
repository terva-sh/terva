package tools

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"terva.sh/terva/packages/agent/swarm"
	"terva.sh/terva/packages/testsupport"
)

// defaultTierFixture is a tier table that does not depend on the live catalog.
// customgw has no rung at all, which is a provider with no ladder.
var defaultTierFixture = SwarmTierMap{"anthropic": {
	"weak":  {Model: "claude-weak-test"},
	"cheap": {Model: "claude-cheap-test", Reasoning: "minimum"},
}}

// The default tier acts on one spawn alone: the one that names no tier, no
// model and no provider. Every other spawn runs where it ran before the key
// existed, with the default set and with it absent.
func TestTheDefaultTierMovesOnlyASpawnThatNamesNoRoute(t *testing.T) {
	cases := []struct {
		name                    string
		args                    swarmSpawnArgs
		hostProvider, hostModel string
		defaultTier             string
		wantModel, wantProvider string
		wantTierName            string
		wantFromDefault         bool
		wantResolved            bool
	}{
		{
			name:         "no default: a spawn with no tier runs on the host model",
			args:         swarmSpawnArgs{Task: "x"},
			hostProvider: "anthropic", hostModel: "claude-opus-test",
			wantModel: "claude-opus-test", wantProvider: "anthropic",
		},
		{
			name:         "default cheap: a spawn with no tier runs on the cheap model",
			args:         swarmSpawnArgs{Task: "x"},
			hostProvider: "anthropic", hostModel: "claude-opus-test", defaultTier: "cheap",
			wantModel: "claude-cheap-test", wantProvider: "anthropic",
			wantTierName: "cheap", wantFromDefault: true, wantResolved: true,
		},
		{
			name:         "default cheap: tier host runs on the host model",
			args:         swarmSpawnArgs{Task: "x", Tier: "host"},
			hostProvider: "anthropic", hostModel: "claude-opus-test", defaultTier: "cheap",
			wantModel: "claude-opus-test", wantProvider: "anthropic", wantTierName: "host",
		},
		{
			name:         "no default: tier host runs on the host model",
			args:         swarmSpawnArgs{Task: "x", Tier: "HOST "},
			hostProvider: "anthropic", hostModel: "claude-opus-test",
			wantModel: "claude-opus-test", wantProvider: "anthropic", wantTierName: "host",
		},
		{
			name:         "default cheap: an explicit tier wins",
			args:         swarmSpawnArgs{Task: "x", Tier: "weak"},
			hostProvider: "anthropic", hostModel: "claude-opus-test", defaultTier: "cheap",
			wantModel: "claude-weak-test", wantProvider: "anthropic",
			wantTierName: "weak", wantResolved: true,
		},
		{
			name:         "default cheap: a model and a provider run on that model",
			args:         swarmSpawnArgs{Task: "x", Model: "gpt-5", Provider: "openai"},
			hostProvider: "anthropic", hostModel: "claude-opus-test", defaultTier: "cheap",
			wantModel: "gpt-5", wantProvider: "openai",
		},
		{
			name:         "default cheap: a tier beside a model and a provider is not read",
			args:         swarmSpawnArgs{Task: "x", Tier: "weak", Model: "gpt-5", Provider: "openai"},
			hostProvider: "anthropic", hostModel: "claude-opus-test", defaultTier: "cheap",
			wantModel: "gpt-5", wantProvider: "openai",
		},
		{
			name:         "no default: a tier beside a model and a provider is not read",
			args:         swarmSpawnArgs{Task: "x", Tier: "weak", Model: "gpt-5", Provider: "openai"},
			hostProvider: "anthropic", hostModel: "claude-opus-test",
			wantModel: "gpt-5", wantProvider: "openai",
		},
		{
			name:         "default cheap on a provider with no ladder: the host model",
			args:         swarmSpawnArgs{Task: "x"},
			hostProvider: "customgw", hostModel: "gw-model", defaultTier: "cheap",
			wantModel: "gw-model", wantProvider: "customgw",
			wantTierName: "cheap", wantFromDefault: true,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			route, errMsg := resolveSpawnRoute(c.args, c.hostProvider, c.hostModel, defaultTierFixture, c.defaultTier)
			if errMsg != "" {
				t.Fatalf("unexpected error: %s", errMsg)
			}
			if route.Model != c.wantModel || route.Provider != c.wantProvider {
				t.Errorf("route = (%q, %q), want (%q, %q)", route.Model, route.Provider, c.wantModel, c.wantProvider)
			}
			if route.TierName != c.wantTierName {
				t.Errorf("tier name = %q, want %q", route.TierName, c.wantTierName)
			}
			if route.FromDefault != c.wantFromDefault {
				t.Errorf("from default = %v, want %v", route.FromDefault, c.wantFromDefault)
			}
			if !route.Tier.IsZero() != c.wantResolved {
				t.Errorf("tier pick = %+v, want resolved=%v", route.Tier, c.wantResolved)
			}
		})
	}
}

// Under a cheap default on the anthropic provider, a spawn with no tier runs
// on the model that `terva models tiers` prints for cheap. Both read the real
// ladder here, with no override, so the two cannot drift apart.
func TestTheDefaultTierRunsOnTheModelTheTierTableShows(t *testing.T) {
	names, picks, _ := SwarmTierTable("anthropic", nil)
	var cheap, strong TierPick
	for i, name := range names {
		switch name {
		case "cheap":
			cheap = picks[i]
		case "strong":
			strong = picks[i]
		}
	}
	if cheap.IsZero() || strong.IsZero() || cheap.Model == strong.Model {
		t.Fatalf("fixture: anthropic needs a cheap and a strong rung that differ, got %+v and %+v", cheap, strong)
	}
	route, errMsg := resolveSpawnRoute(swarmSpawnArgs{Task: "x"}, "anthropic", strong.Model, nil, "cheap")
	if errMsg != "" {
		t.Fatalf("unexpected error: %s", errMsg)
	}
	if route.Model != cheap.Model || route.Reasoning != cheap.Reasoning {
		t.Errorf("route = %q at %q, want the cheap rung %q at %q", route.Model, route.Reasoning, cheap.Model, cheap.Reasoning)
	}
}

// Only a rung of the ladder is a default. `host` is a route and not a rung,
// and a misspelled word must not stop a spawn, so both mean no default.
func TestOnlyARungIsADefaultTier(t *testing.T) {
	for _, name := range SwarmTierNames() {
		if got, ok := SwarmDefaultTier(" " + strings.ToUpper(name) + " "); !ok || got != name {
			t.Errorf("SwarmDefaultTier(%q) = %q, %v, want the rung", name, got, ok)
		}
	}
	for _, bad := range []string{"", "host", "chep", "claude-haiku-5-5"} {
		if got, ok := SwarmDefaultTier(bad); ok || got != "" {
			t.Errorf("SwarmDefaultTier(%q) = %q, %v, want no default", bad, got, ok)
		}
	}
}

// defaultTierTool returns a spawn tool whose default tier is read from *value
// at each call, and the swarm it spawns into.
func defaultTierTool(t *testing.T, hostProvider, hostModel string, value *string) (*SwarmSpawnTool, *swarm.Swarm) {
	t.Helper()
	root := testsupport.TempDir(t)
	sw := swarm.New(swarm.Config{
		Root:     root,
		RepoRoot: root,
		NewRunner: func(a *swarm.Agent) swarm.Runner {
			return swarm.RunnerFunc(func(ctx context.Context, sink swarm.Sink) error { return nil })
		},
	})
	t.Cleanup(sw.StopAll)
	return &SwarmSpawnTool{
		Swarm:        sw,
		Enabled:      func() bool { return true },
		HostProvider: hostProvider,
		HostModel:    hostModel,
		Tiers:        defaultTierFixture,
		DefaultTier:  func() string { return *value },
	}, sw
}

// spawnOnce runs one spawn and returns its result text, its details, and the
// model of the sub-agent it started.
func spawnOnce(t *testing.T, tool *SwarmSpawnTool, sw *swarm.Swarm, args string) (text string, details map[string]any, model string) {
	t.Helper()
	before := len(sw.List())
	res, err := tool.Execute(context.Background(), json.RawMessage(args), nil)
	if err != nil || res.IsError {
		t.Fatalf("Execute(%s): err=%v result=%s", args, err, resultText(res))
	}
	agents := sw.List()
	if len(agents) != before+1 {
		t.Fatalf("Execute(%s) started %d sub-agents, want 1", args, len(agents)-before)
	}
	details, ok := res.Details.(map[string]any)
	if !ok {
		t.Fatalf("Details is %T, want map[string]any", res.Details)
	}
	id, _ := details["agent_id"].(string)
	for _, a := range agents {
		if a.ID == id {
			return resultText(res), details, a.Model
		}
	}
	t.Fatalf("no sub-agent has the id %q of the result", id)
	return "", nil, ""
}

// The whole path through the tool: the sub-agent that starts holds the model
// of the default tier, the result line says the tier came from the default,
// and the details say so too. The reader is asked at each call, so a change in
// the setting moves the next spawn and not the one before it.
func TestASpawnWithNoTierTakesTheDefaultTierOfThatCall(t *testing.T) {
	value := ""
	tool, sw := defaultTierTool(t, "anthropic", "claude-opus-test", &value)

	text, details, model := spawnOnce(t, tool, sw, `{"task":"before the setting"}`)
	if model != "claude-opus-test" || details["tier_from_default"] != false || details["tier"] != "" {
		t.Errorf("no default: model=%q details=%v, want the host model and no tier", model, details)
	}
	if !strings.Contains(text, "(inherited from host)") {
		t.Errorf("no default: the result should say the model is inherited:\n%s", text)
	}

	value = "cheap"
	text, details, model = spawnOnce(t, tool, sw, `{"task":"after the setting"}`)
	if model != "claude-cheap-test" {
		t.Errorf("default cheap: the sub-agent runs on %q, want claude-cheap-test", model)
	}
	if details["tier"] != "cheap" || details["tier_from_default"] != true {
		t.Errorf("default cheap: details tier=%v from_default=%v, want cheap and true", details["tier"], details["tier_from_default"])
	}
	for _, want := range []string{"claude-cheap-test", "tier cheap, the default tier of the user", "tier host"} {
		if !strings.Contains(text, want) {
			t.Errorf("default cheap: the result should hold %q:\n%s", want, text)
		}
	}

	text, details, model = spawnOnce(t, tool, sw, `{"task":"asks for the host","tier":"host"}`)
	if model != "claude-opus-test" || details["tier"] != "host" || details["tier_from_default"] != false {
		t.Errorf("tier host: model=%q details=%v, want the host model, tier host, not from the default", model, details)
	}
	if !strings.Contains(text, "tier host: the host model") || strings.Contains(text, "default tier") {
		t.Errorf("tier host: the result should name the host route and no default:\n%s", text)
	}

	text, details, model = spawnOnce(t, tool, sw, `{"task":"names its own tier","tier":"weak"}`)
	if model != "claude-weak-test" || details["tier_from_default"] != false {
		t.Errorf("tier weak: model=%q details=%v, want the weak model, not from the default", model, details)
	}
	if strings.Contains(text, "default tier") {
		t.Errorf("tier weak: the result must not credit the default:\n%s", text)
	}

	// A value that names no tier is absent for a spawn.
	value = "chep"
	_, details, model = spawnOnce(t, tool, sw, `{"task":"under a misspelled default"}`)
	if model != "claude-opus-test" || details["tier_from_default"] != false {
		t.Errorf("misspelled default: model=%q details=%v, want the host model", model, details)
	}
}

// A provider with no ladder has no model for the default tier. The sub-agent
// runs on the host model, and the result line says that the default tier is
// not available, so the coordinator does not count on a cheap sub-agent.
func TestADefaultTierWithNoModelSaysSoInTheResult(t *testing.T) {
	value := "cheap"
	tool, sw := defaultTierTool(t, "customgw", "gw-model", &value)
	text, details, model := spawnOnce(t, tool, sw, `{"task":"on a gateway"}`)
	if model != "gw-model" {
		t.Errorf("the sub-agent runs on %q, want the host model gw-model", model)
	}
	if !strings.Contains(text, "the default tier cheap is unavailable for customgw; host model") {
		t.Errorf("the result should say the default tier is unavailable:\n%s", text)
	}
	if details["tier"] != "cheap" || details["tier_from_default"] != true {
		t.Errorf("details tier=%v from_default=%v, want cheap and true", details["tier"], details["tier_from_default"])
	}
}

// terva_status prints the default tier when its reader gives one, and the
// details always hold the key, so a program can tell "no default" from a
// binary that does not know the setting.
func TestStatusReportsTheDefaultTier(t *testing.T) {
	st := &StatusTool{Provider: "anthropic", SwarmDefaultTier: func() string { return "cheap" }}
	res, err := st.Execute(context.Background(), nil, nil)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if text := statusText(res); !strings.Contains(text, "swarm default tier: cheap") {
		t.Errorf("the report should print the default tier:\n%s", text)
	}
	if got := res.Details.(map[string]any)["swarm_default_tier"]; got != "cheap" {
		t.Errorf("details swarm_default_tier = %v, want cheap", got)
	}

	for name, tool := range map[string]*StatusTool{
		"no reader":    {Provider: "anthropic"},
		"empty reader": {Provider: "anthropic", SwarmDefaultTier: func() string { return "" }},
	} {
		res, err := tool.Execute(context.Background(), nil, nil)
		if err != nil {
			t.Fatalf("%s: Execute: %v", name, err)
		}
		if text := statusText(res); strings.Contains(text, "swarm default tier") {
			t.Errorf("%s: the report must not print a default tier:\n%s", name, text)
		}
		got, present := res.Details.(map[string]any)["swarm_default_tier"]
		if !present || got != "" {
			t.Errorf("%s: details swarm_default_tier = %v (present=%v), want an empty value that is present", name, got, present)
		}
	}
}

// Under the delegate posture a spawn with no valid default takes cheap. A
// default the user set wins, and without delegate nothing changes.
func TestSpawnDefaultTier(t *testing.T) {
	for _, c := range []struct {
		configured string
		delegate   bool
		want       string
	}{
		{"", false, ""},
		{"", true, TierCheap},
		{"weak", true, "weak"},
		{"weak", false, "weak"},
		{"wek", true, TierCheap},
		{"wek", false, ""},
	} {
		if got := SpawnDefaultTier(c.configured, c.delegate); got != c.want {
			t.Errorf("SpawnDefaultTier(%q, %v) = %q, want %q", c.configured, c.delegate, got, c.want)
		}
	}
}
