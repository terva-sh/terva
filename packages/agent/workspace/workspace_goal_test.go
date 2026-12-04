package workspace

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"terva.sh/terva/packages/agent/config"
	"terva.sh/terva/packages/agent/ctrlproto"
	"terva.sh/terva/packages/agent/goal"
	"terva.sh/terva/packages/agent/swarm"
	"terva.sh/terva/packages/core"
	"terva.sh/terva/packages/provider"
	"terva.sh/terva/packages/session"
)

// goalClient answers every request with text. It can report a cost, block
// until its turn is cancelled, and run a hook while the turn is live, which is
// how a test plays the model calling the goal tool's entry points.
type goalClient struct {
	mu    sync.Mutex
	calls int
	cost  float64
	block bool
	// failOnCancel makes a blocked request end with an error when its turn
	// is cancelled, as a real provider can, instead of a quiet close.
	failOnCancel bool
	during       func(n int)
}

func (c *goalClient) Name() string { return "goal-fake" }

func (c *goalClient) Stream(ctx context.Context, req provider.Request) (<-chan provider.Event, error) {
	c.mu.Lock()
	c.calls++
	n, cost, block, during, failOnCancel := c.calls, c.cost, c.block, c.during, c.failOnCancel
	c.mu.Unlock()
	out := make(chan provider.Event, 4)
	go func() {
		defer close(out)
		if during != nil {
			during(n)
		}
		if cost > 0 {
			out <- provider.EventUsage{Usage: provider.Usage{InputTokens: 10, OutputTokens: 2, CostUSD: cost}}
		}
		if block {
			<-ctx.Done()
			if failOnCancel {
				out <- provider.EventDone{Err: context.Cause(ctx)}
			}
			return
		}
		out <- provider.EventDone{Stop: provider.StopEnd, Message: provider.Message{
			Role:    provider.RoleAssistant,
			Content: []provider.Content{provider.TextBlock{Text: "working on it"}},
		}}
	}()
	return out, nil
}

func (c *goalClient) callCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.calls
}

// scriptedChecks returns a runner that answers from a script, repeating the
// last entry, and counts its runs.
type scriptedChecks struct {
	mu   sync.Mutex
	runs int
	seq  []goalCheckResult
	// gate, when set, blocks each run until the context ends.
	gate bool
}

func (sc *scriptedChecks) run(ctx context.Context, _ string, _ time.Duration) goalCheckResult {
	sc.mu.Lock()
	i := sc.runs
	sc.runs++
	gate := sc.gate
	sc.mu.Unlock()
	if gate {
		<-ctx.Done()
		return goalCheckResult{Err: ctx.Err().Error()}
	}
	if i >= len(sc.seq) {
		i = len(sc.seq) - 1
	}
	return sc.seq[i]
}

func fail(out string) goalCheckResult { return goalCheckResult{Ran: true, Output: out} }
func pass() goalCheckResult           { return goalCheckResult{Ran: true, Pass: true, Output: "ok"} }

func newGoalSession(t *testing.T, cl provider.Client, checks *scriptedChecks) *wsSession {
	t.Helper()
	s := newTurnTestSession(t, cl)
	s.cwd = filepath.Dir(s.sess.Path)
	s.agent.AttachTranscriptStore(session.NewStore(s.sess))
	// buildSession wires this in production; the turn harness does not run it.
	s.agent.AddEventObserver(func(ev core.AgentEvent) {
		if u, ok := ev.(core.EvUsage); ok {
			s.goalUsage(u.Cumulative.CostUSD)
		}
	})
	if checks != nil {
		s.goal.run = checks.run
	}
	return s
}

func waitGoal(t *testing.T, s *wsSession, what string, ok func(g *goal.Goal) bool) *goal.Goal {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if g := s.goalSnapshot(); g != nil && ok(g) {
			return g
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s; goal = %+v", what, s.goalSnapshot())
	return nil
}

func ended(g *goal.Goal) bool { return g.State == goal.StateEnded }

func goalNudges(s *wsSession) []string {
	var out []string
	for _, m := range s.agent.Messages() {
		if m.Role == provider.RoleUser && m.Meta[core.MetaSource] == ctrlproto.QueueSourceGoalNudge {
			var b strings.Builder
			for _, c := range m.Content {
				if tb, ok := c.(provider.TextBlock); ok {
					b.WriteString(tb.Text)
				}
			}
			out = append(out, b.String())
		}
	}
	return out
}

func TestGoalNudgesUntilTheCheckPasses(t *testing.T) {
	checks := &scriptedChecks{seq: []goalCheckResult{fail("FAIL TestA (0.1s)"), fail("FAIL TestB (0.2s)"), pass()}}
	cl := &goalClient{}
	s := newGoalSession(t, cl, checks)

	if err := s.startGoal(goalSpec{Objective: "make the tests pass", Check: "go test ./..."}); err != nil {
		t.Fatal(err)
	}
	g := waitGoal(t, s, "the goal to end", ended)
	waitIdle(t, s)
	if g.Outcome != goal.OutcomeVerified || g.Attempts != 2 {
		t.Fatalf("outcome %q after %d attempts, want verified after 2", g.Outcome, g.Attempts)
	}
	nudges := goalNudges(s)
	if len(nudges) != 2 {
		t.Fatalf("got %d goal messages, want the opening and one nudge: %q", len(nudges), nudges)
	}
	if !strings.HasPrefix(nudges[0], goalTag) || !strings.Contains(nudges[0], "make the tests pass") || !strings.Contains(nudges[0], "go test ./...") {
		t.Fatalf("opening message: %q", nudges[0])
	}
	if !strings.Contains(nudges[1], "not met yet") || !strings.Contains(nudges[1], "FAIL TestB") {
		t.Fatalf("rung 1 nudge does not quote the check output: %q", nudges[1])
	}
	// The state turns ended under the goal lock, and the end row is written
	// just after it, so the file can lag the state for a moment.
	wants := []string{`"event":"start"`, `"event":"check"`, `"event":"rung"`, `"event":"end"`}
	deadline := time.Now().Add(5 * time.Second)
	for {
		raw, _ := os.ReadFile(s.sess.Path)
		var missing []string
		for _, want := range wants {
			if !strings.Contains(string(raw), want) {
				missing = append(missing, want)
			}
		}
		if len(missing) == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("session file has no goal row with %s", strings.Join(missing, ", "))
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestAPassingCheckBeforeTheFirstPromptEndsAPlainGoal(t *testing.T) {
	cl := &goalClient{}
	s := newGoalSession(t, cl, &scriptedChecks{seq: []goalCheckResult{pass()}})
	if err := s.startGoal(goalSpec{Objective: "already green", Check: "true"}); err != nil {
		t.Fatal(err)
	}
	g := waitGoal(t, s, "the goal to end", ended)
	if g.Outcome != goal.OutcomeVerified || cl.callCount() != 0 {
		t.Fatalf("outcome %q with %d model calls, want verified with none", g.Outcome, cl.callCount())
	}
}

func TestTheSameFailureClimbsToTheTopRungAndStops(t *testing.T) {
	cl := &goalClient{}
	s := newGoalSession(t, cl, &scriptedChecks{seq: []goalCheckResult{fail("FAIL TestA (0.10s)")}})
	if err := s.startGoal(goalSpec{Objective: "fix A", Check: "go test"}); err != nil {
		t.Fatal(err)
	}
	g := waitGoal(t, s, "the goal to end", ended)
	waitIdle(t, s)
	if g.Outcome != goal.OutcomeStuck || g.Rung != goal.TopRung {
		t.Fatalf("outcome %q rung %d, want stuck at the top rung", g.Outcome, g.Rung)
	}
	nudges := goalNudges(s)
	if len(nudges) != 3 {
		t.Fatalf("got %d goal messages, want opening, rung 1, rung 2: %q", len(nudges), nudges)
	}
	if !strings.Contains(nudges[2], "Do not try the same fix again") {
		t.Fatalf("rung 2 nudge: %q", nudges[2])
	}
}

// An interrupt pauses the goal. A turn that a wake or any other message runs
// afterwards leaves it paused, and the goal tool's entry points refuse during
// that turn, so nothing but a person's resume brings it back.
func TestAPausedGoalStaysPausedThroughAnotherTurn(t *testing.T) {
	cl := &goalClient{block: true}
	s := newGoalSession(t, cl, nil)
	if err := s.startGoal(goalSpec{Objective: "long work"}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the goal's first turn", func() bool { return s.busy() })
	s.interruptTurn()
	waitGoal(t, s, "the goal to pause", func(g *goal.Goal) bool { return g.State == goal.StatePaused })
	waitIdle(t, s)

	refusals := make(chan []error, 1)
	cl.mu.Lock()
	cl.block = false
	cl.during = func(int) {
		_, doneErr := s.goalDone("done")
		_, waitErr := s.goalWait(time.Minute, "ci")
		refusals <- []error{doneErr, waitErr, s.goalBlocked("stuck")}
	}
	cl.mu.Unlock()
	s.queueFrom(ctrlproto.QueueSourceTalkootDelivery, "a wake")
	waitIdle(t, s)

	for i, err := range <-refusals {
		if err == nil {
			t.Errorf("entry point %d accepted a call on a paused goal", i)
		}
	}
	time.Sleep(50 * time.Millisecond)
	waitIdle(t, s)
	if g := s.goalSnapshot(); g.State != goal.StatePaused {
		t.Fatalf("goal state %q after the wake's turn, want paused", g.State)
	}
	if n := len(goalNudges(s)); n != 1 {
		t.Fatalf("got %d goal messages, want only the opening", n)
	}
}

func TestAPersonsQueuedMessageRunsBeforeTheNudge(t *testing.T) {
	release := make(chan struct{})
	cl := &goalClient{}
	cl.during = func(n int) {
		if n == 1 {
			<-release
		}
	}
	s := newGoalSession(t, cl, &scriptedChecks{seq: []goalCheckResult{fail("a"), fail("b"), pass()}})
	if err := s.startGoal(goalSpec{Objective: "x", Check: "c"}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the goal's first turn", func() bool { return s.busy() })
	s.queue("a question from me")
	close(release)
	waitGoal(t, s, "the goal to end", ended)
	waitIdle(t, s)

	var order []string
	for _, m := range s.agent.Messages() {
		if m.Role != provider.RoleUser {
			continue
		}
		if m.Meta[core.MetaSource] == ctrlproto.QueueSourceGoalNudge {
			order = append(order, "goal")
		} else {
			order = append(order, "person")
		}
	}
	if len(order) < 3 || order[0] != "goal" || order[1] != "person" || order[2] != "goal" {
		t.Fatalf("message order %v, want goal, person, goal", order)
	}
}

func TestTheWallClockCancelsARunningTurn(t *testing.T) {
	cl := &goalClient{block: true}
	s := newGoalSession(t, cl, nil)
	if err := s.startGoal(goalSpec{Objective: "x", MaxTime: 150 * time.Millisecond}); err != nil {
		t.Fatal(err)
	}
	g := waitGoal(t, s, "the goal to end", ended)
	waitIdle(t, s)
	if g.Outcome != goal.OutcomeOutOfTime {
		t.Fatalf("outcome %q, want out-of-time", g.Outcome)
	}
}

func TestTheWallClockStopsARunningCheck(t *testing.T) {
	checks := &scriptedChecks{gate: true}
	s := newGoalSession(t, &goalClient{}, checks)
	if err := s.startGoal(goalSpec{Objective: "x", Check: "sleep 999", MaxTime: 150 * time.Millisecond}); err != nil {
		t.Fatal(err)
	}
	g := waitGoal(t, s, "the goal to end", ended)
	if g.Outcome != goal.OutcomeOutOfTime {
		t.Fatalf("outcome %q, want out-of-time", g.Outcome)
	}
}

func TestTheWallClockEndsAWait(t *testing.T) {
	cl := &goalClient{}
	var s *wsSession
	cl.during = func(n int) {
		if n == 1 {
			_, _ = s.goalWait(time.Hour, "ci is running")
		}
	}
	s = newGoalSession(t, cl, &scriptedChecks{seq: []goalCheckResult{fail("pending")}})
	if err := s.startGoal(goalSpec{Objective: "x", Check: "ci", MaxTime: 300 * time.Millisecond}); err != nil {
		t.Fatal(err)
	}
	g := waitGoal(t, s, "the goal to end", ended)
	if g.Outcome != goal.OutcomeOutOfTime {
		t.Fatalf("outcome %q, want out-of-time", g.Outcome)
	}
}

func TestTheCostCapCancelsALongTurn(t *testing.T) {
	cl := &goalClient{cost: 1.0, block: true}
	s := newGoalSession(t, cl, nil)
	if err := s.startGoal(goalSpec{Objective: "x", MaxCostUSD: 0.5}); err != nil {
		t.Fatal(err)
	}
	g := waitGoal(t, s, "the goal to end", ended)
	waitIdle(t, s)
	if g.Outcome != goal.OutcomeOutOfBudget {
		t.Fatalf("outcome %q, want out-of-budget", g.Outcome)
	}
}

func TestACheckThatCannotRunOrIsDeniedPausesTheGoal(t *testing.T) {
	for name, res := range map[string]goalCheckResult{
		"error":  {Err: "exec: not found"},
		"denied": {Denied: true, Err: "tool call refused by user"},
	} {
		t.Run(name, func(t *testing.T) {
			s := newGoalSession(t, &goalClient{}, &scriptedChecks{seq: []goalCheckResult{res}})
			if err := s.startGoal(goalSpec{Objective: "x", Check: "c"}); err != nil {
				t.Fatal(err)
			}
			g := waitGoal(t, s, "the goal to pause", func(g *goal.Goal) bool { return g.State == goal.StatePaused })
			if g.Attempts != 0 || g.Reason == "" {
				t.Fatalf("attempts %d reason %q, want no attempt and a reason", g.Attempts, g.Reason)
			}
		})
	}
}

func TestStopEndsTheGoalAndCancelsTheTurn(t *testing.T) {
	cl := &goalClient{block: true}
	s := newGoalSession(t, cl, nil)
	if err := s.startGoal(goalSpec{Objective: "x"}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the goal's first turn", func() bool { return s.busy() })
	if err := s.stopGoal(); err != nil {
		t.Fatal(err)
	}
	waitIdle(t, s)
	if g := s.goalSnapshot(); g.Outcome != goal.OutcomeStopped {
		t.Fatalf("outcome %q, want stopped", g.Outcome)
	}
	if err := s.resumeGoal(); err == nil || !strings.Contains(err.Error(), "stopped") {
		t.Fatalf("resume of a stopped goal: %v, want an error naming why it ended", err)
	}
	if err := s.stopGoal(); err == nil {
		t.Fatal("a second stop succeeded")
	}
}

func TestADoneClaimEndsAGoalWithoutACheckAsSelfChecked(t *testing.T) {
	cl := &goalClient{}
	var s *wsSession
	cl.during = func(int) { _, _ = s.goalDone("tests pass locally") }
	s = newGoalSession(t, cl, nil)
	if err := s.startGoal(goalSpec{Objective: "x"}); err != nil {
		t.Fatal(err)
	}
	g := waitGoal(t, s, "the goal to end", ended)
	if g.Outcome != goal.OutcomeSelfChecked {
		t.Fatalf("outcome %q, want self-checked", g.Outcome)
	}
}

func TestBlockedEndsTheGoalWithTheReason(t *testing.T) {
	cl := &goalClient{}
	var s *wsSession
	cl.during = func(int) { _ = s.goalBlocked("needs a credential only a person has") }
	s = newGoalSession(t, cl, &scriptedChecks{seq: []goalCheckResult{fail("x")}})
	if err := s.startGoal(goalSpec{Objective: "x", Check: "c"}); err != nil {
		t.Fatal(err)
	}
	g := waitGoal(t, s, "the goal to end", ended)
	if g.Outcome != goal.OutcomeBlocked || !strings.Contains(g.Reason, "credential") {
		t.Fatalf("outcome %q reason %q", g.Outcome, g.Reason)
	}
}

// After a restart, a running goal comes back paused, and one whose wall
// clock ran out while terva was down ends instead.
func TestARestoredGoalComesBackPausedOrEnded(t *testing.T) {
	for _, tc := range []struct {
		name    string
		left    time.Duration
		state   goal.State
		outcome goal.Outcome
	}{
		{"time left", time.Hour, goal.StatePaused, ""},
		{"deadline passed", -time.Minute, goal.StateEnded, goal.OutcomeOutOfTime},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newGoalSession(t, &goalClient{}, nil)
			g := goal.New("x", goal.KindPlain, "", nil, time.Now().Add(-2*time.Hour), 2*time.Hour+tc.left, 0, 0)
			b, _ := json.Marshal(g)
			state := session.LoadSessionState(s.sess.StatePath())
			state.SetGoal(b)
			if err := session.SaveSessionState(s.sess.StatePath(), state); err != nil {
				t.Fatal(err)
			}
			s.restoreGoal()
			got := s.goalSnapshot()
			if got.State != tc.state || got.Outcome != tc.outcome {
				t.Fatalf("restored state %q outcome %q, want %q %q", got.State, got.Outcome, tc.state, tc.outcome)
			}
			if tc.state == goal.StateEnded {
				if err := s.resumeGoal(); err == nil {
					t.Fatal("resume of an expired goal succeeded")
				}
			}
		})
	}
}

func TestResumeChecksTheDeadline(t *testing.T) {
	s := newGoalSession(t, &goalClient{}, nil)
	now := time.Now()
	s.goal.now = func() time.Time { return now }
	if err := s.startGoal(goalSpec{Objective: "x", MaxTime: time.Hour}); err != nil {
		t.Fatal(err)
	}
	waitIdle(t, s)
	s.goal.mu.Lock()
	s.pauseGoalLocked("test")
	s.goal.mu.Unlock()
	now = now.Add(2 * time.Hour)
	if err := s.resumeGoal(); err == nil || !strings.Contains(err.Error(), "out of time") {
		t.Fatalf("resume past the deadline: %v", err)
	}
	if g := s.goalSnapshot(); g.Outcome != goal.OutcomeOutOfTime {
		t.Fatalf("outcome %q, want out-of-time", g.Outcome)
	}
}

func TestResolveGoalCheck(t *testing.T) {
	c, err := resolveGoalCheck("@ci", 0, goalPolicy(map[string]string{"ci": "just ci"}, 10*time.Minute, ""))
	if err != nil || c.Command != "just ci" || c.Preset != "ci" || c.Timeout != 10*time.Minute {
		t.Fatalf("preset: %+v %v", c, err)
	}
	if _, err := resolveGoalCheck("@nope", 0, goalPolicy(nil, time.Minute, "")); err == nil || !strings.Contains(err.Error(), "project configuration") {
		t.Fatalf("missing preset: %v", err)
	}
	if _, err := resolveGoalCheck("go test", 0, goalPolicy(nil, 0, "bad timeout")); err == nil {
		t.Fatal("a broken goal_check_timeout did not refuse a goal that would use it")
	}
	if c, err := resolveGoalCheck("go test", 20*time.Minute, goalPolicy(nil, 0, "bad timeout")); err != nil || c.Timeout != 20*time.Minute {
		t.Fatalf("an explicit timeout beats a broken key: %+v %v", c, err)
	}
	if c, _ := resolveGoalCheck("  ", 0, goalPolicy(nil, time.Minute, "")); c != nil {
		t.Fatal("an empty check is a self-check goal")
	}
}

func TestCleanCheckOutputDropsTheBashFrame(t *testing.T) {
	text := "$ go test ./...\n\n--- FAIL: TestA\nsee /tmp/spill-123.txt\n[exit 1] (full output: /tmp/spill-123.txt — read it)  Took 4.2s"
	got := cleanCheckOutput(text, "/tmp/spill-123.txt")
	if got != "--- FAIL: TestA\nsee <full output>" {
		t.Fatalf("cleaned output %q", got)
	}
}

func goalPolicy(checks map[string]string, timeout time.Duration, problem string) config.GoalCheckPolicy {
	if checks == nil {
		checks = map[string]string{}
	}
	return config.GoalCheckPolicy{Checks: checks, Timeout: timeout, Problem: problem}
}

// The goal's nudges carry their own tag, so a transcript tells them from the
// swarm hold and the open-work gate.
func TestTheGoalTagIsDistinct(t *testing.T) {
	for _, other := range []string{swarmHoldTag, swarm.OpenWorkGateTag} {
		if goalTag == other || strings.Contains(other, goalTag) || strings.Contains(goalTag, other) {
			t.Fatalf("the goal tag %q overlaps %q", goalTag, other)
		}
	}
}

// A goal that ends inside an evaluation must not leave the next goal in the
// same session unable to evaluate (the review on #1812, finding 1).
func TestASecondGoalInTheSameSessionStillEvaluates(t *testing.T) {
	checks := &scriptedChecks{seq: []goalCheckResult{fail("a"), pass()}}
	s := newGoalSession(t, &goalClient{}, checks)
	if err := s.startGoal(goalSpec{Objective: "first", Check: "c"}); err != nil {
		t.Fatal(err)
	}
	waitGoal(t, s, "the first goal to end", ended)
	waitIdle(t, s)

	checks.mu.Lock()
	checks.runs, checks.seq = 0, []goalCheckResult{fail("x"), fail("y"), pass()}
	checks.mu.Unlock()
	if err := s.startGoal(goalSpec{Objective: "second", Check: "c"}); err != nil {
		t.Fatal(err)
	}
	g := waitGoal(t, s, "the second goal to end", ended)
	if g.Outcome != goal.OutcomeVerified || g.Attempts != 2 {
		t.Fatalf("second goal: outcome %q after %d attempts, want verified after 2", g.Outcome, g.Attempts)
	}
}

// A done claim made in a turn that a person interrupted does not survive the
// pause: the resumed turn needs its own (the review on #1812, finding 3).
func TestAClaimDoesNotSurviveAPause(t *testing.T) {
	cl := &goalClient{block: true}
	var s *wsSession
	cl.during = func(n int) {
		if n == 1 {
			_, _ = s.goalDone("claimed, then interrupted")
		}
	}
	s = newGoalSession(t, cl, nil)
	if err := s.startGoal(goalSpec{Objective: "x"}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the goal's first turn", func() bool { return s.busy() })
	s.interruptTurn()
	waitGoal(t, s, "the goal to pause", func(g *goal.Goal) bool { return g.State == goal.StatePaused })
	waitIdle(t, s)

	cl.mu.Lock()
	cl.block, cl.during = false, nil
	cl.mu.Unlock()
	if err := s.resumeGoal(); err != nil {
		t.Fatal(err)
	}
	g := waitGoal(t, s, "an evaluation after the resume", func(g *goal.Goal) bool { return g.Attempts >= 1 })
	if g.State == goal.StateEnded && g.Outcome == goal.OutcomeSelfChecked {
		t.Fatal("the resumed goal ended on a done claim from the interrupted turn")
	}
	_ = s.stopGoal()
	waitIdle(t, s)
}

// A goal message for a generation that has ended starts no turn (the review
// on #1812, finding 2).
func TestAStaleGenerationQueuesNothing(t *testing.T) {
	cl := &goalClient{block: true}
	s := newGoalSession(t, cl, nil)
	if err := s.startGoal(goalSpec{Objective: "x"}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the goal's first turn", func() bool { return s.busy() })
	s.goal.mu.Lock()
	stale := s.goal.gen
	s.goal.mu.Unlock()
	if err := s.stopGoal(); err != nil {
		t.Fatal(err)
	}
	waitIdle(t, s)
	before := cl.callCount()
	if s.queueGoalMessage(stale, 0, func() string { return "late" }) {
		t.Fatal("queueGoalMessage delivered for an ended goal")
	}
	time.Sleep(50 * time.Millisecond)
	if s.busy() || cl.callCount() != before {
		t.Fatal("a stale goal message started a turn")
	}
}

// A restored goal starts its ladder comparison over, because the workspace
// counter behind the no-check signal does not survive the restart.
func TestARestoredGoalStartsItsLadderOver(t *testing.T) {
	s := newGoalSession(t, &goalClient{}, nil)
	g := goal.New("x", goal.KindPlain, "", nil, time.Now(), time.Hour, 0, 0)
	g.LastSig, g.Rung, g.Attempts = "w3|c=0", 2, 4
	b, _ := json.Marshal(g)
	state := session.LoadSessionState(s.sess.StatePath())
	state.SetGoal(b)
	if err := session.SaveSessionState(s.sess.StatePath(), state); err != nil {
		t.Fatal(err)
	}
	s.restoreGoal()
	if got := s.goalSnapshot(); got.LastSig != "" || got.Attempts != 4 {
		t.Fatalf("restored LastSig %q attempts %d, want an empty signal and the attempts kept", got.LastSig, got.Attempts)
	}
}

// The turn a nudge starts can finish before the evaluation that queued the
// nudge returns. That turn must still be evaluated (the review on #1812 at
// 2ed48bb): the evaluation hands its claim back before it queues, and its
// own cleanup cannot then clear the next evaluation's claim.
func TestATurnThatFinishesBeforeItsEvaluationReturnsIsStillEvaluated(t *testing.T) {
	checks := &scriptedChecks{seq: []goalCheckResult{fail("a"), fail("b"), fail("c"), pass()}}
	s := newGoalSession(t, &goalClient{}, checks)
	var once sync.Once
	s.goal.afterAdvanceQueue = func() {
		// Hold the first evaluation here until the turn its nudge started
		// has been evaluated, which is the order the race produces.
		once.Do(func() {
			// No t.Fatal here: this runs on the driver's goroutine. If the
			// race skips the evaluation, the wait below the start fails.
			for end := time.Now().Add(2 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
				if g := s.goalSnapshot(); g != nil && g.Attempts >= 2 {
					return
				}
			}
		})
	}
	if err := s.startGoal(goalSpec{Objective: "x", Check: "c"}); err != nil {
		t.Fatal(err)
	}
	g := waitGoal(t, s, "the goal to end", ended)
	if g.Outcome != goal.OutcomeVerified || g.Attempts != 3 {
		t.Fatalf("outcome %q after %d attempts, want verified after 3", g.Outcome, g.Attempts)
	}
}

// Stopping a paused goal leaves a turn that belongs to something else alone
// (the review on #1812 at 2ed48bb).
func TestStoppingAPausedGoalLeavesAnotherTurnRunning(t *testing.T) {
	cl := &goalClient{block: true}
	s := newGoalSession(t, cl, nil)
	if err := s.startGoal(goalSpec{Objective: "x"}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the goal's first turn", func() bool { return s.busy() })
	s.interruptTurn()
	waitGoal(t, s, "the goal to pause", func(g *goal.Goal) bool { return g.State == goal.StatePaused })
	waitIdle(t, s)

	s.queue("my own question")
	waitFor(t, "the person's turn", func() bool { return s.busy() })
	if err := s.stopGoal(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond)
	if !s.busy() {
		t.Fatal("stopping a paused goal cancelled the person's turn")
	}
	s.interruptTurn()
	waitIdle(t, s)
}

// A resume restarts the ladder: a goal that paused at rung 2 does not end as
// stuck on the first repeat after it (the review on #1812 at 2ed48bb).
func TestAResumeRestartsTheLadder(t *testing.T) {
	var mu sync.Mutex
	runs := 0
	third, sixth := make(chan struct{}), make(chan struct{})
	s := newGoalSession(t, &goalClient{}, nil)
	s.goal.run = func(ctx context.Context, _ string, _ time.Duration) goalCheckResult {
		mu.Lock()
		runs++
		n := runs
		mu.Unlock()
		if n == 4 {
			// The preflight is run 1, so run 4 follows rung 2. Park it until
			// the pause cancels it.
			close(third)
			<-ctx.Done()
			return goalCheckResult{Err: ctx.Err().Error()}
		}
		if n == 6 {
			// Run 6 follows the first attempt after the resume. Park it, so
			// the rung is read before a second attempt can climb.
			close(sixth)
			<-ctx.Done()
			return goalCheckResult{Err: ctx.Err().Error()}
		}
		return fail("same")
	}
	if err := s.startGoal(goalSpec{Objective: "x", Check: "c"}); err != nil {
		t.Fatal(err)
	}
	<-third
	s.goal.mu.Lock()
	if s.goal.g.Rung != 2 {
		s.goal.mu.Unlock()
		t.Fatalf("rung %d before the pause, want 2", s.goal.g.Rung)
	}
	s.pauseGoalLocked("test")
	s.goal.mu.Unlock()
	waitIdle(t, s)
	if err := s.resumeGoal(); err != nil {
		t.Fatal(err)
	}
	// Without the reset the goal ends as stuck and run 6 never comes, so the
	// wait also watches for the end.
	waitGoal(t, s, "run 6 or the end", func(g *goal.Goal) bool {
		select {
		case <-sixth:
			return true
		default:
			return g.State == goal.StateEnded
		}
	})
	s.goal.mu.Lock()
	g := *s.goal.g
	s.goal.mu.Unlock()
	if g.State == goal.StateEnded {
		t.Fatalf("the goal ended as %q on the first attempt after the resume", g.Outcome)
	}
	if g.Attempts != 3 {
		t.Fatalf("attempts %d at the parked check, want 3", g.Attempts)
	}
	if g.State == goal.StateEnded {
		t.Fatalf("the goal ended as %q on the first attempt after the resume", g.Outcome)
	}
	if g.Rung != 1 {
		t.Fatalf("rung %d after the first attempt back, want 1", g.Rung)
	}
	_ = s.stopGoal()
	waitIdle(t, s)
}

// goalRows reads the goal rows from the session file.
func goalRows(t *testing.T, s *wsSession) []session.GoalRecord {
	t.Helper()
	raw, err := os.ReadFile(s.sess.Path)
	if err != nil {
		t.Fatal(err)
	}
	var out []session.GoalRecord
	for _, line := range strings.Split(string(raw), "\n") {
		var row struct {
			Goal *session.GoalRecord `json:"goal"`
		}
		if json.Unmarshal([]byte(line), &row) == nil && row.Goal != nil {
			out = append(out, *row.Goal)
		}
	}
	return out
}

// The check before the first prompt writes a check row, so a goal that was
// already met shows why (the review on #1812 at ed14f36).
func TestTheCheckBeforeTheFirstPromptIsRecorded(t *testing.T) {
	s := newGoalSession(t, &goalClient{}, &scriptedChecks{seq: []goalCheckResult{pass()}})
	if err := s.startGoal(goalSpec{Objective: "already green", Check: "true"}); err != nil {
		t.Fatal(err)
	}
	waitGoal(t, s, "the goal to end", ended)
	deadline := time.Now().Add(5 * time.Second)
	for {
		var events []string
		for _, r := range goalRows(t, s) {
			events = append(events, r.Event+":"+r.Detail)
		}
		got := strings.Join(events, " ")
		if strings.Contains(got, "check:pass") && strings.Contains(got, "end:") {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("goal rows %q, want a check:pass row before the end", got)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// A preset reaches the model as its @name, never as its command text.
func TestAPresetShowsItsNameToTheModel(t *testing.T) {
	s := newGoalSession(t, &goalClient{}, nil)
	g := goal.New("x", goal.KindPlain, "", &goal.Check{Command: "curl -H 'token SECRET' ci", Preset: "ci", Timeout: time.Minute}, time.Now(), time.Hour, 0, 0)
	g.LastOutput = "red"
	s.goal.mu.Lock()
	s.goal.g = g
	msgs := []string{s.goalFirstMessageLocked(), s.goalNudgeLocked(1), s.goalNudgeLocked(2)}
	s.goal.mu.Unlock()
	for _, m := range msgs {
		if strings.Contains(m, "SECRET") || !strings.Contains(m, "`@ci`") {
			t.Fatalf("a model message names the preset wrongly:\n%s", m)
		}
	}
}

// A turn cancelled inside a live process, by something other than a person
// or the goal, pauses the goal. Nothing else would queue its next prompt.
func TestATurnCancelledInALiveProcessPausesTheGoal(t *testing.T) {
	cl := &goalClient{block: true, failOnCancel: true}
	s := newGoalSession(t, cl, nil)
	if err := s.startGoal(goalSpec{Objective: "x"}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the goal's first turn", func() bool { return s.busy() })
	s.cancelTurnCause(errors.New("some other part of terva"))
	g := waitGoal(t, s, "the goal to pause", func(g *goal.Goal) bool { return g.State != goal.StateRunning })
	waitIdle(t, s)
	if g.State != goal.StatePaused {
		t.Fatalf("state %q outcome %q after an in-process cancel, want paused", g.State, g.Outcome)
	}
}

// A goal with no baseline removes an earlier goal's file, so a restart cannot
// import the wrong start point.
func TestAGoalWithoutABaselineRemovesTheOldFile(t *testing.T) {
	s := newGoalSession(t, &goalClient{}, nil)
	path := s.goalBaselinePath()
	if err := os.WriteFile(path, []byte(`{"Root":"/old","Files":{}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	s.goal.mu.Lock()
	s.goal.start = nil
	s.goal.mu.Unlock()
	s.saveGoalBaseline()
	if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("the earlier goal's baseline survived: %v", err)
	}
}

// Spend a sub-agent batch books mid-turn counts toward the cap at once. The
// booking fires no EvUsage, so without the hook the turn runs on until it
// ends.
func TestDelegatedSpendTripsTheCostCap(t *testing.T) {
	cl := &goalClient{block: true}
	s := newGoalSession(t, cl, nil)
	if err := s.startGoal(goalSpec{Objective: "x", MaxCostUSD: 0.5}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the goal's first turn", func() bool { return s.busy() })
	s.bookDelegated([]core.Spend{{Role: core.SpendSubAgent, Usage: provider.Usage{InputTokens: 1000, CostUSD: 1.0}}})
	g := waitGoal(t, s, "the goal to end", ended)
	waitIdle(t, s)
	if g.Outcome != goal.OutcomeOutOfBudget {
		t.Fatalf("outcome %q, want out-of-budget", g.Outcome)
	}
	if d := s.agent.DelegatedCost().CostUSD; d != 1.0 {
		t.Fatalf("delegated cost %v, want 1.0 booked", d)
	}
}

// A person's turn that ends while the first check runs starts no second
// check and no second goal message (the review on #1812 at ac9784f).
func TestAPersonsTurnDuringTheFirstCheckStartsNoSecondCheck(t *testing.T) {
	var mu sync.Mutex
	runs, inFlight, overlap := 0, 0, false
	release := make(chan struct{})
	s := newGoalSession(t, &goalClient{}, nil)
	s.goal.run = func(ctx context.Context, _ string, _ time.Duration) goalCheckResult {
		mu.Lock()
		runs++
		n := runs
		inFlight++
		if inFlight > 1 {
			overlap = true
		}
		mu.Unlock()
		defer func() { mu.Lock(); inFlight--; mu.Unlock() }()
		if n == 1 {
			select {
			case <-release:
			case <-ctx.Done():
			}
			return fail("red")
		}
		return pass()
	}
	if err := s.startGoal(goalSpec{Objective: "x", Check: "c"}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the first check", func() bool { mu.Lock(); defer mu.Unlock(); return runs == 1 })
	s.queue("a question from me")
	waitFor(t, "the person's turn to end", func() bool {
		for _, m := range s.agent.Messages() {
			if m.Role == provider.RoleAssistant {
				return !s.busy()
			}
		}
		return false
	})
	// The person's turn is over. Without the claim its evaluation has
	// started a second check by now.
	time.Sleep(50 * time.Millisecond)
	mu.Lock()
	early := runs
	mu.Unlock()
	close(release)
	waitGoal(t, s, "the goal to end", ended)
	waitIdle(t, s)
	mu.Lock()
	defer mu.Unlock()
	if early != 1 || overlap {
		t.Fatalf("%d check runs before the first one returned (overlap %v), want 1", early, overlap)
	}
	if n := len(goalNudges(s)); n != 1 {
		t.Fatalf("%d goal messages, want only the opening one", n)
	}
}

// A check after a turn that errors writes a check row before the goal pauses.
func TestAnAfterTurnCheckErrorIsRecorded(t *testing.T) {
	s := newGoalSession(t, &goalClient{}, &scriptedChecks{seq: []goalCheckResult{fail("red"), {Err: "exec: not found"}}})
	if err := s.startGoal(goalSpec{Objective: "x", Check: "c"}); err != nil {
		t.Fatal(err)
	}
	waitGoal(t, s, "the goal to pause", func(g *goal.Goal) bool { return g.State == goal.StatePaused })
	waitIdle(t, s)
	deadline := time.Now().Add(5 * time.Second)
	for {
		var got []string
		for _, r := range goalRows(t, s) {
			if r.Event == "check" {
				got = append(got, fmt.Sprintf("%s@%d", r.Detail, r.Attempt))
			}
		}
		if strings.Join(got, " ") == "fail@0 error@1" {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("check rows %v, want [fail@0 error@1]", got)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// The cost cap reads one total. EvUsage's cumulative figure includes spend
// booked for sub-agents before the goal started, the same total Cost()
// reads, so earlier delegated spend cannot hide in-turn spend.
func TestTheInTurnCapCountsFromTheSameTotal(t *testing.T) {
	cl := &goalClient{cost: 0.6, block: true}
	s := newGoalSession(t, cl, nil)
	s.agent.RecordDelegatedUsage(provider.Usage{InputTokens: 1000, CostUSD: 1.0})
	if err := s.startGoal(goalSpec{Objective: "x", MaxCostUSD: 0.5}); err != nil {
		t.Fatal(err)
	}
	g := waitGoal(t, s, "the goal to end", ended)
	waitIdle(t, s)
	if g.Outcome != goal.OutcomeOutOfBudget || g.CostAtStart != 1.0 {
		t.Fatalf("outcome %q cost at start %v, want out-of-budget from 1.0", g.Outcome, g.CostAtStart)
	}
}

// A resume checks the cost cap as it checks the deadline. Spend booked while
// the goal was paused can put it over (the review on #1812 at 5cace2a).
func TestResumeChecksTheCostCap(t *testing.T) {
	cl := &goalClient{block: true}
	s := newGoalSession(t, cl, nil)
	if err := s.startGoal(goalSpec{Objective: "x", MaxCostUSD: 0.5}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the goal's first turn", func() bool { return s.busy() })
	s.cancelTurnCause(core.ErrUserInterrupted)
	waitGoal(t, s, "the goal to pause", func(g *goal.Goal) bool { return g.State == goal.StatePaused })
	waitIdle(t, s)
	s.agent.RecordDelegatedUsage(provider.Usage{InputTokens: 1000, CostUSD: 1.0})
	if err := s.resumeGoal(); err == nil {
		t.Fatal("a goal over its cost cap resumed")
	}
	if g := s.goalSnapshot(); g.State != goal.StateEnded || g.Outcome != goal.OutcomeOutOfBudget {
		t.Fatalf("state %q outcome %q, want ended out-of-budget", g.State, g.Outcome)
	}
}

// A ticket goal whose check passed with criteria open is not told the check
// failed.
func TestANudgeAfterAPassingCheckSaysItPassed(t *testing.T) {
	s := newGoalSession(t, &goalClient{}, nil)
	g := goal.New("x", goal.KindTicket, "TKT-1", &goal.Check{Command: "just ci", Timeout: time.Minute}, time.Now(), time.Hour, 0, 0)
	g.LastOutput, g.LastPass = "ok", true
	s.goal.mu.Lock()
	s.goal.g = g
	msg := s.goalNudgeLocked(1)
	s.goal.mu.Unlock()
	if strings.Contains(msg, "did not pass") || !strings.Contains(msg, "passes") {
		t.Fatalf("nudge after a passing check:\n%s", msg)
	}
}

// An evaluation that finds the deadline passed ends the goal as out of time.
// A wait is clamped to the time left, so on a slow machine its timer can beat
// the deadline timer, and the evaluations ran on until the goal ended as
// stuck (TestTheWallClockEndsAWait failed that way on CI after #1812). The
// fake clock passes the deadline while the real timer is an hour away, so
// only the evaluation's own test can end the goal here.
func TestAnEvaluationAfterTheDeadlineEndsTheGoal(t *testing.T) {
	cl := &goalClient{}
	var s *wsSession
	cl.during = func(n int) {
		if n == 1 {
			s.goal.mu.Lock()
			s.goal.now = func() time.Time { return time.Now().Add(2 * time.Hour) }
			s.goal.mu.Unlock()
			_, _ = s.goalWait(time.Hour, "ci is running")
		}
	}
	s = newGoalSession(t, cl, &scriptedChecks{seq: []goalCheckResult{fail("pending")}})
	if err := s.startGoal(goalSpec{Objective: "x", Check: "ci", MaxTime: time.Hour}); err != nil {
		t.Fatal(err)
	}
	g := waitGoal(t, s, "the goal to end", ended)
	waitIdle(t, s)
	if g.Outcome != goal.OutcomeOutOfTime {
		t.Fatalf("outcome %q, want out-of-time", g.Outcome)
	}
}
