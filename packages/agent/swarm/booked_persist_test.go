package swarm

import (
	"context"
	"encoding/json"
	"testing"

	"terva.sh/terva/packages/core"
	"terva.sh/terva/packages/provider"
	"terva.sh/terva/packages/testsupport"
)

// usageEvent builds a usage event the way a child writes it: the cumulative
// through core.UsageToWire, and back through JSON into a plain map.
func usageEvent(t *testing.T, cum provider.Usage) Event {
	t.Helper()
	b, err := json.Marshal(core.UsageToWire(cum))
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	return NewEvent("usage", map[string]any{"cumulative": m})
}

// heldSwarm is blockedSwarm on a root the caller picks, so a second swarm can
// reload the first one's agents.
func heldSwarm(t *testing.T, root string) *Swarm {
	t.Helper()
	f := New(Config{
		Root:     root,
		RepoRoot: root,
		NewRunner: func(a *Agent) Runner {
			return RunnerFunc(func(ctx context.Context, _ Sink) error {
				<-ctx.Done()
				return ctx.Err()
			})
		},
	})
	t.Cleanup(f.StopAll)
	return f
}

// TKT-01M8JFTJQ: a recap books a child, the daemon restarts, and the child is
// resumed for a follow-up turn. The booked mark must come back from the log,
// or the child's first usage event counts the booked spend in flight again.
func TestABookedMarkSurvivesAReload(t *testing.T) {
	root := testsupport.TempDir(t)
	first := heldSwarm(t, root)
	a := spawnRunning(t, first)

	booked := provider.Usage{InputTokens: 1000, OutputTokens: 100, CostUSD: 0.50}
	log, err := OpenEventLog(a.EventLogPath)
	if err != nil {
		t.Fatal(err)
	}
	IngestEvent(NewEvent("turn_start", map[string]any{"step": 1}), log, agentSink{a: a}, a)
	IngestEvent(usageEvent(t, booked), log, agentSink{a: a}, a)
	IngestEvent(NewEvent("task_end", map[string]any{"step": 1, "error": ""}), log, agentSink{a: a}, a)
	_ = log.Close()
	a.MarkBooked(a.Snapshot().Usage)
	first.StopAll()
	a.Wait()

	second := heldSwarm(t, root)
	if n, errs := second.Reload(); n != 1 || len(errs) > 0 {
		t.Fatalf("reload = %d, %v; want 1 agent", n, errs)
	}
	snap := second.Get(a.ID).Snapshot()
	if snap.Usage != booked {
		t.Fatalf("reloaded usage = %+v, want %+v from the log", snap.Usage, booked)
	}
	if snap.Unbooked != (provider.Usage{}) {
		t.Fatalf("reloaded Unbooked = %+v, want nothing: the recap booked it all", snap.Unbooked)
	}

	back, err := second.Resume(context.Background(), a.ID)
	if err != nil {
		t.Fatalf("resume: %v", err)
	}
	holdsSoon(t, func() bool { return back.Status() == StatusRunning })
	if u, _ := second.InFlightSpend(); u != (provider.Usage{}) {
		t.Fatalf("in flight right after the resume = %+v, want nothing", u)
	}

	// The follow-up turn continues the session's cumulative.
	later := provider.Usage{InputTokens: 1500, OutputTokens: 160, CostUSD: 0.80}
	ingest(back, "user_message", map[string]any{})
	IngestEvent(usageEvent(t, later), nil, agentSink{a: back}, back)
	u, n := second.InFlightSpend()
	want := provider.Usage{InputTokens: 500, OutputTokens: 60, CostUSD: 0.30}
	if n != 1 || u.InputTokens != want.InputTokens || u.OutputTokens != want.OutputTokens ||
		u.CostUSD < want.CostUSD-1e-9 || u.CostUSD > want.CostUSD+1e-9 {
		t.Fatalf("in flight after the follow-up = %d agents, %+v; want 1 and %+v", n, u, want)
	}
}

// A log from before the mark existed has no recap_booked event. Replay then
// restores the spend with no mark, which is the old reading and no worse.
func TestALogWithNoMarkReplaysUnbooked(t *testing.T) {
	a := &Agent{ID: "a1"}
	spent := provider.Usage{InputTokens: 10, CostUSD: 0.01}
	replayEventsIntoAgent(a, []Event{usageEvent(t, spent)})
	if s := a.Snapshot(); s.Usage != spent || s.Unbooked != spent {
		t.Fatalf("usage %+v, unbooked %+v; want both %+v", s.Usage, s.Unbooked, spent)
	}
}

// The same mark twice writes one event, so a recap written again after a
// restart does not grow the log.
func TestTheSameMarkIsWrittenOnce(t *testing.T) {
	f := workingSwarm(t)
	a := spawnRunning(t, f)
	u := provider.Usage{InputTokens: 5, CostUSD: 0.001}
	a.MarkBooked(u)
	a.MarkBooked(u)
	evs, err := ReadEventLog(a.EventLogPath)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, ev := range evs {
		if got, ok := bookedFromEvent(ev); ok {
			n++
			if got != u {
				t.Fatalf("logged mark %+v, want %+v", got, u)
			}
		}
	}
	if n != 1 {
		t.Fatalf("logged %d marks, want 1", n)
	}
}
