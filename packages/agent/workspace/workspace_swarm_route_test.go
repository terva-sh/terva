package workspace

import (
	"context"
	"strings"
	"testing"

	"terva.sh/terva/packages/agent/swarm"
	"terva.sh/terva/packages/core"
	"terva.sh/terva/packages/provider"
	"terva.sh/terva/packages/session"
	"terva.sh/terva/packages/testsupport"
)

// A batch whose sub-agents ran on two models books each one on its own route,
// and the closing lines of the recap name the routes and what each spent.
//
// The session then holds two sub-agent rows that sum to its delegated total,
// which is the case the route report exists for: a coordinator that asked for
// a cheap tier can see whether the batch ran on one.
func TestTheRecapBooksAndNamesEachRouteOfTheBatch(t *testing.T) {
	tmp := testsupport.TempDir(t)
	sess, err := session.NewSession(tmp, tmp, "p", "fake-model", "test")
	if err != nil {
		t.Fatalf("session: %v", err)
	}
	t.Cleanup(func() { sess.Close() })
	release := make(chan struct{})
	// Each sub-agent sends two requests. The prices are binary fractions, so
	// the sums below are exact.
	spend := map[string][2]float64{
		"claude-haiku-5-5":  {3000, 0.25},
		"deepseek-v4-flash": {8000, 0.125},
	}
	f := swarm.New(swarm.Config{
		Root:     testsupport.TempDir(t),
		RepoRoot: tmp,
		NewRunner: func(a *swarm.Agent) swarm.Runner {
			return swarm.RunnerFunc(func(_ context.Context, sink swarm.Sink) error {
				<-release
				in, cost := spend[a.Model][0], spend[a.Model][1]
				// A small request, then the large one. The running total holds both.
				swarm.IngestEvent(swarm.NewEvent("usage", map[string]any{
					"usage":      map[string]any{"input": float64(1000), "output": float64(10), "cost_usd": cost},
					"cumulative": map[string]any{"input": float64(1000), "output": float64(10), "cost_usd": cost},
				}), nil, sink, a)
				swarm.IngestEvent(swarm.NewEvent("usage", map[string]any{
					"usage":      map[string]any{"input": in, "output": float64(10), "cost_usd": cost},
					"cumulative": map[string]any{"input": 1000 + in, "output": float64(20), "cost_usd": 2 * cost},
				}), nil, sink, a)
				sink.Result("the answer")
				return nil
			})
		},
	})
	defer f.StopAll()
	cl := &gatedTurnClient{started: make(chan struct{}, 1), release: make(chan struct{})}
	s := recordSession(t, sess, cl, "first", f)
	defer close(cl.release)

	if err := s.prompt("start the work", nil, core.UserMessageExtras{}); err != nil {
		t.Fatalf("prompt: %v", err)
	}
	<-cl.started
	for _, req := range []swarm.SpawnRequest{
		{Task: "read the parser", Provider: "anthropic", Model: "claude-haiku-5-5", Reasoning: "minimum"},
		{Task: "read the lexer", Provider: "anthropic", Model: "claude-haiku-5-5", Reasoning: "minimum"},
		{Task: "list the tests", Provider: "deepseek", Model: "deepseek-v4-flash"},
	} {
		a, err := f.SpawnReq(context.Background(), req)
		if err != nil {
			t.Fatalf("spawn: %v", err)
		}
		s.trackSwarmAgent(a, req.Task)
	}
	close(release)
	recap := waitQueuedRecap(t, s)[0]

	for _, want := range []string{
		"Batch cost: $1.2500 across 3 sub-agent(s), spent on the credentials of this session.",
		"Spend by route:",
		"- anthropic claude-haiku-5-5, effort minimum: $1.0000 (8.0k in / 40 out) for 2 sub-agent(s)",
		"- deepseek deepseek-v4-flash: $0.2500 (9.0k in / 20 out) for 1 sub-agent(s)",
	} {
		if !strings.Contains(recap, want) {
			t.Errorf("the recap does not hold %q:\n%s", want, recap)
		}
	}
	// The route lines close the report: they sit after the last sub-agent and
	// before the instruction.
	if i, j := strings.Index(recap, "Spend by route:"), strings.Index(recap, "This note reports the state"); i < 0 || j < i {
		t.Errorf("the route lines are not before the instruction:\n%s", recap)
	}

	waitUntil(t, "the spend is booked", func() bool { return s.agent.DelegatedCost().CostUSD >= 1.25 })
	var sub []core.SpendRow
	for _, r := range s.agent.SpendByRoute() {
		if r.Role == core.SpendSubAgent {
			sub = append(sub, r)
		}
	}
	if len(sub) != 2 {
		t.Fatalf("sub-agent rows = %+v, want one for each of the two models", sub)
	}
	haiku, flash := sub[0], sub[1]
	if haiku.Model != "claude-haiku-5-5" {
		haiku, flash = flash, haiku
	}
	if haiku.Route() != (core.SpendRoute{Provider: "anthropic", Model: "claude-haiku-5-5", Effort: "minimum"}) || haiku.Count != 2 || haiku.Usage.CostUSD != 1 {
		t.Errorf("haiku row = %+v, want two sub-agents and $1.0000", haiku)
	}
	// The largest single request of any sub-agent on the route, not a sum.
	if haiku.MaxPromptTokens != 3000 {
		t.Errorf("largest prompt on the haiku route = %d, want 3000", haiku.MaxPromptTokens)
	}
	if flash.Route() != (core.SpendRoute{Provider: "deepseek", Model: "deepseek-v4-flash"}) || flash.Count != 1 || flash.MaxPromptTokens != 8000 {
		t.Errorf("flash row = %+v, want one sub-agent with a largest prompt of 8000", flash)
	}
	if got, want := core.SumSpend(sub, nil), s.agent.DelegatedCost(); got.CostUSD != want.CostUSD || got.InputTokens != want.InputTokens {
		t.Errorf("the sub-agent rows sum to %+v, and the delegated total is %+v", got, want)
	}
}

// A sub-agent that changed model has one part of its spend for each route.
// The writer returns the parts, so each one books where it was spent.
func TestTheRecapDividesARemodeledSubAgentByRoute(t *testing.T) {
	snap := swarm.AgentSnapshot{
		ID:       "moved-1",
		Provider: "anthropic", Model: "claude-opus-5-5", Reasoning: "high",
		Usage: provider.Usage{InputTokens: 46_000, OutputTokens: 1100, CostUSD: 2.25},
		Routes: []swarm.RouteSpend{
			{Provider: "anthropic", Model: "claude-haiku-5-5", Reasoning: "minimum", Usage: provider.Usage{InputTokens: 6000, OutputTokens: 200, CostUSD: 0.25}, MaxPromptTokens: 6000},
			{Provider: "anthropic", Model: "claude-opus-5-5", Reasoning: "high", Usage: provider.Usage{InputTokens: 40_000, OutputTokens: 900, CostUSD: 2}, MaxPromptTokens: 40_000},
		},
	}
	text, spent := swarmRecapText("header", []swarmRecapRow{{id: snap.ID, snap: snap}}, "instruction")
	if len(spent) != 2 {
		t.Fatalf("the writer returned %d part(s), want one for each route: %+v", len(spent), spent)
	}
	var sum provider.Usage
	for _, sp := range spent {
		if sp.Role != core.SpendSubAgent {
			t.Errorf("part %+v is not under the sub-agent role", sp)
		}
		sum = sum.Add(sp.Usage)
	}
	if sum != snap.Usage {
		t.Errorf("the parts sum to %+v, and the sub-agent spent %+v", sum, snap.Usage)
	}
	if spent[0].Route.Model != "claude-haiku-5-5" || spent[0].MaxPromptTokens != 6000 || spent[1].Route.Model != "claude-opus-5-5" || spent[1].Route.Effort != "high" {
		t.Errorf("parts = %+v, want the haiku part and then the opus part", spent)
	}
	for _, want := range []string{
		"- anthropic claude-haiku-5-5, effort minimum: $0.2500 (6.0k in / 200 out) for 1 sub-agent(s)",
		"- anthropic claude-opus-5-5, effort high: $2.0000 (40.0k in / 900 out) for 1 sub-agent(s)",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("the recap does not hold %q:\n%s", want, text)
		}
	}
}

// A batch that spent nothing has no cost line and no route lines.
func TestARecapOfABatchThatSpentNothingNamesNoRoute(t *testing.T) {
	text, spent := swarmRecapText("header", []swarmRecapRow{{id: "idle-1", snap: swarm.AgentSnapshot{ID: "idle-1"}}}, "instruction")
	if len(spent) != 0 || strings.Contains(text, "Spend by route") || strings.Contains(text, "Batch cost") {
		t.Errorf("a batch with no spend reported some:\n%s", text)
	}
}

// A backend whose running figure dropped leaves routes that sum to more than
// the sub-agent's usage. The session books what the sub-agent reports, whole,
// on the route it runs on now. It never books a part that the total does not
// hold.
func TestTheRecapBooksTheReportedUsageWhenTheRoutesDoNotSum(t *testing.T) {
	snap := swarm.AgentSnapshot{
		ID:       "reset-1",
		Provider: "anthropic", Model: "claude-opus-5-5", Reasoning: "high",
		Usage: provider.Usage{InputTokens: 3000, OutputTokens: 90, CostUSD: 0.25},
		Routes: []swarm.RouteSpend{
			{Provider: "anthropic", Model: "claude-haiku-5-5", Usage: provider.Usage{InputTokens: 6000, OutputTokens: 200, CostUSD: 0.5}, MaxPromptTokens: 6000},
			{Provider: "anthropic", Model: "claude-opus-5-5", Reasoning: "high", Usage: provider.Usage{InputTokens: 2000, OutputTokens: 40, CostUSD: 0.125}, MaxPromptTokens: 2000},
		},
	}
	text, spent := swarmRecapText("header", []swarmRecapRow{{id: snap.ID, snap: snap}}, "instruction")
	if len(spent) != 1 || spent[0].Usage != snap.Usage {
		t.Fatalf("parts = %+v, want the reported usage %+v as one part", spent, snap.Usage)
	}
	if spent[0].Route != (core.SpendRoute{Provider: "anthropic", Model: "claude-opus-5-5", Effort: "high"}) || spent[0].MaxPromptTokens != 6000 {
		t.Errorf("part = %+v, want the current route and the largest prompt of any route", spent[0])
	}
	if !strings.Contains(text, "Batch cost: $0.2500") || strings.Contains(text, "claude-haiku-5-5") {
		t.Errorf("the recap does not agree with what it booked:\n%s", text)
	}
}
