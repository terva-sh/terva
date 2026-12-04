package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"terva.sh/terva/packages/agent/internal/coretest"
	"terva.sh/terva/packages/core"
	"terva.sh/terva/packages/provider"
)

// routeLines returns the lines of a status report that name a role, in order.
func routeLines(text, role string) []string {
	var out []string
	for _, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), role+" on ") {
			out = append(out, strings.TrimSpace(line))
		}
	}
	return out
}

func runStatus(t *testing.T, ag *core.Agent) (string, map[string]any) {
	t.Helper()
	st := &StatusTool{Provider: "anthropic", Agent: ag}
	res, err := st.Execute(context.Background(), nil, nil)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	d, ok := res.Details.(map[string]any)
	if !ok {
		t.Fatalf("Details is %T, want map[string]any", res.Details)
	}
	return statusText(res), d
}

// hostSession is an agent whose own turns spent turn on the opus route. A test
// cannot run a turn here without a provider, so the host row arrives the way a
// resume brings it.
func hostSession(turn provider.Usage) *core.Agent {
	ag := coretest.NewAgent(nil, "claude-opus-5-5", "", nil, core.WithReasoning("high"))
	ag.SeedCost(turn)
	ag.SeedSpend([]core.SpendRow{{
		Role: core.SpendHost, Provider: "anthropic", Model: "claude-opus-5-5", Effort: "high",
		Count: 12, Usage: turn, MaxPromptTokens: 90_000,
	}})
	return ag
}

// The acceptance case of the route report: sub-agents on two models give one
// host line and two sub-agent lines, and the two sub-agent lines sum to the
// delegated total the report prints.
func TestStatusPrintsOneLineForEachRoleAndRoute(t *testing.T) {
	ag := hostSession(provider.Usage{InputTokens: 400_000, OutputTokens: 18_000, CostUSD: 2})
	haiku := core.SpendRoute{Provider: "anthropic", Model: "claude-haiku-5-5", Effort: "minimum"}
	flash := core.SpendRoute{Provider: "deepseek", Model: "deepseek-v4-flash"}
	ag.RecordSpend(core.Spend{Role: core.SpendSubAgent, Route: haiku, Usage: provider.Usage{InputTokens: 90_000, OutputTokens: 3000, CostUSD: 0.5}, MaxPromptTokens: 31_000})
	ag.RecordSpend(core.Spend{Role: core.SpendSubAgent, Route: haiku, Usage: provider.Usage{InputTokens: 70_000, OutputTokens: 1000, CostUSD: 0.25}, MaxPromptTokens: 52_000})
	ag.RecordSpend(core.Spend{Role: core.SpendSubAgent, Route: flash, Usage: provider.Usage{InputTokens: 20_000, OutputTokens: 500, CostUSD: 0.125}, MaxPromptTokens: 20_000})

	text, details := runStatus(t, ag)

	host := routeLines(text, "host")
	if len(host) != 1 || !strings.Contains(host[0], "anthropic claude-opus-5-5, effort high: $2.0000") {
		t.Errorf("host lines = %q, want one on the opus route\n--- output ---\n%s", host, text)
	}
	sub := routeLines(text, "sub-agent")
	if len(sub) != 2 {
		t.Fatalf("%d sub-agent line(s), want one for each of the two models\n--- output ---\n%s", len(sub), text)
	}
	for i, want := range []string{
		"sub-agent on anthropic claude-haiku-5-5, effort minimum: $0.7500 (160.0k in / 4.0k out), 2 sub-agent(s), largest prompt 52.0k",
		"sub-agent on deepseek deepseek-v4-flash: $0.1250 (20.0k in / 500 out), 1 sub-agent(s), largest prompt 20.0k",
	} {
		if sub[i] != want {
			t.Errorf("sub-agent line %d:\n got  %s\n want %s", i, sub[i], want)
		}
	}
	// The two lines sum to the delegated total the report prints above them.
	var sum float64
	for _, line := range sub {
		var cost float64
		if _, err := fmt.Sscanf(line[strings.Index(line, ": $")+3:], "%f", &cost); err != nil {
			t.Fatalf("no price in %q: %v", line, err)
		}
		sum += cost
	}
	if want := "of which delegated to sub-agents: $0.8750"; !strings.Contains(text, want) || sum != 0.875 {
		t.Errorf("the sub-agent lines sum to $%.4f, and the report must print %q\n--- output ---\n%s", sum, want, text)
	}
	if !strings.Contains(text, "spend by role and route:") {
		t.Errorf("no header over the route lines\n--- output ---\n%s", text)
	}

	// The details carry the same rows as data, under the key a reader looks for.
	raw, err := json.Marshal(details["spend_by_route"])
	if err != nil {
		t.Fatalf("spend_by_route does not marshal: %v", err)
	}
	var rows []map[string]any
	if err := json.Unmarshal(raw, &rows); err != nil || len(rows) != 3 {
		t.Fatalf("spend_by_route = %s (%v), want three rows", raw, err)
	}
	for i, row := range rows {
		for _, key := range []string{"role", "provider", "model", "effort", "count", "usage", "max_prompt_tokens"} {
			if _, ok := row[key]; !ok {
				t.Errorf("row %d of spend_by_route has no %q: %s", i, key, raw)
			}
		}
	}
	if rows[1]["role"] != "sub-agent" || rows[1]["model"] != "claude-haiku-5-5" || rows[1]["effort"] != "minimum" || rows[1]["count"] != float64(2) || rows[1]["max_prompt_tokens"] != float64(52_000) {
		t.Errorf("second row = %v, want two sub-agents on the haiku route with a largest prompt of 52000", rows[1])
	}
	total, _ := details["cumulative"].(provider.Usage)
	if got := core.SumSpend(ag.SpendByRoute(), nil); got.CostUSD != total.CostUSD || got.InputTokens != total.InputTokens {
		t.Errorf("the rows sum to %+v, and the session total in the details is %+v", got, total)
	}
}

// A session that spent on one route prints no route line: the totals above say
// all that one line would. The details still carry the row.
func TestStatusPrintsNoRouteLineForOneRoute(t *testing.T) {
	ag := hostSession(provider.Usage{InputTokens: 12_000, OutputTokens: 300, CostUSD: 0.5})

	text, details := runStatus(t, ag)
	if strings.Contains(text, "spend by role and route") || len(routeLines(text, "host")) != 0 {
		t.Errorf("a session on one route printed a route line\n--- output ---\n%s", text)
	}
	if rows, _ := details["spend_by_route"].([]core.SpendRow); len(rows) != 1 || rows[0].Role != core.SpendHost {
		t.Errorf("spend_by_route = %+v, want the one host row", details["spend_by_route"])
	}

	// Two roles on one route are still one route. The cache-aware request of a
	// compaction is such a call: it carries the session's own effort.
	same := core.SpendRoute{Provider: "anthropic", Model: "claude-opus-5-5", Effort: "high"}
	ag.RecordSpend(core.Spend{Role: core.SpendInternal, Route: same, Usage: provider.Usage{InputTokens: 50, CostUSD: 0.125}})
	if text, _ := runStatus(t, ag); strings.Contains(text, "spend by role and route") {
		t.Errorf("two roles on one route printed route lines\n--- output ---\n%s", text)
	}
}

// The effort is part of a route. A call on the session's own model that chose
// no effort ran at the model's default, which is another route than the
// session's, so it gets a line. A generated title is such a call when it runs
// on the session's model: its request names no effort.
func TestStatusCountsTheSameModelAtAnotherEffortAsAnotherRoute(t *testing.T) {
	ag := hostSession(provider.Usage{InputTokens: 12_000, OutputTokens: 300, CostUSD: 0.5})
	req := provider.Request{Model: "claude-opus-5-5"}
	ag.RecordSpend(core.Spend{Role: core.SpendInternal, Source: "title", Route: core.SpendRouteOf("anthropic", req), Usage: provider.Usage{InputTokens: 50, OutputTokens: 8, CostUSD: 0.125}})

	text, _ := runStatus(t, ag)
	internal := routeLines(text, "internal")
	if len(internal) != 1 || internal[0] != "internal on anthropic claude-opus-5-5: $0.1250 (50 in / 8 out), 1 request(s), largest prompt 50" {
		t.Errorf("internal lines = %q, want one on the model with no effort named\n--- output ---\n%s", internal, text)
	}
	if len(routeLines(text, "host")) != 1 {
		t.Errorf("no host line beside it\n--- output ---\n%s", text)
	}
}

// An advisor call in a session with no sub-agents has its own line beside the
// host line, and the report prints no delegated total.
func TestStatusPrintsAnAdvisorLineBesideTheHostLine(t *testing.T) {
	ag := hostSession(provider.Usage{InputTokens: 12_000, OutputTokens: 300, CostUSD: 0.5})
	ag.RecordSpend(core.Spend{Role: core.SpendAdvisor, Route: core.SpendRoute{Provider: "kimi", Model: "k3"}, Usage: provider.Usage{InputTokens: 6000, OutputTokens: 400, CostUSD: 0.25}})

	text, details := runStatus(t, ag)
	if len(routeLines(text, "host")) != 1 {
		t.Errorf("no host line beside the advisor line\n--- output ---\n%s", text)
	}
	advisor := routeLines(text, "advisor")
	if len(advisor) != 1 || advisor[0] != "advisor on kimi k3: $0.2500 (6.0k in / 400 out), 1 request(s), largest prompt 6.0k" {
		t.Errorf("advisor lines = %q\n--- output ---\n%s", advisor, text)
	}
	if strings.Contains(text, "delegated to sub-agents") {
		t.Errorf("an advisor call printed a delegated total\n--- output ---\n%s", text)
	}
	if d, _ := details["delegated"].(provider.Usage); d != (provider.Usage{}) {
		t.Errorf("delegated in the details = %+v, want zero", d)
	}
}

// A session that resumed from a record with no rows prints its earlier spend
// on one line that says no route was recorded.
func TestStatusPrintsEarlierSpendAsNoRouteRecorded(t *testing.T) {
	ag := coretest.NewAgent(nil, "claude-opus-5-5", "", nil)
	ag.SeedCost(provider.Usage{InputTokens: 120_000, OutputTokens: 4000, CostUSD: 3.5})
	ag.SeedSpend(nil)

	text, details := runStatus(t, ag)
	if !strings.Contains(text, "session totals: 120.0k in / 4.0k out, $3.5000") {
		t.Errorf("the resumed total is not intact\n--- output ---\n%s", text)
	}
	var lines []string
	for _, line := range strings.Split(text, "\n") {
		if strings.Contains(line, "no route recorded") {
			lines = append(lines, strings.TrimSpace(line))
		}
	}
	if len(lines) != 1 || lines[0] != "no route recorded: $3.5000 (120.0k in / 4.0k out)" {
		t.Errorf("unrecorded lines = %q, want one with the earlier spend\n--- output ---\n%s", lines, text)
	}
	if rows, _ := details["spend_by_route"].([]core.SpendRow); len(rows) != 1 || rows[0].Role != core.SpendUnrecorded {
		t.Errorf("spend_by_route = %+v, want the one unrecorded row", details["spend_by_route"])
	}
}

// A provider that prices nothing still has tokens to report, and a route that
// a caller did not name reads as such.
func TestSpendFigureAndRouteLabel(t *testing.T) {
	if got := SpendFigure(provider.Usage{InputTokens: 1500, OutputTokens: 20}); got != "1.5k in / 20 out, no price" {
		t.Errorf("unpriced figure = %q", got)
	}
	if got := RouteLabel(core.SpendRoute{}); got != "an unknown route" {
		t.Errorf("empty route label = %q", got)
	}
	if got := RouteLabel(core.SpendRoute{Provider: "kimi", Model: "k3", Effort: "off"}); got != "kimi k3, effort off" {
		t.Errorf("route label = %q", got)
	}
}

// With no agent the details still carry the key, as an empty list.
func TestStatusDetailsCarrySpendByRouteWithNoAgent(t *testing.T) {
	st := &StatusTool{Provider: "anthropic"}
	res, err := st.Execute(context.Background(), nil, nil)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	d, _ := res.Details.(map[string]any)
	rows, ok := d["spend_by_route"].([]core.SpendRow)
	if !ok || rows == nil || len(rows) != 0 {
		t.Errorf("spend_by_route = %#v, want an empty list that is not nil", d["spend_by_route"])
	}
}

// A caller that books under a role and names no model has spend on an unknown
// route. core.Agent.RecordDelegatedUsage is one such caller, and a sub-agent on
// a backend that reports no model is another. The line says so in words that
// the line for spend with no row does not use, because the two are two facts.
// The unknown route counts as a route, so the lines print beside a host on one
// model.
func TestStatusNamesAnUnknownRouteApartFromUnrecordedSpend(t *testing.T) {
	ag := hostSession(provider.Usage{InputTokens: 400_000, OutputTokens: 18_000, CostUSD: 2})
	ag.RecordDelegatedUsage(provider.Usage{InputTokens: 50_000, OutputTokens: 900, CostUSD: 0.75})

	text, _ := runStatus(t, ag)

	sub := routeLines(text, "sub-agent")
	if len(sub) != 1 || sub[0] != "sub-agent on an unknown route: $0.7500 (50.0k in / 900 out), 1 sub-agent(s)" {
		t.Errorf("sub-agent lines = %q, want one on an unknown route\n--- output ---\n%s", sub, text)
	}
	if len(routeLines(text, "host")) != 1 {
		t.Errorf("the host line is missing beside the unknown route\n--- output ---\n%s", text)
	}
	if strings.Contains(text, "no route recorded") {
		t.Errorf("spend under a role reads as spend with no row\n--- output ---\n%s", text)
	}
}
