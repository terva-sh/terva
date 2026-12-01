package swarm

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"terva.sh/terva/packages/testsupport"
)

// blockingRunner runs until its context ends, and counts its starts.
func blockingRunner(starts *int32) func(a *Agent) Runner {
	return func(a *Agent) Runner {
		return RunnerFunc(func(ctx context.Context, sink Sink) error {
			atomic.AddInt32(starts, 1)
			<-ctx.Done()
			return ctx.Err()
		})
	}
}

func waitStarts(t *testing.T, starts *int32, n int32) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for atomic.LoadInt32(starts) < n {
		if time.Now().After(deadline) {
			t.Fatalf("runner started %d times, want %d", atomic.LoadInt32(starts), n)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

func readMeta(t *testing.T, root, id string) agentMeta {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(root, "agents", id, "meta.json"))
	if err != nil {
		t.Fatal(err)
	}
	var m agentMeta
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

// A running agent restarts on the new model with its session, its hooks and
// its worktree lease. The lease is not released across the restart, because
// a release reclaims a clean worktree out from under the resumed agent.
func TestRemodelRestartsARunningAgentOnTheNewModel(t *testing.T) {
	var starts int32
	spy := &acquirerSpy{dir: testsupport.TempDir(t)}
	f := newWorktreeSwarm(t, spy, blockingRunner(&starts))
	f.cfg.StopGrace = 50 * time.Millisecond
	defer f.StopAllAndWait(time.Second)

	a, err := f.SpawnReq(context.Background(), SpawnRequest{
		Task: "work", Model: "claude-opus-5-5", Provider: "anthropic", Reasoning: "high",
	})
	if err != nil {
		t.Fatal(err)
	}
	var turns int32
	a.SetOnTurnEnd(func(int, string) { atomic.AddInt32(&turns, 1) })
	waitStarts(t, &starts, 1)

	b, err := f.Remodel(a.ID, ModelChange{Model: "gpt-5", Provider: "openai"})
	if err != nil {
		t.Fatal(err)
	}
	waitStarts(t, &starts, 2)
	if b.Model != "gpt-5" || b.Provider != "openai" {
		t.Errorf("model %s/%s, want openai/gpt-5", b.Provider, b.Model)
	}
	if b.Reasoning != "high" {
		t.Errorf("reasoning %q, want the agent's own high", b.Reasoning)
	}
	if b.SessionPath != a.SessionPath || b.Dir != a.Dir || !b.Resuming {
		t.Errorf("the resumed agent left its session or worktree: %+v", b)
	}
	if got := spy.releaseCount(); got != 0 {
		t.Errorf("the lease was released %d times across the restart", got)
	}
	if m := readMeta(t, f.cfg.Root, a.ID); m.Model != "gpt-5" || m.Provider != "openai" {
		t.Errorf("meta.json holds %s/%s, want openai/gpt-5", m.Provider, m.Model)
	}
	b.mu.Lock()
	hooked := b.OnTurnEnd != nil
	b.mu.Unlock()
	if !hooked {
		t.Error("the resumed agent lost its turn-end hook")
	}

	// The lease now belongs to the resumed agent, and its end releases it once.
	if err := f.Stop(b.ID); err != nil {
		t.Fatal(err)
	}
	b.Wait()
	time.Sleep(20 * time.Millisecond)
	if got := spy.releaseCount(); got != 1 {
		t.Errorf("release count after the resumed agent stopped = %d, want 1", got)
	}
}

// An agent that already ended takes the new model and resumes. An empty
// provider keeps the agent's own.
func TestRemodelResumesAFinishedAgentAndKeepsItsProvider(t *testing.T) {
	var starts int32
	f := newTestSwarm(t, blockingRunner(&starts))
	defer f.StopAllAndWait(time.Second)
	a, err := f.SpawnReq(context.Background(), SpawnRequest{Task: "work", Model: "claude-opus-5-5", Provider: "anthropic"})
	if err != nil {
		t.Fatal(err)
	}
	waitStarts(t, &starts, 1)
	if err := f.Stop(a.ID); err != nil {
		t.Fatal(err)
	}
	a.Wait()

	b, err := f.Remodel(a.ID, ModelChange{Model: "claude-haiku-5-5", Reasoning: "low"})
	if err != nil {
		t.Fatal(err)
	}
	waitStarts(t, &starts, 2)
	if b.Model != "claude-haiku-5-5" || b.Provider != "anthropic" || b.Reasoning != "low" {
		t.Errorf("got %s/%s at %q, want anthropic/claude-haiku-5-5 at low", b.Provider, b.Model, b.Reasoning)
	}
}

// The owner of an agent's lease sets its model, so Remodel refuses the agent
// and leaves it running.
func TestRemodelRefusesAnAgentInItsOwnersLease(t *testing.T) {
	var starts int32
	f := newTestSwarm(t, blockingRunner(&starts))
	defer f.StopAllAndWait(time.Second)
	a, err := f.SpawnReq(context.Background(), SpawnRequest{Task: "work", Dir: testsupport.TempDir(t), Approval: "auto-edit"})
	if err != nil {
		t.Fatal(err)
	}
	waitStarts(t, &starts, 1)
	if _, err := f.Remodel(a.ID, ModelChange{Model: "gpt-5"}); !errors.Is(err, ErrOwnerSetsModel) {
		t.Fatalf("Remodel = %v, want ErrOwnerSetsModel", err)
	}
	if st := a.Status(); st != StatusRunning {
		t.Errorf("status %s after the refusal, want running", st)
	}
}

func TestRemodelNeedsAModelAndAnAgent(t *testing.T) {
	var starts int32
	f := newTestSwarm(t, blockingRunner(&starts))
	defer f.StopAllAndWait(time.Second)
	a, err := f.Spawn(context.Background(), "work")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Remodel(a.ID, ModelChange{Model: "  "}); err == nil {
		t.Error("a blank model was accepted")
	}
	if _, err := f.Remodel("nobody", ModelChange{Model: "gpt-5"}); err == nil {
		t.Error("an unknown agent was accepted")
	}
}
