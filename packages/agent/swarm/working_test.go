package swarm

import (
	"context"
	"testing"
	"time"

	"terva.sh/terva/packages/provider"
)

// workingSwarm spawns agents whose runner stays up until the swarm stops, the
// way a daemon child waits on its inbox after its task ends. The test drives
// each agent's task state with events.
func workingSwarm(t *testing.T) *Swarm {
	t.Helper()
	f, _ := blockedSwarm(t)
	return f
}

func spawnRunning(t *testing.T, f *Swarm) *Agent {
	t.Helper()
	a, err := f.Spawn(context.Background(), "task")
	if err != nil {
		t.Fatal(err)
	}
	holdsSoon(t, func() bool { return a.Status() == StatusRunning })
	return a
}

func holdsSoon(t *testing.T, ok func() bool) {
	t.Helper()
	for i := 0; i < 400 && !ok(); i++ {
		time.Sleep(5 * time.Millisecond)
	}
	if !ok() {
		t.Fatal("condition never held")
	}
}

func ingest(a *Agent, typ string, data map[string]any) {
	IngestEvent(NewEvent(typ, data), nil, agentSink{a: a}, a)
}

// brokkr on 2026-11-28 reported eight sub-agents "at work" while seven sat
// idle on their inbox. A finished task with a live process is not at work.
// Its spend stays in flight until a recap books it, or it shows nowhere.
func TestInFlightSpendSkipsAnAgentWhoseTaskEnded(t *testing.T) {
	f := workingSwarm(t)
	busy := spawnRunning(t, f)
	done := spawnRunning(t, f)
	for _, a := range []*Agent{busy, done} {
		ingest(a, "turn_start", map[string]any{"step": 1})
		a.setUsage(provider.Usage{CostUSD: 0.01, InputTokens: 100})
	}
	ingest(done, "task_end", map[string]any{"step": 1, "error": ""})

	if got := done.Status(); got != StatusRunning {
		t.Fatalf("precondition: the finished child's process must still run, status %q", got)
	}
	if !busy.Snapshot().Working || done.Snapshot().Working {
		t.Fatalf("Working = busy %v, done %v; want true, false", busy.Snapshot().Working, done.Snapshot().Working)
	}
	u, n := f.InFlightSpend()
	if n != 1 || u.InputTokens != 200 {
		t.Fatalf("before the recap = %d agents, %d input tokens; want 1 at work and both spends, 200", n, u.InputTokens)
	}
	done.MarkBooked(done.Snapshot().Usage)
	u, n = f.InFlightSpend()
	if n != 1 || u.InputTokens != 100 {
		t.Fatalf("after the recap = %d agents, %d input tokens; want 1 agent, 100 tokens", n, u.InputTokens)
	}
}

// A follow-up turn puts the child back in flight until that turn ends.
func TestAFollowUpTurnIsInFlightUntilItEnds(t *testing.T) {
	f := workingSwarm(t)
	a := spawnRunning(t, f)
	ingest(a, "turn_start", map[string]any{"step": 1})
	ingest(a, "task_end", map[string]any{"step": 1, "error": ""})
	if _, n := f.InFlightSpend(); n != 0 {
		t.Fatalf("after the first task, %d in flight, want 0", n)
	}

	ingest(a, "user_message", map[string]any{})
	if _, n := f.InFlightSpend(); n != 1 {
		t.Fatalf("after a follow-up message, %d in flight, want 1", n)
	}
	ingest(a, "turn_start", map[string]any{"step": 2})
	ingest(a, "task_end", map[string]any{"step": 2, "error": ""})
	if _, n := f.InFlightSpend(); n != 0 {
		t.Fatalf("after the follow-up ends, %d in flight, want 0", n)
	}
}

// A per-turn turn_end inside a task is not the task's end. It carries "stop",
// and the task is still at work.
func TestAPerTurnEndKeepsTheTaskInFlight(t *testing.T) {
	f := workingSwarm(t)
	a := spawnRunning(t, f)
	ingest(a, "turn_start", map[string]any{"step": 1})
	ingest(a, "turn_end", map[string]any{"stop": "tool_use"})
	if !a.Snapshot().Working {
		t.Fatal("a per-turn turn_end marked the task idle")
	}
}

// Once a recap books a child, its booked spend is out of the in-flight total.
// A follow-up turn adds only what it spends.
func TestBookedSpendLeavesInFlight(t *testing.T) {
	f := workingSwarm(t)
	a := spawnRunning(t, f)
	ingest(a, "turn_start", map[string]any{"step": 1})
	a.setUsage(provider.Usage{CostUSD: 0.5, InputTokens: 1000, OutputTokens: 50})
	ingest(a, "task_end", map[string]any{"step": 1, "error": ""})
	a.MarkBooked(a.Snapshot().Usage)

	ingest(a, "user_message", map[string]any{})
	if u, n := f.InFlightSpend(); n != 1 || u != (provider.Usage{}) {
		t.Fatalf("a booked child that starts again reads %d agents / %+v, want 1 and no spend yet", n, u)
	}
	a.setUsage(provider.Usage{CostUSD: 0.7, InputTokens: 1400, OutputTokens: 80})
	u, _ := f.InFlightSpend()
	if u.InputTokens != 400 || u.OutputTokens != 30 || u.CostUSD < 0.1999 || u.CostUSD > 0.2001 {
		t.Fatalf("in-flight spend = %+v, want only the follow-up's 400 in / 30 out / $0.20", u)
	}
}

// A replayed log rebuilds the task state the same way.
func TestReplayRebuildsTheTaskState(t *testing.T) {
	a := &Agent{ID: "a1", status: StatusRunning}
	replayEventsIntoAgent(a, []Event{
		NewEvent("turn_start", map[string]any{"step": 1}),
		NewEvent("task_end", map[string]any{"step": 1, "error": ""}),
	})
	a.mu.Lock()
	idle := a.idle
	a.mu.Unlock()
	if !idle {
		t.Fatal("a replayed task end did not mark the agent idle")
	}
}
