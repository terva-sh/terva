package workspace

import (
	"context"
	"errors"
	"math"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"terva.sh/terva/packages/agent/swarm"
	"terva.sh/terva/packages/provider"
	"terva.sh/terva/packages/session"
	"terva.sh/terva/packages/testsupport"
)

// stallRunner stands in for four kinds of sub-agent, chosen by the task text.
// "finishes" ends its task and stays up. "fails" dies at once. "silent" opens
// a grep and stays inside it until release closes, which is the brokkr wedge.
// "chatty" sends one event for each time that pulse carries, stamped with it.
// Any other task waits until it is stopped.
//
// ⚠️ "finishes" waits for start before its task end. A child that ends before
// trackSwarmAgentEntry installs OnTurnEnd reports to nobody, and its entry
// never closes, because the process stays up.
func stallRunner(start, release <-chan struct{}, pulse <-chan time.Time) func(a *swarm.Agent) swarm.Runner {
	return func(a *swarm.Agent) swarm.Runner {
		return swarm.RunnerFunc(func(ctx context.Context, sink swarm.Sink) error {
			emit := func(typ string, data map[string]any) {
				swarm.IngestEvent(swarm.NewEvent(typ, data), nil, sink, a)
			}
			say := func(text string) {
				emit("assistant_message", map[string]any{
					"message": map[string]any{"content": []any{map[string]any{"type": "text", "text": text}}},
				})
			}
			task := a.Snapshot().Task
			switch {
			case strings.Contains(task, "finishes"):
				say("the review found two flaky tests")
				<-start
				emit("task_end", map[string]any{"step": 1, "error": "", "cost_usd": 0.015})
			case strings.Contains(task, "fails"):
				return errors.New("boom")
			case strings.Contains(task, "silent"):
				emit("turn_start", map[string]any{"step": 1})
				emit("tool_call", map[string]any{"id": "c1", "name": "grep"})
				select {
				case <-release:
				case <-ctx.Done():
					return ctx.Err()
				}
				emit("tool_result", map[string]any{"id": "c1"})
				say("the grep came back at last")
				emit("task_end", map[string]any{"step": 1, "error": "", "cost_usd": 0.02})
			case strings.Contains(task, "chatty"):
				for {
					select {
					case at := <-pulse:
						ev := swarm.NewEvent("stdout", map[string]any{"text": "building"})
						ev.Time = at
						swarm.IngestEvent(ev, nil, sink, a)
					case <-ctx.Done():
						return ctx.Err()
					}
				}
			}
			<-ctx.Done()
			return ctx.Err()
		})
	}
}

// stallSession builds a session with a state file, a swarm over stallRunner,
// and a clock and a deadline that the test drives.
func stallSession(t *testing.T, start, release <-chan struct{}, pulse <-chan time.Time) (*wsSession, *session.Session, *swarm.Swarm, *atomic.Int64) {
	t.Helper()
	tmp := testsupport.TempDir(t)
	sess, err := session.NewSession(tmp, tmp, "p", "fake-model", "test")
	if err != nil {
		t.Fatalf("session: %v", err)
	}
	if err := sess.AppendMessage(provider.Message{
		Role:    provider.RoleUser,
		Content: []provider.Content{provider.TextBlock{Text: "review the tree"}},
		Time:    time.Now(),
	}); err != nil {
		t.Fatalf("append: %v", err)
	}
	f := swarm.New(swarm.Config{
		Root:      testsupport.TempDir(t),
		RepoRoot:  tmp,
		StopGrace: 10 * time.Millisecond,
		NewRunner: stallRunner(start, release, pulse),
	})
	t.Cleanup(f.StopAll)
	s := recordSession(t, sess, &countedClient{}, "first", f)
	// A turn runs, so a report waits in the queue where the test reads it.
	s.turnCancel = func(error) {}
	clock := &atomic.Int64{}
	clock.Store(time.Now().UnixNano())
	s.swarmClock = func() time.Time { return time.Unix(0, clock.Load()) }
	s.swarmStallAfter = func() time.Duration { return 30 * time.Minute }
	return s, sess, f, clock
}

func spawnTracked(t *testing.T, s *wsSession, f *swarm.Swarm, task string) (*swarm.Agent, *swarmWatchEntry) {
	t.Helper()
	a, err := f.SpawnReq(context.Background(), swarm.SpawnRequest{Task: task, SessionID: s.id})
	if err != nil {
		t.Fatalf("spawn: %v", err)
	}
	return a, s.trackSwarmAgentEntry(a, task)
}

func entryDone(s *wsSession, e *swarmWatchEntry) bool {
	s.swarmWatchMu.Lock()
	defer s.swarmWatchMu.Unlock()
	return e.done
}

// takeReport removes the queued report the way the loop's drain does, so the
// state file drops the ids it carried.
func takeReport(t *testing.T, s *wsSession) string {
	t.Helper()
	m, ok := s.agent.ShiftQueuedMessage()
	if !ok {
		t.Fatal("no report in the queue")
	}
	s.swarmRecapLeft(m)
	return m.Text
}

func assertQueueEmpty(t *testing.T, s *wsSession, when string) {
	t.Helper()
	if q := s.agent.PendingQueuedMessages(); len(q) != 0 {
		t.Fatalf("%s: a report was queued: %q", when, q[0].Text)
	}
}

func assertDelegated(t *testing.T, s *wsSession, want float64, when string) {
	t.Helper()
	if got := s.agent.DelegatedCost().CostUSD; math.Abs(got-want) > 1e-9 {
		t.Fatalf("%s: delegated cost = %v, want %v", when, got, want)
	}
}

// The brokkr shape with every outcome beside it: one finished, one failed, one
// cancelled, and one wedged inside a grep. The finished three must not wait for
// the fourth past the deadline, and the fourth must still report when it ends.
func TestSwarmStallReportsAMixedBatch(t *testing.T) {
	start, release := make(chan struct{}), make(chan struct{})
	s, sess, f, clock := stallSession(t, start, release, nil)

	_, finished := spawnTracked(t, s, f, "a review that finishes")
	_, failed := spawnTracked(t, s, f, "a check that fails")
	cancelled, cancelledEntry := spawnTracked(t, s, f, "a refactor the user cancels")
	silent, silentEntry := spawnTracked(t, s, f, "a search that goes silent")
	close(start)
	if err := f.Stop(cancelled.ID); err != nil {
		t.Fatalf("stop: %v", err)
	}
	waitUntil(t, "three entries end", func() bool {
		return entryDone(s, finished) && entryDone(s, failed) && entryDone(s, cancelledEntry)
	})
	waitUntil(t, "the silent agent opens its grep", func() bool { return len(silent.OpenTools()) == 1 })
	assertQueueEmpty(t, s, "three of four done")

	// Inside the deadline the batch waits, as it always did.
	t0 := time.Unix(0, clock.Load())
	clock.Store(t0.Add(10 * time.Minute).UnixNano())
	s.checkSwarmStall()
	assertQueueEmpty(t, s, "ten minutes of silence")

	// Past it, the finished three report, and the silent one is named.
	clock.Store(t0.Add(31*time.Minute + 30*time.Second).UnixNano())
	s.checkSwarmStall()
	text := takeReport(t, s)
	for _, want := range []string{
		"3 of 4 sub-agent(s) finished",
		"two flaky tests",
		"boom",
		"agent " + silent.ID + ": no event for 31m",
		"inside the tool grep",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("the partial recap does not say %q:\n%s", want, text)
		}
	}
	s.swarmWatchMu.Lock()
	left := len(s.swarmWatch)
	s.swarmWatchMu.Unlock()
	if left != 1 {
		t.Fatalf("%d entries stay in the batch, want only the silent one", left)
	}
	if got := recordedBatch(t, sess).Agents; len(got) != 1 || got[0] != silent.ID {
		t.Fatalf("the state file holds %v, want only %s", got, silent.ID)
	}
	assertDelegated(t, s, 0.015, "after the partial recap")

	// Still silent, and already named: no second report.
	clock.Store(t0.Add(45 * time.Minute).UnixNano())
	s.checkSwarmStall()
	assertQueueEmpty(t, s, "the same silence a second time")

	// The grep returns, and the last entry reports through the normal path.
	close(release)
	waitUntil(t, "the silent entry ends", func() bool { return entryDone(s, silentEntry) })
	waitQueuedRecap(t, s)
	text = takeReport(t, s)
	if !strings.Contains(text, "1 sub-agent(s) finished") || !strings.Contains(text, "came back at last") {
		t.Fatalf("the last recap does not report the silent agent's findings:\n%s", text)
	}
	if strings.Contains(text, "two flaky tests") {
		t.Fatalf("the last recap repeats an entry the partial recap closed:\n%s", text)
	}
	if got := recordedBatch(t, sess).Agents; len(got) != 0 {
		t.Fatalf("the state file still holds %v", got)
	}
	// Each entry books once, so the total is the two costs and no more.
	assertDelegated(t, s, 0.035, "after the last recap")
}

// The commonest shape: one sub-agent, wedged, nothing finished. It earns one
// notice, no repeat, and a normal recap when it ends.
func TestSwarmStallNoticesALoneSilentAgent(t *testing.T) {
	start, release := make(chan struct{}), make(chan struct{})
	close(start)
	s, sess, f, clock := stallSession(t, start, release, nil)
	silent, entry := spawnTracked(t, s, f, "a search that goes silent")
	waitUntil(t, "the grep opens", func() bool { return len(silent.OpenTools()) == 1 })
	t0 := time.Unix(0, clock.Load())
	clock.Store(t0.Add(31*time.Minute + 30*time.Second).UnixNano())

	// Zero turns the report off.
	s.swarmStallAfter = func() time.Duration { return 0 }
	s.checkSwarmStall()
	assertQueueEmpty(t, s, "the deadline off")
	s.swarmStallAfter = func() time.Duration { return 30 * time.Minute }

	s.checkSwarmStall()
	text := takeReport(t, s)
	for _, want := range []string{
		"1 sub-agent(s) have sent no event for 30m or more",
		"agent " + silent.ID + ": no event for 31m",
		"inside the tool grep",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("the stall notice does not say %q:\n%s", want, text)
		}
	}
	// A notice closes nothing.
	if got := recordedBatch(t, sess).Agents; len(got) != 1 {
		t.Fatalf("the state file holds %v after a notice, want the silent id kept", got)
	}
	assertDelegated(t, s, 0, "after the notice")

	clock.Store(t0.Add(2 * time.Hour).UnixNano())
	s.checkSwarmStall()
	assertQueueEmpty(t, s, "the same silence a second time")

	close(release)
	waitUntil(t, "the entry ends", func() bool { return entryDone(s, entry) })
	waitQueuedRecap(t, s)
	if text := takeReport(t, s); !strings.Contains(text, "came back at last") {
		t.Fatalf("the recap after the stall does not carry the findings:\n%s", text)
	}
	assertDelegated(t, s, 0.02, "after the recap")
}

// A wedged sub-agent beside one that still works. The review found that the
// working peer held the wedge's name back for as long as it worked. The notice
// now names the silent one at once, and the finished findings wait for the
// peer as they always did.
func TestSwarmStallNamesASilentAgentBesideAWorkingPeer(t *testing.T) {
	start, release := make(chan struct{}), make(chan struct{})
	pulse := make(chan time.Time)
	s, sess, f, clock := stallSession(t, start, release, pulse)
	_, finished := spawnTracked(t, s, f, "a review that finishes")
	silent, _ := spawnTracked(t, s, f, "a search that goes silent")
	chatty, _ := spawnTracked(t, s, f, "a chatty build")
	close(start)
	waitUntil(t, "the review ends", func() bool { return entryDone(s, finished) })
	waitUntil(t, "the grep opens", func() bool { return len(silent.OpenTools()) == 1 })

	t0 := time.Unix(0, clock.Load())
	beat := t0.Add(31 * time.Minute)
	pulse <- beat
	waitUntil(t, "the build speaks", func() bool { _, _, last := chatty.Progress(); return last.Equal(beat) })
	clock.Store(t0.Add(31*time.Minute + 30*time.Second).UnixNano())

	s.checkSwarmStall()
	text := takeReport(t, s)
	for _, want := range []string{
		"1 sub-agent(s) have sent no event for 30m or more",
		"1 other sub-agent(s) of the batch are still at work",
		"agent " + silent.ID + ": no event for 31m",
		"inside the tool grep",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("the notice does not say %q:\n%s", want, text)
		}
	}
	for _, never := range []string{"two flaky tests", "agent " + chatty.ID} {
		if strings.Contains(text, never) {
			t.Errorf("the notice says %q, which belongs to an entry that is not silent:\n%s", never, text)
		}
	}
	// The notice closes nothing: all three stay in the batch and on record.
	s.swarmWatchMu.Lock()
	left := len(s.swarmWatch)
	s.swarmWatchMu.Unlock()
	if left != 3 {
		t.Fatalf("%d entries stay in the batch after the notice, want 3", left)
	}
	if got := recordedBatch(t, sess).Agents; len(got) != 3 {
		t.Fatalf("the state file holds %v after the notice, want all three", got)
	}
	assertDelegated(t, s, 0, "after the notice")

	s.checkSwarmStall()
	assertQueueEmpty(t, s, "the same silence a second time")

	// The build goes quiet too. Now the whole batch is silent, and the
	// finished review goes out.
	clock.Store(t0.Add(62 * time.Minute).UnixNano())
	s.checkSwarmStall()
	text = takeReport(t, s)
	for _, want := range []string{"1 of 3 sub-agent(s) finished, and 2 are still open", "two flaky tests", "agent " + chatty.ID} {
		if !strings.Contains(text, want) {
			t.Errorf("the partial recap does not say %q:\n%s", want, text)
		}
	}
	assertDelegated(t, s, 0.015, "after the partial recap")
}

func TestFmtSilence(t *testing.T) {
	for d, want := range map[time.Duration]string{
		-time.Second:               "0m",
		59 * time.Second:           "0m",
		45 * time.Minute:           "45m",
		37 * time.Hour:             "37h0m",
		90*time.Minute + time.Hour: "2h30m",
	} {
		if got := fmtSilence(d); got != want {
			t.Errorf("fmtSilence(%v) = %q, want %q", d, got, want)
		}
	}
}
