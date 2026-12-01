package workspace

import (
	"context"
	"math"
	"testing"

	"terva.sh/terva/packages/agent/swarm"
	"terva.sh/terva/packages/session"
	"terva.sh/terva/packages/testsupport"
)

// A daemon child keeps its process after its task ends, and the recap books
// its spend. The same dollars must not also read as in flight. A follow-up
// turn puts the child back in flight with only what that turn spends.
func TestARecapBookedChildLeavesInFlightSpend(t *testing.T) {
	tmp := testsupport.TempDir(t)
	sess, err := session.NewSession(tmp, tmp, "p", "fake-model", "test")
	if err != nil {
		t.Fatalf("session: %v", err)
	}
	t.Cleanup(func() { sess.Close() })
	// start holds the task until the watch is on. A task that ends before
	// trackSwarmAgent sets the turn-end hook is never reported.
	start, followUp := make(chan struct{}), make(chan struct{})
	usage := func(cost float64) swarm.Event {
		return swarm.NewEvent("usage", map[string]any{
			"cumulative": map[string]any{"input": float64(1000), "output": float64(100), "cost_usd": cost},
		})
	}
	f := swarm.New(swarm.Config{
		Root:     testsupport.TempDir(t),
		RepoRoot: tmp,
		NewRunner: func(a *swarm.Agent) swarm.Runner {
			return swarm.RunnerFunc(func(ctx context.Context, sink swarm.Sink) error {
				select {
				case <-start:
				case <-ctx.Done():
					return ctx.Err()
				}
				swarm.IngestEvent(swarm.NewEvent("turn_start", map[string]any{"step": float64(1)}), nil, sink, a)
				swarm.IngestEvent(usage(0.25), nil, sink, a)
				sink.Result("the answer")
				swarm.IngestEvent(swarm.NewEvent("task_end", map[string]any{"step": float64(1), "error": ""}), nil, sink, a)
				select {
				case <-followUp:
				case <-ctx.Done():
					return ctx.Err()
				}
				swarm.IngestEvent(swarm.NewEvent("user_message", map[string]any{}), nil, sink, a)
				swarm.IngestEvent(usage(0.40), nil, sink, a)
				<-ctx.Done()
				return ctx.Err()
			})
		},
	})
	defer f.StopAll()
	s := recordSession(t, sess, &countedClient{}, "first", f)

	a, err := f.Spawn(context.Background(), "one task")
	if err != nil {
		t.Fatalf("spawn: %v", err)
	}
	s.trackSwarmAgent(a, "one task")
	close(start)
	waitUntil(t, "the recap books the spend", func() bool { return s.agent.DelegatedCost().CostUSD > 0 })

	if got := a.Status(); got != swarm.StatusRunning {
		t.Fatalf("precondition: the child's process must outlive its task, status %q", got)
	}
	if got := s.agent.DelegatedCost().CostUSD; math.Abs(got-0.25) > 1e-9 {
		t.Fatalf("delegated = $%.4f, want the recap's $0.2500", got)
	}
	if u, n := f.InFlightSpend(); n != 0 || u.CostUSD != 0 {
		t.Fatalf("a booked, idle child reads %d in flight at $%.4f, want 0 and $0", n, u.CostUSD)
	}
	if info := taskInfo(a.Snapshot()); !info.Idle || info.Status != string(swarm.StatusRunning) {
		t.Fatalf("the tasks pane row = status %q, idle %v; want running and idle", info.Status, info.Idle)
	}

	close(followUp)
	waitUntil(t, "the follow-up spends", func() bool { return a.Snapshot().Usage.CostUSD > 0.3 })
	u, n := f.InFlightSpend()
	if n != 1 || math.Abs(u.CostUSD-0.15) > 1e-9 {
		t.Fatalf("the follow-up reads %d in flight at $%.4f, want 1 at its own $0.1500", n, u.CostUSD)
	}
	if taskInfo(a.Snapshot()).Idle {
		t.Fatal("the tasks pane reads a child in its follow-up turn as idle")
	}
	if got := s.agent.DelegatedCost().CostUSD; math.Abs(got-0.25) > 1e-9 {
		t.Fatalf("delegated moved to $%.4f during the follow-up, want $0.2500", got)
	}
}
