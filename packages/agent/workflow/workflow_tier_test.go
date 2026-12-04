package workflow

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"

	"terva.sh/terva/packages/agent/swarm"
	"terva.sh/terva/packages/agent/tools"
)

// tierHost is a resolver that hands each tier one route and records the tiers
// it was asked for.
type tierHost struct {
	mu    sync.Mutex
	asked []string
	route TierRoute
}

func (h *tierHost) resolve(tier string) (TierRoute, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.asked = append(h.asked, tier)
	return h.route, nil
}

func (h *tierHost) calls() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.asked)
}

// spawnOne runs a script of one agent() call and returns the request that
// reached the engine.
func spawnOne(t *testing.T, call string, host *tierHost) swarm.SpawnRequest {
	t.Helper()
	eng := &fakeEngine{}
	opts := runOpts(t)
	opts.ResolveTier = host.resolve
	if _, err := Run(context.Background(), eng, []byte(tierMeta+"return await "+call), opts); err != nil {
		t.Fatalf("run %s: %v", call, err)
	}
	if len(eng.requests) != 1 {
		t.Fatalf("run %s: %d spawns, want 1", call, len(eng.requests))
	}
	return eng.requests[0]
}

// tierMeta is the meta block that every script must begin with.
const tierMeta = "export const meta = { name: 'tier', description: 'a tier call' }\n"

var cheapRoute = TierRoute{Provider: "anthropic", Model: "claude-haiku-5-5", Reasoning: "minimum"}

// A call that names a tier and no route runs on the route the host resolved
// for that tier.
func TestATierCallRunsOnTheRouteOfItsTier(t *testing.T) {
	host := &tierHost{route: cheapRoute}
	req := spawnOne(t, `agent('read the parser', { tier: 'cheap' })`, host)
	if req.Provider != "anthropic" || req.Model != "claude-haiku-5-5" || req.Reasoning != "minimum" {
		t.Errorf("route = %s/%s at %q, want the route of the cheap tier", req.Provider, req.Model, req.Reasoning)
	}
	if got := host.calls(); !slices.Equal(got, []string{"cheap"}) {
		t.Errorf("tiers asked = %v, want [cheap]", got)
	}
}

// A call that names a model, a provider, or a backend runs on that route, and
// the tier beside it has no effect. swarm_spawn follows the same rule.
func TestANamedRouteBeatsTheTier(t *testing.T) {
	for _, c := range []struct {
		name, call, provider, model string
	}{
		{"model and provider", `agent('x', { tier: 'cheap', model: 'm1', provider: 'p1' })`, "p1", "m1"},
		{"model alone", `agent('x', { tier: 'cheap', model: 'm1' })`, "", "m1"},
		{"provider alone", `agent('x', { tier: 'cheap', provider: 'p1' })`, "p1", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			host := &tierHost{route: cheapRoute}
			req := spawnOne(t, c.call, host)
			if req.Provider != c.provider || req.Model != c.model {
				t.Errorf("route = %q/%q, want %q/%q", req.Provider, req.Model, c.provider, c.model)
			}
			if got := host.calls(); len(got) != 0 {
				t.Errorf("the host resolved %v for a call with a named route", got)
			}
		})
	}
}

// A reasoning option beside a tier overrides the effort that the tier
// resolved.
func TestReasoningBesideATierBeatsItsEffort(t *testing.T) {
	req := spawnOne(t, `agent('x', { tier: 'cheap', reasoning: 'high' })`, &tierHost{route: cheapRoute})
	if req.Model != "claude-haiku-5-5" || req.Reasoning != "high" {
		t.Errorf("route = %s at %q, want the cheap model at high", req.Model, req.Reasoning)
	}
}

// A call with no tier asks the host for nothing, so the child takes the route
// of the host. swarm_default_tier does not reach a workflow.
func TestACallWithNoTierRunsOnTheHostRoute(t *testing.T) {
	host := &tierHost{route: cheapRoute}
	req := spawnOne(t, `agent('x')`, host)
	if req.Provider != "" || req.Model != "" || req.Reasoning != "" {
		t.Errorf("route = %q/%q at %q, want none, so the child takes the host route", req.Provider, req.Model, req.Reasoning)
	}
	if got := host.calls(); len(got) != 0 {
		t.Errorf("the host resolved %v for a call with no tier", got)
	}
}

// A tier that is not a tier fails the script, and so does a tier on a host
// that resolves none. Neither one spawns a child on a route nobody asked for.
func TestATierThatCannotResolveFailsTheScript(t *testing.T) {
	for _, c := range []struct {
		name    string
		resolve func(string) (TierRoute, error)
		call    string
		want    string
	}{
		{"misspelled", (&tierHost{route: cheapRoute}).resolve, `agent('x', { tier: 'chep' })`, "not a tier"},
		{"host resolves none", nil, `agent('x', { tier: 'cheap' })`, "resolves no tier"},
	} {
		t.Run(c.name, func(t *testing.T) {
			eng := &fakeEngine{}
			opts := runOpts(t)
			opts.ResolveTier = c.resolve
			_, err := Run(context.Background(), eng, []byte(tierMeta+"return await "+c.call), opts)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("err = %v, want one that says %q", err, c.want)
			}
			if eng.spawns != 0 {
				t.Errorf("%d spawns, want none", eng.spawns)
			}
		})
	}
}

// The tier option takes each tier of swarm_tiers and host.
func TestTheTierOptionTakesEveryTier(t *testing.T) {
	want := append(tools.SwarmTierNames(), tools.TierHost)
	if !slices.Equal(agentTiers, want) {
		t.Errorf("agentTiers = %v, want %v", agentTiers, want)
	}
}

// A run stops after one tier call. swarm_tiers then moves the tier to another
// model. The resumed run replays the result of that call and spawns nothing
// for it, because the journal key holds the tier name and not the model.
func TestAResumedRunReplaysATierCallAfterItsRungMoved(t *testing.T) {
	const script = tierMeta + `
const first = await agent('read the parser', { tier: 'cheap' })
if (args.stop) throw new Error('the run stopped')
return first
`
	opts := runOpts(t)
	opts.Args = map[string]any{"stop": true}
	opts.ResolveTier = (&tierHost{route: cheapRoute}).resolve
	eng := &fakeEngine{}
	first, err := Run(context.Background(), eng, []byte(script), opts)
	if err == nil || first.RunID == "" {
		t.Fatalf("the first run should stop with a run id: err = %v, run = %q", err, first.RunID)
	}
	if len(eng.requests) != 1 || eng.requests[0].Model != "claude-haiku-5-5" {
		t.Fatalf("first run requests = %+v, want one on the cheap model", eng.requests)
	}

	moved := &tierHost{route: TierRoute{Provider: "anthropic", Model: "claude-haiku-6"}}
	opts.Args = map[string]any{"stop": false}
	opts.ResumeID = first.RunID
	opts.ResolveTier = moved.resolve
	eng2 := &fakeEngine{}
	second, err := Run(context.Background(), eng2, []byte(script), opts)
	if err != nil {
		t.Fatalf("resume: %v", err)
	}
	if eng2.spawns != 0 || second.CachedAgents != 1 {
		t.Fatalf("resume spawned %d and replayed %d, want 0 and 1", eng2.spawns, second.CachedAgents)
	}
	if second.Value != "did: read the parser" {
		t.Errorf("replayed value = %#v", second.Value)
	}
}

// A resumed run replays a finished tier call without a route, so a host that
// can no longer resolve the tier does not stop the replay. The resolver here
// fails the test if anything calls it.
func TestAReplayedTierCallAsksTheHostForNoRoute(t *testing.T) {
	const script = tierMeta + `
const first = await agent('read the parser', { tier: 'cheap' })
if (args.stop) throw new Error('the run stopped')
return first
`
	opts := runOpts(t)
	opts.Args = map[string]any{"stop": true}
	opts.ResolveTier = (&tierHost{route: cheapRoute}).resolve
	first, err := Run(context.Background(), &fakeEngine{}, []byte(script), opts)
	if err == nil || first.RunID == "" {
		t.Fatalf("the first run should stop with a run id: err = %v, run = %q", err, first.RunID)
	}

	opts.Args = map[string]any{"stop": false}
	opts.ResumeID = first.RunID
	opts.ResolveTier = func(tier string) (TierRoute, error) {
		t.Errorf("the replay asked the host for the %s route", tier)
		return TierRoute{}, errors.New("no credential for the host")
	}
	eng := &fakeEngine{}
	second, err := Run(context.Background(), eng, []byte(script), opts)
	if err != nil {
		t.Fatalf("resume: %v", err)
	}
	if eng.spawns != 0 || second.CachedAgents != 1 {
		t.Fatalf("resume spawned %d and replayed %d, want 0 and 1", eng.spawns, second.CachedAgents)
	}
}
