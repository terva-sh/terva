package swarm

import (
	"context"
	"errors"
	"testing"
	"time"
)

// A step through Remodel carries the mark and the rung to the resumed agent
// and to its meta record. A second step is refused, and the agent keeps its
// model.
func TestAStepIsMarkedAndHappensOnce(t *testing.T) {
	var starts int32
	f := newTestSwarm(t, blockingRunner(&starts))
	f.cfg.StopGrace = 50 * time.Millisecond
	defer f.StopAllAndWait(time.Second)

	a, err := f.SpawnReq(context.Background(), SpawnRequest{Task: "work", Provider: "anthropic", Model: "claude-haiku-5-5", Reasoning: "minimum", Tier: "cheap"})
	if err != nil {
		t.Fatal(err)
	}
	waitStarts(t, &starts, 1)
	mark := &StepMark{From: "anthropic claude-haiku-5-5", To: "anthropic claude-haiku-5-5", Reason: "the turn failed"}
	b, err := f.Remodel(a.ID, ModelChange{Model: "claude-haiku-5-5", ResetReasoning: true, Step: mark})
	if err != nil {
		t.Fatal(err)
	}
	if b.Reasoning != "" {
		t.Errorf("reasoning %q, want it cleared", b.Reasoning)
	}
	if got := b.Step(); got == nil || *got != *mark {
		t.Errorf("the resumed agent's mark = %+v, want %+v", got, mark)
	}
	if b.Tier != "cheap" {
		t.Errorf("the resumed agent's rung = %q, want cheap", b.Tier)
	}
	m := readMeta(t, f.cfg.Root, a.ID)
	if m.Step == nil || *m.Step != *mark || m.Tier != "cheap" {
		t.Errorf("meta step %+v, tier %q", m.Step, m.Tier)
	}

	waitStarts(t, &starts, 2)
	_, err = f.Remodel(a.ID, ModelChange{Model: "claude-sonnet-5-5", Step: &StepMark{Reason: "again"}})
	if !errors.Is(err, ErrAlreadyStepped) {
		t.Fatalf("second step err = %v, want ErrAlreadyStepped", err)
	}
	if got := f.Get(a.ID); got.Model != "claude-haiku-5-5" {
		t.Errorf("model after the refused step = %s", got.Model)
	}
}

// A refused step marks the agent and its record, and a reload keeps the mark,
// so a revived agent does not try again.
func TestARefusedStepIsMarkedAcrossAReload(t *testing.T) {
	f := newTestSwarm(t, func(a *Agent) Runner {
		return RunnerFunc(func(context.Context, Sink) error { return nil })
	})
	a, err := f.SpawnReq(context.Background(), SpawnRequest{Task: "work", Provider: "anthropic", Model: "claude-haiku-5-5", Tier: "weak"})
	if err != nil {
		t.Fatal(err)
	}
	a.Wait()
	mark := StepMark{From: "a", To: "nocred nocred-model", Reason: "the turn failed", Refused: "no credential"}
	if err := f.MarkStep(a.ID, mark); err != nil {
		t.Fatal(err)
	}
	if err := f.MarkStep(a.ID, mark); err == nil {
		t.Error("a second mark was accepted")
	}

	g := newTestSwarm(t, nil)
	g.cfg.Root = f.cfg.Root
	if _, errs := g.Reload(); len(errs) != 0 {
		t.Fatal(errs)
	}
	r := g.Get(a.ID)
	if r == nil {
		t.Fatal("the reload lost the agent")
	}
	if got := r.Step(); got == nil || *got != mark || r.Tier != "weak" {
		t.Errorf("reloaded mark %+v, rung %q", got, r.Tier)
	}
}

// The class of a task-level turn's error reaches the snapshot, and a turn
// that was asked to stop reads as interrupted.
func TestTheTurnErrorClassReachesTheSnapshot(t *testing.T) {
	a := &Agent{ID: "a"}
	for _, c := range []struct {
		data map[string]any
		want string
	}{
		{map[string]any{"step": 1, "error": "x", "error_class": "rate_limit"}, "rate_limit"},
		{map[string]any{"step": 2, "error": "x", "interrupted": true}, TurnInterrupted},
		{map[string]any{"step": 3, "error": ""}, ""},
	} {
		IngestEvent(NewEvent("task_end", c.data), nil, agentSink{a: a}, a)
		if got := a.Snapshot().TurnErrorClass; got != c.want {
			t.Errorf("class after %v = %q, want %q", c.data, got, c.want)
		}
	}
}
