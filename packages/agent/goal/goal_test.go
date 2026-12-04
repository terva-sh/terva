package goal

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

var t0 = time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)

func cmdCheck() *Check { return &Check{Command: "go test ./...", Timeout: 10 * time.Minute} }

func newGoal(kind Kind, check *Check) *Goal {
	return New("make it pass", kind, "", check, t0, 8*time.Hour, 0, 0)
}

func TestCompletionRule(t *testing.T) {
	cases := []struct {
		name  string
		kind  Kind
		check *Check
		ev    Evidence
		met   bool
		tier  Outcome
	}{
		{"plain with check: a pass is verified without done", KindPlain, cmdCheck(), Evidence{CheckRan: true, Pass: true}, true, OutcomeVerified},
		{"plain with check: done does not beat a failing check", KindPlain, cmdCheck(), Evidence{CheckRan: true, DoneClaim: true}, false, ""},
		{"plain without check: done is self-checked", KindPlain, nil, Evidence{DoneClaim: true}, true, OutcomeSelfChecked},
		{"plain without check: stopping without done is not met", KindPlain, nil, Evidence{}, false, ""},
		{"ticket without check: last criterion ends it with no done", KindTicket, nil, Evidence{CriteriaChecked: 3, CriteriaTotal: 3}, true, OutcomeSelfChecked},
		{"ticket without check: done never ends it with a criterion open", KindTicket, nil, Evidence{DoneClaim: true, CriteriaChecked: 2, CriteriaTotal: 3}, false, ""},
		{"ticket with check: a pass with a criterion open is not met", KindTicket, cmdCheck(), Evidence{CheckRan: true, Pass: true, CriteriaChecked: 2, CriteriaTotal: 3}, false, ""},
		{"ticket with check: criteria and a pass are verified", KindTicket, cmdCheck(), Evidence{CheckRan: true, Pass: true, CriteriaChecked: 3, CriteriaTotal: 3}, true, OutcomeVerified},
		{"ticket with check: criteria without a pass are not met", KindTicket, cmdCheck(), Evidence{CheckRan: true, CriteriaChecked: 3, CriteriaTotal: 3}, false, ""},
		{"ticket: an empty criteria list is never met", KindTicket, nil, Evidence{CriteriaTotal: 0, DoneClaim: true}, false, ""},
	}
	for _, c := range cases {
		g := newGoal(c.kind, c.check)
		d := g.Evaluate(c.ev)
		if d.Met != c.met || d.Tier != c.tier {
			t.Errorf("%s: got met=%v tier=%q, want met=%v tier=%q", c.name, d.Met, d.Tier, c.met, c.tier)
		}
		if c.met && (g.State != StateEnded || g.Outcome != c.tier) {
			t.Errorf("%s: goal state %q outcome %q after a met evaluation", c.name, g.State, g.Outcome)
		}
	}
}

func TestMetBeforeStartEndsOnlyAPlainGoal(t *testing.T) {
	g := newGoal(KindPlain, cmdCheck())
	if !g.MetBeforeStart(true) || g.Outcome != OutcomeVerified {
		t.Fatalf("plain goal with a passing preflight: state %q outcome %q", g.State, g.Outcome)
	}
	tk := newGoal(KindTicket, cmdCheck())
	if tk.MetBeforeStart(true) || tk.State != StateRunning {
		t.Fatal("a passing preflight ended a ticket goal")
	}
	if newGoal(KindPlain, cmdCheck()).MetBeforeStart(false) {
		t.Fatal("a failing preflight ended the goal")
	}
	if newGoal(KindPlain, nil).MetBeforeStart(true) {
		t.Fatal("a goal with no check ended before its first prompt")
	}
}

func TestLadderClimbsOnTheSameFailureAndResetsOnANewOne(t *testing.T) {
	g := newGoal(KindPlain, cmdCheck())
	fail := func(out string) int { return g.Evaluate(Evidence{CheckRan: true, Output: out}).Rung }
	if r := fail("--- FAIL: TestA (0.42s)"); r != 1 {
		t.Fatalf("first failure rung %d, want 1", r)
	}
	// Digits differ, so it is the same failure after normalisation.
	if r := fail("--- FAIL: TestA (0.44s)"); r != 2 {
		t.Fatalf("repeat rung %d, want 2", r)
	}
	if r := fail("--- FAIL: TestB (0.10s)"); r != 1 {
		t.Fatalf("new failure rung %d, want 1", r)
	}
	fail("--- FAIL: TestB (0.11s)")
	if r := fail("--- FAIL: TestB (0.12s)"); r != TopRung || g.State != StateEnded || g.Outcome != OutcomeStuck {
		t.Fatalf("third repeat: rung %d state %q outcome %q, want top rung and stuck", r, g.State, g.Outcome)
	}
	if g.Attempts != 5 {
		t.Fatalf("attempts %d, want 5", g.Attempts)
	}
}

func TestTheAttemptAfterAWaitNeverClimbs(t *testing.T) {
	g := newGoal(KindPlain, cmdCheck())
	pending := Evidence{CheckRan: true, Output: "ci: pending"}
	g.Evaluate(pending)
	for i := 0; i < 5; i++ {
		ev := pending
		ev.AfterWait = true
		if r := g.Evaluate(ev).Rung; r != 1 {
			t.Fatalf("wait %d: rung %d, want 1", i, r)
		}
	}
	// Without a check, a wait also leaves the workspace unchanged.
	n := newGoal(KindPlain, nil)
	n.Evaluate(Evidence{WorkSig: "w1"})
	if r := n.Evaluate(Evidence{WorkSig: "w1", AfterWait: true}).Rung; r != 1 {
		t.Fatalf("no-check goal after a wait: rung %d, want 1", r)
	}
}

func TestTicketGoalWithACheckDoesNotClimbWhileCriteriaRise(t *testing.T) {
	g := newGoal(KindTicket, cmdCheck())
	for checked := 0; checked < 3; checked++ {
		d := g.Evaluate(Evidence{CheckRan: true, Pass: true, Output: "ok", CriteriaChecked: checked, CriteriaTotal: 3})
		if d.Rung != 1 {
			t.Fatalf("checked=%d: rung %d, want 1 while the count rises", checked, d.Rung)
		}
	}
	g.Evaluate(Evidence{CheckRan: true, Pass: true, Output: "ok", CriteriaChecked: 2, CriteriaTotal: 3})
	if g.Rung != 2 {
		t.Fatalf("unchanged count with a passing check: rung %d, want 2", g.Rung)
	}
}

func TestNoCheckLadderReadsWorkAndCriteria(t *testing.T) {
	g := newGoal(KindPlain, nil)
	g.Evaluate(Evidence{WorkSig: "w1"})
	if r := g.Evaluate(Evidence{WorkSig: "w1"}).Rung; r != 2 {
		t.Fatalf("unchanged work: rung %d, want 2", r)
	}
	if r := g.Evaluate(Evidence{WorkSig: "w2"}).Rung; r != 1 {
		t.Fatalf("changed work: rung %d, want 1", r)
	}

	// An unknown workspace is never "unchanged" by itself: the ladder climbs
	// on the criteria count alone.
	tk := newGoal(KindTicket, nil)
	tk.Evaluate(Evidence{CriteriaChecked: 1, CriteriaTotal: 3})
	if r := tk.Evaluate(Evidence{CriteriaChecked: 2, CriteriaTotal: 3}).Rung; r != 1 {
		t.Fatalf("unknown work, rising count: rung %d, want 1", r)
	}
	if r := tk.Evaluate(Evidence{CriteriaChecked: 2, CriteriaTotal: 3}).Rung; r != 2 {
		t.Fatalf("unknown work, flat count: rung %d, want 2", r)
	}
}

func TestATimeoutIsAFailureThatClimbs(t *testing.T) {
	g := newGoal(KindPlain, cmdCheck())
	to := Evidence{CheckRan: true, TimedOut: true, Output: "check timed out after 10m"}
	g.Evaluate(to)
	if r := g.Evaluate(to).Rung; r != 2 {
		t.Fatalf("repeated timeout: rung %d, want 2", r)
	}
	// A timeout and a plain failure with the same text are different signals.
	if r := g.Evaluate(Evidence{CheckRan: true, Output: "check timed out after 10m"}).Rung; r != 1 {
		t.Fatalf("a non-timeout after timeouts: rung %d, want 1", r)
	}
}

func TestEvaluateLeavesAGoalThatIsNotRunningAlone(t *testing.T) {
	g := newGoal(KindPlain, nil)
	g.Pause("interrupted")
	if d := g.Evaluate(Evidence{DoneClaim: true}); d.Met || g.State != StatePaused || g.Attempts != 0 {
		t.Fatalf("paused goal evaluated: %+v state %q attempts %d", d, g.State, g.Attempts)
	}
	g.End(OutcomeStopped, "")
	g.End(OutcomeOutOfTime, "")
	if g.Outcome != OutcomeStopped {
		t.Fatalf("second End replaced the outcome: %q", g.Outcome)
	}
	g.Pause("again")
	if g.State != StateEnded {
		t.Fatal("Pause moved an ended goal")
	}
}

func TestBudgets(t *testing.T) {
	g := New("x", KindPlain, "", nil, t0, 8*time.Hour, 5, 1.25)
	if g.Expired(t0.Add(8*time.Hour-time.Second)) || !g.Expired(t0.Add(8*time.Hour)) {
		t.Fatal("deadline boundary wrong")
	}
	if g.OverBudget(6.24) || !g.OverBudget(6.25) {
		t.Fatal("cost cap boundary wrong: it counts from the cost at start")
	}
	if New("x", KindPlain, "", nil, t0, time.Hour, 0, 0).OverBudget(1e9) {
		t.Fatal("a zero cap is no cap")
	}
}

func TestGoalRoundTripsThroughJSON(t *testing.T) {
	g := New("x", KindTicket, "TKT-1", cmdCheck(), t0, time.Hour, 3, 0.5)
	g.Evaluate(Evidence{CheckRan: true, Output: "fail 1", CriteriaChecked: 1, CriteriaTotal: 2})
	b, err := json.Marshal(g)
	if err != nil {
		t.Fatal(err)
	}
	var back Goal
	if err := json.Unmarshal(b, &back); err != nil {
		t.Fatal(err)
	}
	b2, _ := json.Marshal(&back)
	if string(b) != string(b2) {
		t.Fatalf("round trip changed the goal:\n%s\n%s", b, b2)
	}
}

func TestTail(t *testing.T) {
	s := strings.Repeat("x", 10) + "\nline two\nline three"
	if got := Tail(s, 15); got != "line three" {
		t.Fatalf("Tail cut mid-line: %q", got)
	}
	if got := Tail("short", 100); got != "short" {
		t.Fatalf("Tail of a short string: %q", got)
	}
}

// A check that fails with no output still repeats, so it climbs and stops.
func TestASilentFailureClimbs(t *testing.T) {
	g := newGoal(KindPlain, cmdCheck())
	for want := 1; want < TopRung; want++ {
		if r := g.Evaluate(Evidence{CheckRan: true, Output: "  \n"}).Rung; r != want {
			t.Fatalf("silent failure %d: rung %d, want %d", want, r, want)
		}
	}
	g.Evaluate(Evidence{CheckRan: true})
	if g.Outcome != OutcomeStuck {
		t.Fatalf("outcome %q after three silent failures, want stuck", g.Outcome)
	}
}

// A plain goal with no check on a tree the differ cannot track has no
// evidence of unchanged work, so it never climbs (the review on #1812 at
// e79e695).
func TestAnUnknownWorkspaceNeverClimbsAPlainGoal(t *testing.T) {
	g := newGoal(KindPlain, nil)
	for i := 0; i < 5; i++ {
		if r := g.Evaluate(Evidence{}).Rung; r != 1 || g.State != StateRunning {
			t.Fatalf("attempt %d with no workspace signal: rung %d state %q, want rung 1 and running", i+1, r, g.State)
		}
	}
}

// A tail that would start inside a multibyte rune starts at the next rune.
func TestTailStartsOnARune(t *testing.T) {
	s := strings.Repeat("ä", 10) // two bytes each
	got := Tail(s, 5)            // the window opens on a continuation byte
	if !utf8.ValidString(got) || got != "ää" {
		t.Fatalf("Tail = %q, want two whole runes", got)
	}
}

// A ticket goal that passes its check with criteria open remembers the pass.
func TestEvaluateRemembersAPass(t *testing.T) {
	g := newGoal(KindTicket, cmdCheck())
	g.Evaluate(Evidence{CheckRan: true, Pass: true, Output: "ok", CriteriaChecked: 1, CriteriaTotal: 2})
	if !g.LastPass {
		t.Fatal("LastPass false after a passing check")
	}
	g.Evaluate(Evidence{CheckRan: true, Output: "red", CriteriaChecked: 1, CriteriaTotal: 2})
	if g.LastPass {
		t.Fatal("LastPass true after a failing check")
	}
}

func TestTheChangedListPutsTestsFirst(t *testing.T) {
	got := OrderChanged([]string{"z.go", "pkg/a_test.go", "web/app.spec.ts", "b.go", "testdata/in.txt", "tests/run.py", "test_x.py", "contest.go"})
	want := []string{"pkg/a_test.go", "test_x.py", "testdata/in.txt", "tests/run.py", "web/app.spec.ts", "b.go", "contest.go", "z.go"}
	if !slices.Equal(got, want) {
		t.Errorf("order = %q, want %q", got, want)
	}
}
