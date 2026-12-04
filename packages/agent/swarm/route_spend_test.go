package swarm

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"terva.sh/terva/packages/core"
	"terva.sh/terva/packages/provider"
	"terva.sh/terva/packages/testsupport"
)

// requestEvent builds a usage event with both of its figures, the way a child
// writes it: the request's own usage, and the running total after it.
func requestEvent(t *testing.T, req, cum provider.Usage) Event {
	t.Helper()
	wire := func(u provider.Usage) map[string]any {
		b, err := json.Marshal(core.UsageToWire(u))
		if err != nil {
			t.Fatal(err)
		}
		var m map[string]any
		if err := json.Unmarshal(b, &m); err != nil {
			t.Fatal(err)
		}
		return m
	}
	return NewEvent("usage", map[string]any{"usage": wire(req), "cumulative": wire(cum)})
}

func sameTokensAndCost(a, b provider.Usage) bool {
	d := a.CostUSD - b.CostUSD
	return a.InputTokens == b.InputTokens && a.OutputTokens == b.OutputTokens &&
		a.CacheReadTokens == b.CacheReadTokens && a.CacheWriteTokens == b.CacheWriteTokens &&
		d < 1e-9 && d > -1e-9
}

// An agent keeps the largest single request it sent on its route. Its usage is
// a running total, and no total gives the largest request back.
func TestAnAgentKeepsTheLargestRequestOfItsRoute(t *testing.T) {
	a := &Agent{ID: "a1", Provider: "anthropic", Model: "claude-haiku-5-5", Reasoning: "minimum"}
	small := provider.Usage{InputTokens: 2000, CacheReadTokens: 1000, OutputTokens: 50, CostUSD: 0.01}
	large := provider.Usage{InputTokens: 500, CacheReadTokens: 30_000, CacheWriteTokens: 4000, OutputTokens: 80, CostUSD: 0.03}
	mid := provider.Usage{InputTokens: 9000, OutputTokens: 20, CostUSD: 0.02}
	cum := small
	IngestEvent(requestEvent(t, small, cum), nil, agentSink{a: a}, a)
	cum = cum.Add(large)
	IngestEvent(requestEvent(t, large, cum), nil, agentSink{a: a}, a)
	cum = cum.Add(mid)
	IngestEvent(requestEvent(t, mid, cum), nil, agentSink{a: a}, a)

	snap := a.Snapshot()
	if len(snap.Routes) != 1 {
		t.Fatalf("routes = %+v, want one", snap.Routes)
	}
	r := snap.Routes[0]
	if r.Provider != "anthropic" || r.Model != "claude-haiku-5-5" || r.Reasoning != "minimum" {
		t.Errorf("route = %+v, want the agent's own", r)
	}
	if !sameTokensAndCost(r.Usage, snap.Usage) {
		t.Errorf("the route holds %+v, and the agent's usage is %+v", r.Usage, snap.Usage)
	}
	// The prompt is the input and both cache counts, so the large request wins
	// although its plain input is the smallest of the three.
	if want := large.PromptTokens(); r.MaxPromptTokens != want {
		t.Errorf("largest prompt = %d, want the large request's %d", r.MaxPromptTokens, want)
	}
}

// A backend that prices a whole task at its end reports no request of its own.
// Its route holds the cost, and no largest prompt.
func TestATaskEndCostHasARouteAndNoLargestPrompt(t *testing.T) {
	a := &Agent{ID: "a1", Backend: "claude"}
	IngestEvent(NewEvent("task_end", map[string]any{"step": 1, "cost_usd": 0.75}), nil, agentSink{a: a}, a)
	snap := a.Snapshot()
	if len(snap.Routes) != 1 || snap.Routes[0].Usage.CostUSD != 0.75 || snap.Routes[0].MaxPromptTokens != 0 {
		t.Fatalf("routes = %+v, want one with the cost and no largest prompt", snap.Routes)
	}
}

// Swarm.Remodel moves an agent to another model in the middle of its work. The
// agent then appears on both routes, and the two parts sum to its total. The
// split also survives a daemon restart, where the meta record names the new
// route alone and the event log has to say where the earlier usage ran.
func TestRemodelKeepsWhatEachRouteSpent(t *testing.T) {
	root := testsupport.TempDir(t)
	first := heldSwarm(t, root)
	first.cfg.StopGrace = 50 * time.Millisecond

	a, err := first.SpawnReq(context.Background(), SpawnRequest{
		Task: "work", Provider: "anthropic", Model: "claude-haiku-5-5", Reasoning: "minimum",
	})
	if err != nil {
		t.Fatal(err)
	}
	holdsSoon(t, func() bool { return a.Status() == StatusRunning })

	before := provider.Usage{InputTokens: 6000, OutputTokens: 200, CostUSD: 0.25}
	log, err := OpenEventLog(a.EventLogPath)
	if err != nil {
		t.Fatal(err)
	}
	IngestEvent(requestEvent(t, before, before), log, agentSink{a: a}, a)
	_ = log.Close()

	b, err := first.Remodel(a.ID, ModelChange{Model: "claude-opus-5-5", Reasoning: "high"})
	if err != nil {
		t.Fatalf("Remodel: %v", err)
	}
	holdsSoon(t, func() bool { return b.Status() == StatusRunning })

	// The resumed child continues its session's running total.
	after := provider.Usage{InputTokens: 40_000, OutputTokens: 900, CostUSD: 2}
	total := before.Add(after)
	log, err = OpenEventLog(b.EventLogPath)
	if err != nil {
		t.Fatal(err)
	}
	IngestEvent(requestEvent(t, after, total), log, agentSink{a: b}, b)
	_ = log.Close()

	check := func(when string, snap AgentSnapshot) {
		t.Helper()
		if !sameTokensAndCost(snap.Usage, total) {
			t.Fatalf("%s: usage = %+v, want %+v", when, snap.Usage, total)
		}
		if len(snap.Routes) != 2 {
			t.Fatalf("%s: routes = %+v, want one for each model", when, snap.Routes)
		}
		old, cur := snap.Routes[0], snap.Routes[1]
		if old.Model != "claude-haiku-5-5" || old.Reasoning != "minimum" || !sameTokensAndCost(old.Usage, before) || old.MaxPromptTokens != 6000 {
			t.Errorf("%s: first route = %+v, want %+v on the haiku route", when, old, before)
		}
		if cur.Model != "claude-opus-5-5" || cur.Provider != "anthropic" || cur.Reasoning != "high" || !sameTokensAndCost(cur.Usage, after) || cur.MaxPromptTokens != 40_000 {
			t.Errorf("%s: second route = %+v, want %+v on the opus route", when, cur, after)
		}
		if sum := old.Usage.Add(cur.Usage); !sameTokensAndCost(sum, snap.Usage) {
			t.Errorf("%s: the two parts sum to %+v, and the total is %+v", when, sum, snap.Usage)
		}
	}
	check("after the change", b.Snapshot())

	first.StopAll()
	b.Wait()
	second := heldSwarm(t, root)
	if n, errs := second.Reload(); n != 1 || len(errs) > 0 {
		t.Fatalf("reload = %d, %v; want 1 agent", n, errs)
	}
	check("after a restart", second.Get(a.ID).Snapshot())
}

// A log from before the route event existed replays onto the route the meta
// record names. That is the reading a restart had before, and no worse.
func TestALogWithNoRouteEventReplaysOntoTheMetaRoute(t *testing.T) {
	a := &Agent{ID: "a1", Provider: "openai", Model: "gpt-5"}
	spent := provider.Usage{InputTokens: 10, CostUSD: 0.01}
	replayEventsIntoAgent(a, []Event{usageEvent(t, spent)})
	snap := a.Snapshot()
	if len(snap.Routes) != 1 || snap.Routes[0].Model != "gpt-5" || !sameTokensAndCost(snap.Routes[0].Usage, spent) {
		t.Fatalf("routes = %+v, want the spend on the meta route", snap.Routes)
	}
	// Replay is over, so the next live event lands on the agent's own route.
	a.mu.Lock()
	replaying := a.replayRoute != nil
	a.mu.Unlock()
	if replaying {
		t.Error("the replay route outlived the replay")
	}
}

// A backend whose running figure drops must not leave a route with a negative
// figure. A process that starts its count again after a model change is one
// such backend. The routes then sum to more than the usage, which a reader
// that books them checks for.
func TestARouteNeverHoldsANegativeFigure(t *testing.T) {
	a := &Agent{ID: "a1", Provider: "anthropic", Model: "claude-haiku-5-5"}
	IngestEvent(usageEvent(t, provider.Usage{InputTokens: 6000, OutputTokens: 200, CostUSD: 0.5}), nil, agentSink{a: a}, a)

	// The model changes, and the child's figure starts again from a low value.
	moved := RouteSpend{Provider: "anthropic", Model: "claude-opus-5-5"}
	a.mu.Lock()
	a.replayRoute = &moved
	a.mu.Unlock()
	IngestEvent(usageEvent(t, provider.Usage{InputTokens: 1000, OutputTokens: 50, CostUSD: 0.125}), nil, agentSink{a: a}, a)
	IngestEvent(usageEvent(t, provider.Usage{InputTokens: 3000, OutputTokens: 90, CostUSD: 0.25}), nil, agentSink{a: a}, a)

	snap := a.Snapshot()
	if len(snap.Routes) != 2 {
		t.Fatalf("routes = %+v, want two", snap.Routes)
	}
	for _, r := range snap.Routes {
		u := r.Usage
		if u.InputTokens < 0 || u.OutputTokens < 0 || u.CostUSD < 0 {
			t.Errorf("route %s holds a negative figure: %+v", r.Model, u)
		}
	}
	// The drop adds nothing, and the rise after it lands on the new route.
	if got := snap.Routes[1].Usage; got.InputTokens != 2000 || got.OutputTokens != 40 || got.CostUSD != 0.125 {
		t.Errorf("new route = %+v, want the rise from 1000 to 3000 input tokens alone", got)
	}
	if snap.Usage.InputTokens != 3000 {
		t.Errorf("usage = %+v, want the backend's latest figure", snap.Usage)
	}
}
