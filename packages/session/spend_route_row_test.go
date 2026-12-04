package session

import (
	"bufio"
	"encoding/json"
	"os"
	"testing"

	"terva.sh/terva/packages/core"
	"terva.sh/terva/packages/provider"
)

// usageRowsOf reads the usage rows of a session file as raw JSON objects, so a
// test checks the keys on disk and not what this package's own decoder makes of
// them.
func usageRowsOf(t *testing.T, path string) []map[string]any {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer f.Close()
	var rows []map[string]any
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for sc.Scan() {
		var row map[string]any
		if err := json.Unmarshal(sc.Bytes(), &row); err != nil {
			t.Fatalf("row does not parse: %v", err)
		}
		if row["type"] == "usage" {
			rows = append(rows, row)
		}
	}
	return rows
}

// Every usage row names who spent it and where, beside the marks an earlier
// reader knows. Those marks keep their meaning: a sub-agent row is still
// delegated, and a row that is not a turn still has a source or the delegated
// mark, so a reader from before the role key does not take it for a turn.
func TestUsageRowsCarryRoleAndRouteBesideTheEarlierMarks(t *testing.T) {
	sess, path := seededSession(t, "s.jsonl")
	opus := core.SpendRoute{Provider: "anthropic", Model: "claude-opus-5-5", Effort: "high"}
	haiku := core.SpendRoute{Provider: "anthropic", Model: "claude-haiku-5-5", Effort: "minimum"}
	// The prices are binary fractions, so each sum below is exact whatever
	// order it is taken in.
	turn := provider.Usage{InputTokens: 4000, CostUSD: 0.5}
	child := provider.Usage{InputTokens: 9000, CostUSD: 0.25}
	side := provider.Usage{InputTokens: 60, CostUSD: 0.125}
	advice := provider.Usage{InputTokens: 700, CostUSD: 0.0625}
	cum := turn
	store := NewStore(sess)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(store.AppendUsage(core.UsageRecord{Kind: core.UsageTurn, Route: opus, Usage: turn, Cumulative: cum}))
	cum = cum.Add(child)
	must(store.AppendUsage(core.UsageRecord{Kind: core.UsageDelegated, Route: haiku, MaxPromptTokens: 3000, Usage: child, Cumulative: cum}))
	cum = cum.Add(side)
	must(store.AppendUsage(core.UsageRecord{Kind: core.UsageSideChannel, Source: "title", Route: haiku, Usage: side, Cumulative: cum}))
	cum = cum.Add(advice)
	must(store.AppendUsage(core.UsageRecord{Kind: core.UsageAdvisor, Route: opus, Usage: advice, Cumulative: cum}))
	must(sess.Close())

	rows := usageRowsOf(t, path)
	if len(rows) != 4 {
		t.Fatalf("%d usage rows, want 4", len(rows))
	}
	for i, want := range []string{"host", "sub-agent", "internal", "advisor"} {
		if rows[i]["role"] != want {
			t.Errorf("row %d: role = %v, want %q", i, rows[i]["role"], want)
		}
		route, _ := rows[i]["route"].(map[string]any)
		if route["provider"] != "anthropic" || route["model"] == nil {
			t.Errorf("row %d: route = %v, want the provider and the model", i, rows[i]["route"])
		}
	}
	if rows[0]["delegated"] != nil || rows[0]["source"] != nil {
		t.Errorf("the turn's row carries a mark of another kind: %v", rows[0])
	}
	if rows[1]["delegated"] != true {
		t.Errorf("the sub-agent row lost its delegated mark: %v", rows[1])
	}
	if rows[1]["max_prompt_tokens"] != float64(3000) {
		t.Errorf("the sub-agent row's largest prompt = %v, want 3000", rows[1]["max_prompt_tokens"])
	}
	if rows[2]["source"] != "title" {
		t.Errorf("the internal row's source = %v, want title", rows[2]["source"])
	}
	// 🔑 An earlier reader knows a row is not a turn by these two marks alone.
	if rows[3]["source"] != "advisor" {
		t.Errorf("the advisor row's source = %v, want advisor: without a source an earlier reader takes it for a turn", rows[3]["source"])
	}

	sum, err := SessionUsageSummary(path)
	if err != nil {
		t.Fatalf("SessionUsageSummary: %v", err)
	}
	if sum.ResumeContext != turn {
		t.Errorf("context gauge = %+v, want the turn's %+v", sum.ResumeContext, turn)
	}
	if len(sum.Spend) != 4 {
		t.Fatalf("spend rows = %+v, want one for each role", sum.Spend)
	}
	if got := core.SumSpend(sum.Spend, nil); got != sum.Cumulative {
		t.Errorf("the rows sum to %+v, and the cumulative usage is %+v", got, sum.Cumulative)
	}
	if sum.Spend[1].Role != core.SpendSubAgent || sum.Spend[1].MaxPromptTokens != 3000 || sum.Spend[1].Route() != haiku {
		t.Errorf("sub-agent row = %+v, want 3000 on %+v", sum.Spend[1], haiku)
	}
}

// A session record from before the rows existed has usage rows with no role.
// It resumes with its totals intact, all of its spend is unrecorded, and the
// delegated total stays what it was after a resume before this change: zero.
func TestRecordFromBeforeTheRowsResumesUnrecorded(t *testing.T) {
	path := writeRawSession(t,
		`{"type":"usage","usage":{"input_tokens":2000,"output_tokens":100,"cache_read_tokens":0,"cache_write_tokens":0,"cost_usd":0.25},"cumulative":{"input_tokens":2000,"output_tokens":100,"cache_read_tokens":0,"cache_write_tokens":0,"cost_usd":0.25}}`,
		`{"type":"usage","delegated":true,"usage":{"input_tokens":9000,"output_tokens":300,"cache_read_tokens":0,"cache_write_tokens":0,"cost_usd":1},"cumulative":{"input_tokens":11000,"output_tokens":400,"cache_read_tokens":0,"cache_write_tokens":0,"cost_usd":1.25}}`,
		`{"type":"usage","source":"next_step","usage":{"input_tokens":500,"output_tokens":20,"cache_read_tokens":0,"cache_write_tokens":0,"cost_usd":0.125},"cumulative":{"input_tokens":11500,"output_tokens":420,"cache_read_tokens":0,"cache_write_tokens":0,"cost_usd":1.375}}`,
	)

	sum, err := SessionUsageSummary(path)
	if err != nil {
		t.Fatalf("SessionUsageSummary: %v", err)
	}
	want := provider.Usage{InputTokens: 11500, OutputTokens: 420, CostUSD: 1.375}
	if sum.Cumulative != want {
		t.Fatalf("cumulative = %+v, want %+v", sum.Cumulative, want)
	}
	if len(sum.Spend) != 0 {
		t.Fatalf("spend rows = %+v, want none: no row names a role", sum.Spend)
	}
	if sum.ResumeContext.InputTokens != 2000 {
		t.Errorf("context gauge = %+v, want the turn's 2000 input tokens", sum.ResumeContext)
	}

	a := &core.Agent{}
	sum.Seed(a)
	if a.Cost() != want {
		t.Errorf("resumed total = %+v, want %+v", a.Cost(), want)
	}
	rows := a.SpendByRoute()
	if len(rows) != 1 || rows[0].Role != core.SpendUnrecorded || rows[0].Usage.InputTokens != 11500 || rows[0].Usage.OutputTokens != 420 {
		t.Fatalf("rows = %+v, want one unrecorded row with the whole earlier total", rows)
	}
	if got := a.DelegatedCost(); got != (provider.Usage{}) {
		t.Errorf("delegated total = %+v, want zero: the sub-agent rows hold none", got)
	}
}

// A session that opened before the rows existed and went on after it has both:
// rows for the new spend, and the earlier spend unrecorded.
func TestRecordWithRowsOnlyForItsLaterSpend(t *testing.T) {
	path := writeRawSession(t,
		`{"type":"usage","usage":{"input_tokens":2000,"output_tokens":0,"cache_read_tokens":0,"cache_write_tokens":0,"cost_usd":0.2},"cumulative":{"input_tokens":2000,"output_tokens":0,"cache_read_tokens":0,"cache_write_tokens":0,"cost_usd":0.2}}`,
		`{"type":"usage","role":"host","route":{"provider":"anthropic","model":"claude-opus-5-5"},"usage":{"input_tokens":3000,"output_tokens":0,"cache_read_tokens":0,"cache_write_tokens":0,"cost_usd":0.3},"cumulative":{"input_tokens":5000,"output_tokens":0,"cache_read_tokens":0,"cache_write_tokens":0,"cost_usd":0.5}}`,
	)
	sum, err := SessionUsageSummary(path)
	if err != nil {
		t.Fatalf("SessionUsageSummary: %v", err)
	}
	a := &core.Agent{}
	sum.Seed(a)
	rows := a.SpendByRoute()
	if len(rows) != 2 || rows[0].Role != core.SpendHost || rows[1].Role != core.SpendUnrecorded {
		t.Fatalf("rows = %+v, want the host row and then the unrecorded row", rows)
	}
	if rows[0].Usage.InputTokens != 3000 || rows[0].MaxPromptTokens != 3000 || rows[1].Usage.InputTokens != 2000 {
		t.Errorf("rows = %+v, want 3000 on the host route and the earlier 2000 unrecorded", rows)
	}
}

// A row that names a role and no earlier mark is still not a turn. A later
// writer may mark a row with the role alone, and the gauge must not move.
func TestRoleAloneKeepsARowOffTheContextGauge(t *testing.T) {
	path := writeRawSession(t,
		`{"type":"usage","role":"host","usage":{"input_tokens":2000,"output_tokens":0,"cache_read_tokens":0,"cache_write_tokens":0,"cost_usd":0},"cumulative":{"input_tokens":2000,"output_tokens":0,"cache_read_tokens":0,"cache_write_tokens":0,"cost_usd":0}}`,
		`{"type":"usage","role":"advisor","usage":{"input_tokens":90000,"output_tokens":0,"cache_read_tokens":0,"cache_write_tokens":0,"cost_usd":0},"cumulative":{"input_tokens":92000,"output_tokens":0,"cache_read_tokens":0,"cache_write_tokens":0,"cost_usd":0}}`,
	)
	sum, err := SessionUsageSummary(path)
	if err != nil {
		t.Fatalf("SessionUsageSummary: %v", err)
	}
	if sum.ResumeContext.InputTokens != 2000 {
		t.Errorf("context gauge = %d, want the turn's 2000 and not the advisor's 90000", sum.ResumeContext.InputTokens)
	}
	if sum.Cumulative.InputTokens != 92000 {
		t.Errorf("cumulative input = %d, want 92000", sum.Cumulative.InputTokens)
	}
}

// WriteNewTranscript writes one usage row for a whole run: the last request's
// usage beside the run's cumulative. Such a row names no role, so a resume
// does not book it as one host request and put the rows out of step.
func TestPlainAppendUsageNamesNoRole(t *testing.T) {
	sess, path := seededSession(t, "s.jsonl")
	last := provider.Usage{InputTokens: 3000}
	run := provider.Usage{InputTokens: 12000, CostUSD: 1.2}
	if err := sess.AppendUsage(last, run); err != nil {
		t.Fatalf("AppendUsage: %v", err)
	}
	if err := sess.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if rows := usageRowsOf(t, path); len(rows) != 1 || rows[0]["role"] != nil {
		t.Fatalf("rows = %v, want one usage row with no role", rows)
	}
	sum, err := SessionUsageSummary(path)
	if err != nil {
		t.Fatalf("SessionUsageSummary: %v", err)
	}
	if len(sum.Spend) != 0 || sum.Cumulative != run {
		t.Errorf("summary = %+v, want the run's cumulative and no rows", sum)
	}
}
