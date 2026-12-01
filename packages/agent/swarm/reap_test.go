package swarm

import (
	"context"
	"errors"
	"runtime"
	"slices"
	"testing"
	"time"
)

// at builds an event with a fixed time, so a test can place a task's end in
// the past without a clock seam.
func at(typ string, t time.Time, data map[string]any) Event {
	ev := NewEvent(typ, data)
	ev.Time = t
	return ev
}

func ingestAt(a *Agent, typ string, t time.Time, data map[string]any) {
	IngestEvent(at(typ, t, data), nil, agentSink{a: a}, a)
}

// Only an agent whose task ended long enough ago is stopped. An agent in the
// middle of a task is never a candidate, however long it has been quiet, and
// an agent that went idle a minute ago waits.
func TestReapIdleStopsOnlyAnAgentIdleByEvidence(t *testing.T) {
	f := workingSwarm(t)
	old := time.Now().Add(-2 * time.Hour)

	idle := spawnRunning(t, f)
	ingestAt(idle, "turn_start", old, map[string]any{"step": 1})
	ingestAt(idle, "task_end", old, map[string]any{"step": 1, "error": ""})

	// Quiet for two hours, but its task has not ended: a slow tool.
	busy := spawnRunning(t, f)
	ingestAt(busy, "turn_start", old, map[string]any{"step": 1})
	ingestAt(busy, "tool_call", old, map[string]any{"id": "c1", "name": "bash"})

	recent := spawnRunning(t, f)
	ingestAt(recent, "turn_start", time.Now(), map[string]any{"step": 1})
	ingestAt(recent, "task_end", time.Now(), map[string]any{"step": 1, "error": ""})

	// A fresh agent has emitted nothing. It is starting its first task.
	fresh := spawnRunning(t, f)

	got := f.ReapIdle(time.Hour)
	if !slices.Equal(got, []string{idle.ID}) {
		t.Fatalf("reaped %v, want only %s", got, idle.ID)
	}
	idle.Wait()
	if s := idle.Status(); s != StatusKilled {
		t.Fatalf("the reaped agent ended as %q, want killed", s)
	}
	for _, a := range []*Agent{busy, recent, fresh} {
		if s := a.Status(); s != StatusRunning {
			t.Fatalf("agent %s ended as %q, want it left running", a.ID, s)
		}
	}
}

// A follow-up turn restarts the clock. The agent is busy until that turn
// ends, and its idle time counts from the new end.
func TestReapIdleCountsFromTheLatestTaskEnd(t *testing.T) {
	f := workingSwarm(t)
	old := time.Now().Add(-2 * time.Hour)
	a := spawnRunning(t, f)
	ingestAt(a, "task_end", old, map[string]any{"step": 1, "error": ""})
	ingestAt(a, "user_message", time.Now(), map[string]any{})
	if got := f.ReapIdle(time.Hour); len(got) != 0 {
		t.Fatalf("reaped %v while a follow-up turn waited", got)
	}
	ingestAt(a, "task_end", time.Now(), map[string]any{"step": 2, "error": ""})
	if got := f.ReapIdle(time.Hour); len(got) != 0 {
		t.Fatalf("reaped %v a moment after its follow-up ended", got)
	}
	// An agent_stopped after the end does not restart the clock either way.
	a.mu.Lock()
	first := a.idleSince
	a.mu.Unlock()
	ingestAt(a, "agent_stopped", time.Now().Add(time.Minute), map[string]any{})
	a.mu.Lock()
	again := a.idleSince
	a.mu.Unlock()
	if !again.Equal(first) {
		t.Fatalf("a second end moved idleSince from %v to %v", first, again)
	}
}

// The reaper leaves the record in place, so a person or a session can bring
// the agent back.
func TestAReapedAgentIsResumable(t *testing.T) {
	f := workingSwarm(t)
	a := spawnRunning(t, f)
	ingestAt(a, "task_end", time.Now().Add(-2*time.Hour), map[string]any{"step": 1, "error": ""})
	if got := f.ReapIdle(time.Hour); len(got) != 1 {
		t.Fatalf("reaped %v, want the one idle agent", got)
	}
	a.Wait()
	if f.Get(a.ID) == nil {
		t.Fatal("the reaper removed the agent's record")
	}
	back, err := f.Resume(context.Background(), a.ID)
	if err != nil {
		t.Fatalf("resume a reaped agent: %v", err)
	}
	holdsSoon(t, func() bool { return back.Status() == StatusRunning })
}

// Off means off, and an agent its host retains is never reaped.
func TestReapIdleRespectsOffAndRetain(t *testing.T) {
	f := workingSwarm(t)
	old := time.Now().Add(-48 * time.Hour)
	kept := spawnRunning(t, f)
	gone := spawnRunning(t, f)
	for _, a := range []*Agent{kept, gone} {
		ingestAt(a, "task_end", old, map[string]any{"step": 1, "error": ""})
	}
	for _, off := range []time.Duration{0, -time.Minute} {
		if got := f.ReapIdle(off); len(got) != 0 {
			t.Fatalf("ReapIdle(%v) reaped %v, want nothing", off, got)
		}
	}
	f.cfg.Retain = func(a *Agent) bool { return a.ID == kept.ID }
	if got := f.ReapIdle(time.Hour); !slices.Equal(got, []string{gone.ID}) {
		t.Fatalf("reaped %v, want only %s", got, gone.ID)
	}
}

// listenAs opens the agent's inbox the way its child would, so a send from
// the swarm reaches something.
func listenAs(t *testing.T, a *Agent) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("unix sockets not supported")
	}
	l, err := Listen(a.InboxPath)
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { _ = l.Close() })
}

func idleFor(t *testing.T, f *Swarm, d time.Duration) *Agent {
	t.Helper()
	a := spawnRunning(t, f)
	ingestAt(a, "task_end", time.Now().Add(-d), map[string]any{"step": 1, "error": ""})
	return a
}

// A user turn that reaches the inbox makes the agent busy before the child
// reports it, so the reaper cannot stop a child with a turn on its way.
func TestADeliveredTurnKeepsTheReaperAway(t *testing.T) {
	f := workingSwarm(t)
	a := idleFor(t, f, 2*time.Hour)
	listenAs(t, a)
	if err := f.SendUserTurn(a.ID, "one more thing"); err != nil {
		t.Fatalf("send: %v", err)
	}
	if got := f.ReapIdle(time.Hour); len(got) != 0 {
		t.Fatalf("reaped %v right after a turn reached its inbox", got)
	}
	if !a.Snapshot().Working {
		t.Fatal("a delivered turn left the agent idle")
	}
}

// A send that fails puts the idle state back, so a child that never got the
// turn is still reaped on time.
func TestAFailedSendLeavesTheAgentIdle(t *testing.T) {
	f := workingSwarm(t)
	a := idleFor(t, f, 2*time.Hour)
	// No listener: the send fails with ErrNotReady.
	if err := f.SendUserTurn(a.ID, "lost"); !errors.Is(err, ErrNotReady) {
		t.Fatalf("send with no listener = %v, want ErrNotReady", err)
	}
	if got := f.ReapIdle(time.Hour); !slices.Equal(got, []string{a.ID}) {
		t.Fatalf("reaped %v, want %s: the turn never arrived", got, a.ID)
	}
}

// Deliveries can overlap. The idle state comes back only when the last one
// ends with none sent and no event since the first began. Two failures in
// any order restore it. One success, or a child event, keeps the agent busy.
func TestOverlappingDeliveriesRestoreTheIdleStateOnce(t *testing.T) {
	since := time.Now().Add(-2 * time.Hour)
	fresh := func() *Agent {
		a := &Agent{ID: "a1", status: StatusRunning}
		a.mu.Lock()
		a.markIdleLocked(since)
		a.mu.Unlock()
		return a
	}
	state := func(a *Agent) (bool, time.Time) {
		a.mu.Lock()
		defer a.mu.Unlock()
		return a.idle, a.idleSince
	}
	begin := func(a *Agent) func(bool) {
		finish, err := a.beginDelivery()
		if err != nil {
			t.Fatal(err)
		}
		return finish
	}

	for _, order := range [][2]int{{0, 1}, {1, 0}} {
		a := fresh()
		f := [2]func(bool){begin(a), begin(a)}
		f[order[0]](false)
		if idle, _ := state(a); idle {
			t.Fatalf("order %v: idle again while a delivery is still open", order)
		}
		f[order[1]](false)
		if idle, at := state(a); !idle || !at.Equal(since) {
			t.Fatalf("order %v: after two failures idle %v since %v, want idle since %v", order, idle, at, since)
		}
	}

	a := fresh()
	first, second := begin(a), begin(a)
	first(true)
	second(false)
	if idle, _ := state(a); idle {
		t.Fatal("one delivery reached the inbox, but the agent reads idle")
	}

	a = fresh()
	finish := begin(a)
	ingestAt(a, "task_end", time.Now(), map[string]any{"step": 1, "error": ""})
	finish(false)
	if idle, at := state(a); !idle || at.Equal(since) {
		t.Fatalf("an event during the send: idle %v since %v, want the event's time", idle, at)
	}
}

// A late task_end of the previous task sets idle again while a follow-up is
// on its way. The follow-up still keeps the reaper away: first while the send
// is open, then until the child reports the turn.
func TestALateTaskEndDoesNotExposeAFollowUp(t *testing.T) {
	f := workingSwarm(t)
	a := spawnRunning(t, f)
	old := time.Now().Add(-2 * time.Hour)
	end := map[string]any{"step": 1, "error": ""}

	finish, err := a.beginDelivery()
	if err != nil {
		t.Fatal(err)
	}
	ingestAt(a, "task_end", old, end)
	if got := f.ReapIdle(time.Hour); len(got) != 0 {
		t.Fatalf("reaped %v while a follow-up was being sent", got)
	}

	finish(true)
	ingestAt(a, "task_end", old, end)
	if got := f.ReapIdle(time.Hour); len(got) != 0 {
		t.Fatalf("reaped %v with a delivered turn the child has not reported", got)
	}

	// The child reports the turn and ends it long ago: now it may go. This
	// is the control that the reaper still works after a delivery.
	ingestAt(a, "user_message", old, map[string]any{})
	ingestAt(a, "task_end", old, map[string]any{"step": 2, "error": ""})
	if got := f.ReapIdle(time.Hour); !slices.Equal(got, []string{a.ID}) {
		t.Fatalf("reaped %v after the follow-up ended, want %s", got, a.ID)
	}
}

// When the child reports the turn before the send returns, nothing stays
// pending, so the agent can still be reaped after that turn ends.
func TestATurnReportedDuringTheSendLeavesNothingPending(t *testing.T) {
	a := &Agent{ID: "a1", status: StatusRunning}
	finish, err := a.beginDelivery()
	if err != nil {
		t.Fatal(err)
	}
	ingestAt(a, "user_message", time.Now(), map[string]any{})
	finish(true)
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.pendingTurn {
		t.Fatal("a turn the child already reported stays pending")
	}
}

// Once the reaper claimed an agent, a user turn is refused rather than sent
// to a child that is shutting down.
func TestATurnForAReapedAgentIsRefused(t *testing.T) {
	f := workingSwarm(t)
	a := idleFor(t, f, 2*time.Hour)
	listenAs(t, a)
	if got := f.ReapIdle(time.Hour); len(got) != 1 {
		t.Fatalf("reaped %v, want the idle agent", got)
	}
	if err := f.SendUserTurn(a.ID, "too late"); !errors.Is(err, ErrAgentStopped) {
		t.Fatalf("send after the reap = %v, want ErrAgentStopped", err)
	}
}

// A resumed child gets no task and waits on its inbox, so it starts idle with
// a fresh clock. It is neither reaped at once nor counted as at work.
func TestAResumedAgentStartsIdleWithAFreshClock(t *testing.T) {
	f := workingSwarm(t)
	a := idleFor(t, f, 48*time.Hour)
	if got := f.ReapIdle(time.Hour); len(got) != 1 {
		t.Fatalf("reaped %v, want the idle agent", got)
	}
	a.Wait()
	back, err := f.Resume(context.Background(), a.ID)
	if err != nil {
		t.Fatalf("resume: %v", err)
	}
	holdsSoon(t, func() bool { return back.Status() == StatusRunning })
	if back.Snapshot().Working {
		t.Fatal("a resumed agent with no turn reads as at work")
	}
	if got := f.ReapIdle(time.Hour); len(got) != 0 {
		t.Fatalf("reaped %v straight after a resume", got)
	}
	back.mu.Lock()
	since := back.idleSince
	back.mu.Unlock()
	if time.Since(since) > time.Minute {
		t.Fatalf("resumed agent idle since %v, want a fresh clock", since)
	}
}
