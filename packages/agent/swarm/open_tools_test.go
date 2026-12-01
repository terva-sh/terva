package swarm

import (
	"testing"
	"time"
)

// A tool call with no result is the fact a stall report names. The brokkr
// wedge had six calls in one batch, one result back, and no task end.
func TestOpenToolsTracksCallsWithoutAResult(t *testing.T) {
	a := &Agent{ID: "a1"}
	sink := agentSink{a: a}
	t0 := time.Date(2026, 11, 27, 6, 22, 41, 0, time.UTC)
	ev := func(typ string, at time.Time, data map[string]any) Event {
		e := NewEvent(typ, data)
		e.Time = at
		return e
	}
	for _, e := range []Event{
		ev("turn_start", t0, map[string]any{"step": 1}),
		ev("tool_call", t0, map[string]any{"id": "c1", "name": "glob"}),
		ev("tool_call", t0.Add(time.Millisecond), map[string]any{"id": "c2", "name": "grep"}),
		ev("tool_result", t0.Add(30*time.Second), map[string]any{"id": "c1"}),
	} {
		IngestEvent(e, nil, sink, a)
	}

	open := a.Snapshot().OpenTools
	if len(open) != 1 || open[0].ID != "c2" || open[0].Name != "grep" || !open[0].Started.Equal(t0.Add(time.Millisecond)) {
		t.Fatalf("open tools = %+v, want only c2 grep started at its call time", open)
	}

	// The task ends, so nothing of it still runs, even a call with no result.
	IngestEvent(ev("task_end", t0.Add(time.Minute), map[string]any{"step": 1}), nil, sink, a)
	if open := a.Snapshot().OpenTools; len(open) != 0 {
		t.Fatalf("open tools after task_end = %+v, want none", open)
	}
}

// A reloaded agent reads its open calls from the log the same way.
func TestOpenToolsSurviveReplay(t *testing.T) {
	a := &Agent{ID: "a1"}
	replayEventsIntoAgent(a, []Event{
		NewEvent("tool_call", map[string]any{"id": "c1", "name": "read"}),
		NewEvent("tool_call", map[string]any{"id": "c2", "name": "grep"}),
		NewEvent("tool_result", map[string]any{"id": "c1"}),
	})
	open := a.Snapshot().OpenTools
	if len(open) != 1 || open[0].Name != "grep" {
		t.Fatalf("replayed open tools = %+v, want grep", open)
	}
}
