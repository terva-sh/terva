package core

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"terva.sh/terva/packages/provider"
)

// spendClient answers each request with the input size its script gives.
func spendClient(name string, inputs ...int) *scriptedClient {
	return &scriptedClient{name: name, script: func(n int, _ provider.Request) ([]provider.Event, error) {
		in := inputs[len(inputs)-1]
		if n < len(inputs) {
			in = inputs[n]
		}
		evs := saidText("done", in)
		for i, e := range evs {
			if u, ok := e.(provider.EventUsage); ok {
				u.Usage.CostUSD = float64(in) / 1000
				evs[i] = u
			}
		}
		return evs, nil
	}}
}

func prompt(t *testing.T, a *Agent, text string) {
	t.Helper()
	if err := a.Prompt(context.Background(), text, nil, func(AgentEvent) {}); err != nil {
		t.Fatalf("Prompt: %v", err)
	}
}

func rowsOf(rows []SpendRow, role SpendRole) []SpendRow {
	var out []SpendRow
	for _, r := range rows {
		if r.Role == role {
			out = append(out, r)
		}
	}
	return out
}

func sameSpend(a, b provider.Usage) bool {
	return a.InputTokens == b.InputTokens && a.OutputTokens == b.OutputTokens &&
		a.CacheReadTokens == b.CacheReadTokens && a.CacheWriteTokens == b.CacheWriteTokens &&
		nearly(a.CostUSD, b.CostUSD)
}

// The rows are the session total divided, and nothing more. A session whose
// sub-agents ran on two models has one host row and two sub-agent rows, every
// row sums to the total, and the sub-agent rows sum to the delegated total.
//
// This is the test that fails when the booking goes back to one sum for all
// routes: one sum has one sub-agent row.
func TestSpendRowsDivideTheTotalByRoleAndRoute(t *testing.T) {
	a := newTestAgent(spendClient("anthropic", 4000), "claude-opus-5-5", "", Registry{})
	prompt(t, a, "delegate the work")

	haiku := SpendRoute{Provider: "anthropic", Model: "claude-haiku-5-5", Effort: "minimum"}
	flash := SpendRoute{Provider: "deepseek", Model: "deepseek-v4-flash"}
	a.RecordSpend(Spend{Role: SpendSubAgent, Route: haiku, Usage: provider.Usage{InputTokens: 9000, OutputTokens: 300, CostUSD: 0.5}, MaxPromptTokens: 3000})
	a.RecordSpend(Spend{Role: SpendSubAgent, Route: haiku, Usage: provider.Usage{InputTokens: 7000, OutputTokens: 100, CostUSD: 0.25}, MaxPromptTokens: 5000})
	a.RecordSpend(Spend{Role: SpendSubAgent, Route: flash, Usage: provider.Usage{InputTokens: 2000, OutputTokens: 50, CostUSD: 0.125}, MaxPromptTokens: 2000})

	rows := a.SpendByRoute()
	if got := len(rowsOf(rows, SpendHost)); got != 1 {
		t.Errorf("%d host row(s), want 1: %+v", got, rows)
	}
	sub := rowsOf(rows, SpendSubAgent)
	if len(sub) != 2 {
		t.Fatalf("%d sub-agent row(s), want one for each of the two models: %+v", len(sub), rows)
	}
	if sub[0].Route() != haiku || sub[0].Count != 2 {
		t.Errorf("first sub-agent row = %+v, want two sub-agents on %+v", sub[0], haiku)
	}
	// The row carries the largest request of ANY sub-agent on the route.
	if sub[0].MaxPromptTokens != 5000 {
		t.Errorf("largest prompt on the shared route = %d, want the larger sub-agent's 5000", sub[0].MaxPromptTokens)
	}
	if sub[1].Route() != flash || sub[1].Count != 1 {
		t.Errorf("second sub-agent row = %+v, want one sub-agent on %+v", sub[1], flash)
	}
	if got, want := SumSpend(sub, nil), a.DelegatedCost(); !sameSpend(got, want) {
		t.Errorf("the sub-agent rows sum to %+v, and the delegated total is %+v", got, want)
	}
	if got, want := SumSpend(rows, nil), a.Cost(); !sameSpend(got, want) {
		t.Errorf("the rows sum to %+v, and the session total is %+v", got, want)
	}
	if un := rowsOf(rows, SpendUnrecorded); len(un) != 0 {
		t.Errorf("a session that booked every usage with a role has unrecorded spend: %+v", un)
	}
}

// Every door that adds to the session total names a role. One of each runs
// here: a turn, a compaction, a sub-agent, an internal call, and an advisor.
// A door that drops its role leaves spend in the total that no row holds, and
// it shows as the unrecorded row.
func TestEveryBookingCallNamesARole(t *testing.T) {
	client := spendClient("anthropic", 4000, 6000, 5000)
	a := newTestAgent(client, "claude-opus-5-5", "", Registry{})
	prompt(t, a, "first")
	prompt(t, a, "second")
	if _, err := a.Compact(context.Background(), 0, nil); err != nil {
		t.Fatalf("Compact: %v", err)
	}
	a.RecordSpend(Spend{Role: SpendSubAgent, Route: SpendRoute{Provider: "anthropic", Model: "claude-haiku-5-5"}, Usage: provider.Usage{InputTokens: 100, CostUSD: 0.01}})
	a.RecordSpend(Spend{Role: SpendInternal, Source: "title", Route: SpendRoute{Provider: "anthropic", Model: "claude-haiku-5-5"}, Usage: provider.Usage{InputTokens: 50, CostUSD: 0.005}})
	a.RecordSpend(Spend{Role: SpendAdvisor, Route: SpendRoute{Provider: "anthropic", Model: "claude-opus-5-5"}, Usage: provider.Usage{InputTokens: 800, CostUSD: 0.08}})
	a.RecordDelegatedUsage(provider.Usage{InputTokens: 10, CostUSD: 0.001})
	a.RecordSideChannelUsage("suggest", provider.Usage{InputTokens: 20, CostUSD: 0.002})

	rows := a.SpendByRoute()
	for _, role := range []SpendRole{SpendHost, SpendSubAgent, SpendInternal, SpendAdvisor} {
		if len(rowsOf(rows, role)) == 0 {
			t.Errorf("no %s row, so the check below would not cover that door: %+v", role, rows)
		}
	}
	if un := rowsOf(rows, SpendUnrecorded); len(un) != 0 {
		t.Fatalf("a booking call dropped its role, and its spend has no row: %+v", un)
	}
	var recorded []SpendRow
	for _, r := range rows {
		if r.Role != SpendUnrecorded {
			recorded = append(recorded, r)
		}
	}
	if got, want := SumSpend(recorded, nil), a.Cost(); !sameSpend(got, want) {
		t.Errorf("the rows with a role sum to %+v, and the session total is %+v", got, want)
	}
}

// An advisor call in a session with no sub-agents has its own row beside the
// host row, and it is not delegated spend.
func TestAdvisorSpendHasItsOwnRowAndIsNotDelegated(t *testing.T) {
	a := newTestAgent(spendClient("deepseek", 2000), "deepseek-v4-flash", "", Registry{})
	prompt(t, a, "ask the advisor")
	advisor := SpendRoute{Provider: "kimi", Model: "k3", Effort: "high"}
	a.RecordSpend(Spend{Role: SpendAdvisor, Route: advisor, Usage: provider.Usage{InputTokens: 6000, OutputTokens: 400, CostUSD: 0.3}})

	rows := a.SpendByRoute()
	if len(rows) != 2 || rows[0].Role != SpendHost || rows[1].Role != SpendAdvisor {
		t.Fatalf("rows = %+v, want a host row and an advisor row", rows)
	}
	if rows[1].Route() != advisor || rows[1].Count != 1 || rows[1].MaxPromptTokens != 6000 {
		t.Errorf("advisor row = %+v, want one call of 6000 prompt tokens on %+v", rows[1], advisor)
	}
	if got := a.DelegatedCost(); got != (provider.Usage{}) {
		t.Errorf("delegated total = %+v, want zero: an advisor is not a sub-agent", got)
	}
	if got := a.LastTurnUsage().InputTokens; got != 2000 {
		t.Errorf("context gauge = %d, want the turn's 2000: an advisor's prompt is not this session's context", got)
	}
}

// A host that changes model, or thinking effort, in the middle of a session
// has a row for each route it ran on.
func TestHostThatChangesModelHasTwoHostRows(t *testing.T) {
	first := spendClient("anthropic", 3000)
	a := newTestAgent(first, "claude-opus-5-5", "", Registry{})
	a.SetReasoning("high")
	prompt(t, a, "on the first model")

	a.SetClientAndModel(spendClient("deepseek", 1000), "deepseek", "deepseek-v4-flash")
	prompt(t, a, "on the second model")

	host := rowsOf(a.SpendByRoute(), SpendHost)
	if len(host) != 2 {
		t.Fatalf("%d host row(s), want two: %+v", len(host), host)
	}
	if want := (SpendRoute{Provider: "anthropic", Model: "claude-opus-5-5", Effort: "high"}); host[0].Route() != want {
		t.Errorf("first host route = %+v, want %+v", host[0].Route(), want)
	}
	if want := (SpendRoute{Provider: "deepseek", Model: "deepseek-v4-flash", Effort: "high"}); host[1].Route() != want {
		t.Errorf("second host route = %+v, want %+v", host[1].Route(), want)
	}
}

// The largest prompt of a route is a running maximum over single requests. A
// sum of usage cannot give it back.
func TestMaxPromptTokensIsTheLargestSingleRequest(t *testing.T) {
	a := newTestAgent(spendClient("anthropic", 2000, 9000, 4000), "claude-opus-5-5", "", Registry{})
	prompt(t, a, "small")
	prompt(t, a, "large")
	prompt(t, a, "medium")

	host := rowsOf(a.SpendByRoute(), SpendHost)
	if len(host) != 1 {
		t.Fatalf("host rows = %+v, want one", host)
	}
	if host[0].Count != 3 {
		t.Errorf("count = %d, want the three requests", host[0].Count)
	}
	if host[0].MaxPromptTokens != 9000 {
		t.Errorf("largest prompt = %d, want the larger request's 9000", host[0].MaxPromptTokens)
	}
	if host[0].Usage.InputTokens != 15000 {
		t.Errorf("input tokens = %d, want the sum 15000, or the maximum is checked against nothing", host[0].Usage.InputTokens)
	}
}

// A sub-agent booking with no figure for its largest request claims none. Its
// usage sums many requests, so its own prompt size is not a maximum.
func TestSubAgentBookingWithoutAMaximumClaimsNone(t *testing.T) {
	a := &Agent{}
	a.RecordDelegatedUsage(provider.Usage{InputTokens: 500_000, CostUSD: 2})
	rows := a.SpendByRoute()
	if len(rows) != 1 || rows[0].Role != SpendSubAgent {
		t.Fatalf("rows = %+v, want one sub-agent row", rows)
	}
	if rows[0].MaxPromptTokens != 0 {
		t.Errorf("largest prompt = %d, want 0: the booking gave no figure", rows[0].MaxPromptTokens)
	}
}

// A resumed session whose record has no rows keeps its total, and all of it is
// unrecorded. New spend then gets rows beside it, and the delegated total
// counts the new sub-agent spend alone.
func TestSeededTotalWithoutRowsIsUnrecorded(t *testing.T) {
	a := &Agent{}
	before := provider.Usage{InputTokens: 120_000, OutputTokens: 4000, CostUSD: 3.5}
	a.SeedCost(before)
	a.SeedSpend(nil)

	rows := a.SpendByRoute()
	if len(rows) != 1 || rows[0].Role != SpendUnrecorded || !sameSpend(rows[0].Usage, before) {
		t.Fatalf("rows = %+v, want one unrecorded row with the whole earlier total", rows)
	}

	a.RecordSpend(Spend{Role: SpendSubAgent, Route: SpendRoute{Provider: "anthropic", Model: "claude-haiku-5-5"}, Usage: provider.Usage{InputTokens: 1000, CostUSD: 0.1}})
	rows = a.SpendByRoute()
	if len(rows) != 2 || rows[0].Role != SpendSubAgent || rows[1].Role != SpendUnrecorded {
		t.Fatalf("rows = %+v, want the new sub-agent row and then the unrecorded row", rows)
	}
	if !sameSpend(rows[1].Usage, before) {
		t.Errorf("unrecorded row = %+v, want the earlier total %+v unchanged", rows[1].Usage, before)
	}
	if got, want := SumSpend(rows, nil), a.Cost(); !sameSpend(got, want) {
		t.Errorf("the rows sum to %+v, and the session total is %+v", got, want)
	}
}

// SeedSpend restores the delegated total from the sub-agent rows, so the one
// sum a reader checks holds after a resume.
func TestSeedSpendRestoresTheDelegatedTotal(t *testing.T) {
	a := &Agent{}
	child := provider.Usage{InputTokens: 9000, CostUSD: 0.9}
	turn := provider.Usage{InputTokens: 1000, CostUSD: 0.1}
	a.SeedCost(turn.Add(child))
	a.SeedSpend([]SpendRow{
		{Role: SpendHost, Provider: "anthropic", Model: "claude-opus-5-5", Count: 1, Usage: turn, MaxPromptTokens: 1000},
		{Role: SpendSubAgent, Provider: "anthropic", Model: "claude-haiku-5-5", Count: 1, Usage: child, MaxPromptTokens: 4000},
		// A row that a reader derived is not a booking, and it is dropped.
		{Role: SpendUnrecorded, Usage: provider.Usage{InputTokens: 7}},
	})
	if got := a.DelegatedCost(); !sameSpend(got, child) {
		t.Errorf("delegated total = %+v, want the sub-agent row's %+v", got, child)
	}
	if rows := a.SpendByRoute(); len(rows) != 2 {
		t.Errorf("rows = %+v, want the two seeded rows and no unrecorded row", rows)
	}
}

// A compaction's requests book under the internal role on the route each one
// ran on, and the result carries the same rows for the store.
func TestCompactionBooksInternalSpendAndReportsItsRows(t *testing.T) {
	a := newTestAgent(spendClient("anthropic", 4000, 30_000), "claude-opus-5-5", "", Registry{})
	prompt(t, a, "a long conversation")
	res, err := a.Compact(context.Background(), 0, nil)
	if err != nil {
		t.Fatalf("Compact: %v", err)
	}
	internal := rowsOf(a.SpendByRoute(), SpendInternal)
	if len(internal) != 1 {
		t.Fatalf("internal rows = %+v, want one for the compaction", internal)
	}
	if internal[0].Provider != "anthropic" || internal[0].Model != "claude-opus-5-5" {
		t.Errorf("compaction route = %+v, want the model the session runs on", internal[0].Route())
	}
	if got, want := SumSpend(res.Spend, nil), res.Usage; !sameSpend(got, want) {
		t.Errorf("the result's rows sum to %+v, and its usage is %+v", got, want)
	}
	if len(res.Spend) == 0 || res.Spend[0].Role != SpendInternal {
		t.Errorf("result rows = %+v, want internal rows", res.Spend)
	}
	if got, want := SumSpend(a.SpendByRoute(), nil), a.Cost(); !sameSpend(got, want) {
		t.Errorf("the rows sum to %+v, and the session total is %+v", got, want)
	}
}

// A route's effort is read off the request: an effort nobody chose is empty,
// and an explicit choice of none is "off".
func TestSpendRouteOfReadsTheEffortOffTheRequest(t *testing.T) {
	for _, tc := range []struct {
		name string
		req  provider.Request
		want string
	}{
		{"nobody chose", provider.Request{Model: "m", Reasoning: "high"}, ""},
		{"chosen", provider.Request{Model: "m", Reasoning: "hi", ReasoningSet: true}, "high"},
		{"chosen off", provider.Request{Model: "m", Reasoning: "", ReasoningSet: true}, "off"},
	} {
		if got := SpendRouteOf("p", tc.req); got != (SpendRoute{Provider: "p", Model: "m", Effort: tc.want}) {
			t.Errorf("%s: route = %+v, want effort %q", tc.name, got, tc.want)
		}
	}
}

// One effort has one spelling in the rows, whichever caller named it. A
// sub-agent's effort comes from a spawn argument and a host's from a request,
// and "min" beside "minimum" would otherwise be two routes for one.
func TestSpendRoutesHoldOneSpellingOfAnEffort(t *testing.T) {
	a := &Agent{}
	u := provider.Usage{InputTokens: 100, CostUSD: 0.25}
	for _, effort := range []string{"min", "minimum", " Minimum "} {
		a.RecordSpend(Spend{Role: SpendSubAgent, Route: SpendRoute{Provider: "anthropic", Model: "claude-haiku-5-5", Effort: effort}, Usage: u})
	}
	for _, effort := range []string{"off", "none"} {
		a.RecordSpend(Spend{Role: SpendSubAgent, Route: SpendRoute{Provider: "anthropic", Model: "claude-haiku-5-5", Effort: effort}, Usage: u})
	}
	a.RecordSpend(Spend{Role: SpendSubAgent, Route: SpendRoute{Provider: "anthropic", Model: "claude-haiku-5-5"}, Usage: u})

	rows := a.SpendByRoute()
	if len(rows) != 3 {
		t.Fatalf("rows = %+v, want one for minimum, one for off, and one for no effort chosen", rows)
	}
	for i, want := range []struct {
		effort string
		count  int
	}{{"minimum", 3}, {"off", 2}, {"", 1}} {
		if rows[i].Effort != want.effort || rows[i].Count != want.count {
			t.Errorf("row %d = effort %q, count %d; want %q, %d", i, rows[i].Effort, rows[i].Count, want.effort, want.count)
		}
	}

	// The record a store keeps names the route in the same spelling.
	store := NewMemoryTranscriptStore()
	b := &Agent{}
	b.AttachTranscriptStore(store)
	b.RecordSpend(Spend{Role: SpendSubAgent, Route: SpendRoute{Provider: "anthropic", Model: "claude-haiku-5-5", Effort: "min"}, Usage: u})
	if got := store.Transcript().Spend; len(got) != 1 || got[0].Effort != "minimum" {
		t.Errorf("stored rows = %+v, want the effort as minimum", got)
	}
}

// newFailingSummaryClient answers a turn in text and bills a summary request
// before it fails it, the way a stream that dies after its usage frame does.
func newFailingSummaryClient() *scriptedClient {
	return &scriptedClient{name: "anthropic", script: func(_ int, req provider.Request) ([]provider.Event, error) {
		if len(req.Messages) == 1 && strings.Contains(textOf(req.Messages[0]), "<conversation>") {
			return []provider.Event{
				provider.EventStart{Provider: "scripted"},
				provider.EventUsage{Usage: provider.Usage{InputTokens: 30_000, OutputTokens: 5, CostUSD: 0.5}},
				provider.EventDone{Stop: provider.StopError, Err: errors.New("the summary request was refused")},
			}, nil
		}
		evs := saidText("done", 4000)
		for i, e := range evs {
			if u, ok := e.(provider.EventUsage); ok {
				u.Usage.CostUSD = 0.25
				evs[i] = u
			}
		}
		return evs, nil
	}}
}

func textOf(m provider.Message) string {
	var sb strings.Builder
	for _, c := range m.Content {
		if tb, ok := c.(provider.TextBlock); ok {
			sb.WriteString(tb.Text)
		}
	}
	return sb.String()
}

// A compaction that fails after its request was billed writes no compaction
// record. Its spend still reaches the store, with its route, so a session that
// resumes keeps the money and knows which model spent it. Before, a resume
// right after the failure lost the spend, and a resume after the next turn
// showed it as unrecorded.
func TestAFailedCompactionKeepsItsSpendAndItsRouteAcrossAResume(t *testing.T) {
	store := NewMemoryTranscriptStore()
	live := newTestAgent(newFailingSummaryClient(), "claude-opus-5-5", "", Registry{})
	live.AttachTranscriptStore(store)
	prompt(t, live, "a long conversation")
	if _, err := live.Compact(context.Background(), 0, nil); err == nil {
		t.Fatal("the compaction did not fail, so the test has no failed spend to follow")
	}
	internal := rowsOf(live.SpendByRoute(), SpendInternal)
	if len(internal) != 1 || internal[0].Usage.InputTokens != 30_000 {
		t.Fatalf("live internal rows = %+v, want the failed request's 30000 tokens", internal)
	}

	check := func(when string) {
		t.Helper()
		resumed := newTestAgent(newFailingSummaryClient(), "claude-opus-5-5", "", Registry{})
		resumed.Resume(store.Transcript())
		if got, want := resumed.Cost(), live.Cost(); !sameSpend(got, want) {
			t.Errorf("%s: resumed total = %+v, live = %+v", when, got, want)
		}
		rows := resumed.SpendByRoute()
		if un := rowsOf(rows, SpendUnrecorded); len(un) != 0 {
			t.Errorf("%s: the failed compaction's spend resumed with no route: %+v", when, un)
		}
		got := rowsOf(rows, SpendInternal)
		if len(got) != 1 || got[0].Route() != internal[0].Route() || !sameSpend(got[0].Usage, internal[0].Usage) || got[0].MaxPromptTokens != 30_000 {
			t.Errorf("%s: resumed internal rows = %+v, want %+v", when, got, internal)
		}
		if gauge := resumed.LastTurnUsage().InputTokens; gauge != 4000 {
			t.Errorf("%s: context gauge = %d, want the turn's 4000 and not the summary request's size", when, gauge)
		}
	}
	check("right after the failure")
	prompt(t, live, "the next turn")
	check("after the next turn")
}

// A failed compaction that billed several attempts resumes with the count of
// requests that the live session holds. The store gets one record for each
// request. One record for each route would resume as one request, whatever
// the number of attempts behind it.
func TestAFailedCompactionResumesWithTheCountOfItsRequests(t *testing.T) {
	client := &scriptedClient{name: "anthropic", script: func(_ int, req provider.Request) ([]provider.Event, error) {
		if len(req.Messages) == 1 && strings.Contains(textOf(req.Messages[0]), "<conversation>") {
			// Billed, and then refused in a way that the ladder tries again.
			return []provider.Event{
				provider.EventStart{Provider: "scripted"},
				provider.EventUsage{Usage: provider.Usage{InputTokens: 30_000, OutputTokens: 5, CostUSD: 0.5}},
				provider.EventDone{Stop: provider.StopError, Err: provider.NewAPIError("anthropic", "Our servers are currently overloaded. Please try again later.", true)},
			}, nil
		}
		return saidText("done", 4000), nil
	}}
	store := NewMemoryTranscriptStore()
	live := newTestAgent(client, "claude-opus-5-5", "", Registry{})
	live.retryBaseDelay = time.Millisecond
	live.maxRetries = 2
	live.AttachTranscriptStore(store)
	prompt(t, live, "a long conversation")
	if _, err := live.Compact(context.Background(), 0, nil); err == nil {
		t.Fatal("the compaction did not fail, so the test has no failed spend to follow")
	}
	want := rowsOf(live.SpendByRoute(), SpendInternal)
	requests := 0
	for _, r := range want {
		requests += r.Count
	}
	if requests < 2 {
		t.Fatalf("live internal rows = %+v, want more than one billed attempt", want)
	}

	resumed := newTestAgent(client, "claude-opus-5-5", "", Registry{})
	resumed.Resume(store.Transcript())
	got := rowsOf(resumed.SpendByRoute(), SpendInternal)
	if len(got) != len(want) {
		t.Fatalf("resumed internal rows = %+v, want %+v", got, want)
	}
	for i := range want {
		if got[i].Route() != want[i].Route() || got[i].Count != want[i].Count || !sameSpend(got[i].Usage, want[i].Usage) || got[i].MaxPromptTokens != want[i].MaxPromptTokens {
			t.Errorf("resumed row = %+v, want %+v", got[i], want[i])
		}
	}
	if un := rowsOf(resumed.SpendByRoute(), SpendUnrecorded); len(un) != 0 {
		t.Errorf("the failed attempts resumed with no route: %+v", un)
	}
}

// The saving from the cache is money nobody paid. A total and its rows that
// differ in that figure alone leave no remainder, in either direction, so no
// row reports nothing spent on no route.
func TestADifferenceInCacheSavingsAloneIsNoUnrecordedSpend(t *testing.T) {
	spent := provider.Usage{InputTokens: 9000, OutputTokens: 300, CostUSD: 0.75, CacheSavedUSD: 0.25}
	row := SpendRow{Role: SpendHost, Provider: "anthropic", Model: "claude-opus-5-5", Count: 3, Usage: spent, MaxPromptTokens: 4000}
	for _, saved := range []float64{0.125, 0.5} {
		a := &Agent{}
		total := spent
		total.CacheSavedUSD = saved
		a.SeedCost(total)
		a.SeedSpend([]SpendRow{row})
		if rows := a.SpendByRoute(); len(rows) != 1 || rows[0].Role != SpendHost {
			t.Errorf("total saving %v beside a row saving %v: rows = %+v, want the host row alone", saved, spent.CacheSavedUSD, rows)
		}
	}

	// A real remainder still carries the saving that the rows do not hold.
	a := &Agent{}
	total := spent.Add(provider.Usage{InputTokens: 1000, CostUSD: 0.125, CacheSavedUSD: 0.5})
	a.SeedCost(total)
	a.SeedSpend([]SpendRow{row})
	un := rowsOf(a.SpendByRoute(), SpendUnrecorded)
	if len(un) != 1 || un[0].Usage.InputTokens != 1000 || !nearly(un[0].Usage.CostUSD, 0.125) || !nearly(un[0].Usage.CacheSavedUSD, 0.5) {
		t.Errorf("unrecorded rows = %+v, want the 1000 tokens with their price and their saving", un)
	}
}
