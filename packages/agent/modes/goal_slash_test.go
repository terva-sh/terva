package modes

import (
	"context"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"terva.sh/terva/packages/agent/ctrlproto"
	"terva.sh/terva/packages/tui"
)

// goalCarrier adds a GoalController to the fake carrier and records each call.
type goalCarrier struct {
	*fakeCarrier
	gmu    sync.Mutex
	starts []ctrlproto.GoalStartParams
	calls  []string
	view   *ctrlproto.GoalView
	err    error
}

func (g *goalCarrier) record(call string) (ctrlproto.GoalResult, error) {
	g.gmu.Lock()
	defer g.gmu.Unlock()
	g.calls = append(g.calls, call)
	return ctrlproto.GoalResult{Goal: g.view}, g.err
}

func (g *goalCarrier) GoalStart(_ context.Context, sess string, p ctrlproto.GoalStartParams) (ctrlproto.GoalResult, error) {
	g.gmu.Lock()
	g.starts = append(g.starts, p)
	g.gmu.Unlock()
	return g.record("start " + sess)
}
func (g *goalCarrier) GoalStop(_ context.Context, sess string) (ctrlproto.GoalResult, error) {
	return g.record("stop " + sess)
}
func (g *goalCarrier) GoalResume(_ context.Context, sess string) (ctrlproto.GoalResult, error) {
	return g.record("resume " + sess)
}
func (g *goalCarrier) GoalGet(_ context.Context, sess string) (ctrlproto.GoalResult, error) {
	return g.record("get " + sess)
}

func (g *goalCarrier) waitCalls(t *testing.T, n int) []string {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		g.gmu.Lock()
		got := append([]string(nil), g.calls...)
		g.gmu.Unlock()
		if len(got) >= n {
			return got
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatalf("waited for %d goal calls", n)
	return nil
}

func newGoalTestInteractive(view *ctrlproto.GoalView) (*Interactive, *goalCarrier) {
	i := newCtrlprotoTestInteractive()
	gc := &goalCarrier{fakeCarrier: newFakeCarrier(), view: view}
	i.cfg.Carrier = gc
	i.cfg.CarrierSession = "s1"
	return i, gc
}

func runningGoal() *ctrlproto.GoalView {
	now := time.Now()
	return &ctrlproto.GoalView{
		Objective: "make it pass", Kind: "plain", CheckKind: "command", Check: "go test ./...",
		Tier: "verified", State: "running", Attempts: 2, Rung: 1,
		Started: now.Add(-time.Hour), Deadline: now.Add(2*time.Hour + 14*time.Minute + 30*time.Second),
		SpentUSD: 1.8,
	}
}

func TestGoalFieldsQuoteLikeAShell(t *testing.T) {
	got, err := goalFields(`fix it --check "go test ./..." --x 'a b' c\ d`)
	if err != nil {
		t.Fatal(err)
	}
	want := []goalWord{{"fix", false}, {"it", false}, {"--check", false}, {"go test ./...", true}, {"--x", false}, {"a b", true}, {"c d", false}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("fields = %+v, want %+v", got, want)
	}
	// A quote after the first character leaves the word a flag.
	got, _ = goalFields(`--check="go test ./..." \--x`)
	if want := []goalWord{{"--check=go test ./...", false}, {"--x", true}}; !reflect.DeepEqual(got, want) {
		t.Errorf("fields = %+v, want %+v", got, want)
	}
	if _, err := goalFields(`fix "it`); err == nil {
		t.Error("a quote with no end parsed")
	}
}

func TestParseGoalStart(t *testing.T) {
	words, _ := goalFields(`--max-time 4h make the provider tests pass --check "go test ./packages/provider/..." --max-cost $10 --check-timeout=20m`)
	p, err := parseGoalStart(words)
	if err != nil {
		t.Fatal(err)
	}
	want := ctrlproto.GoalStartParams{Objective: "make the provider tests pass", Check: "go test ./packages/provider/...", CheckTimeout: "20m", MaxTime: "4h", MaxCostUSD: 10}
	if p != want {
		t.Errorf("params = %+v, want %+v", p, want)
	}
	for _, bad := range []string{`fix --nope 1`, `fix --check`, `--check x`, `fix --max-cost lots`} {
		words, _ := goalFields(bad)
		if _, err := parseGoalStart(words); err == nil {
			t.Errorf("%q parsed", bad)
		}
	}
	// A quoted word that starts with -- is part of the objective.
	words, _ = goalFields(`make "--verbose" work --max-time 1h`)
	if p, err := parseGoalStart(words); err != nil || p.Objective != "make --verbose work" || p.MaxTime != "1h" {
		t.Errorf("a quoted flag-like word: %+v, %v", p, err)
	}
	// A quoted value after = keeps the check. Before the fix this word was
	// objective text and the goal became a self-check.
	words, _ = goalFields(`fix it --check="go test ./..." --max-time='2h'`)
	if p, err := parseGoalStart(words); err != nil || p.Objective != "fix it" || p.Check != "go test ./..." || p.MaxTime != "2h" {
		t.Errorf("a quoted --flag= value: %+v, %v", p, err)
	}
	words, _ = goalFields(`stop the crash`)
	if p, err := parseGoalStart(words); err != nil || p.Objective != "stop the crash" {
		t.Errorf("an objective that starts with a subcommand word: %+v, %v", p, err)
	}
}

// A quoted subcommand word is an objective, not the subcommand.
func TestAQuotedSubcommandIsAnObjective(t *testing.T) {
	i, gc := newGoalTestInteractive(runningGoal())
	i.slashGoal(context.Background(), nil, `/goal "status"`)
	if got := gc.waitCalls(t, 1); got[0] != "start s1" {
		t.Errorf("calls = %q", got)
	}
}

// /goal with an objective and flags calls goal.start on the bound session,
// and the result fills the chip before any event arrives.
func TestSlashGoalStartsAGoal(t *testing.T) {
	i, gc := newGoalTestInteractive(runningGoal())
	i.slashGoal(context.Background(), nil, `/goal make it pass --check "go test ./..." --max-time 4h`)
	if got := gc.waitCalls(t, 1); got[0] != "start s1" {
		t.Fatalf("calls = %q", got)
	}
	gc.gmu.Lock()
	p := gc.starts[0]
	gc.gmu.Unlock()
	if p.Objective != "make it pass" || p.Check != "go test ./..." || p.MaxTime != "4h" {
		t.Errorf("start params = %+v", p)
	}
	waitFor(t, "the chip", func() bool { return i.goalGlance() != "" })
	if g := i.goalGlance(); g != "goal 3 · 2h14m left · $1.80 · check: command" {
		t.Errorf("chip = %q", g)
	}
	i.mu.Lock()
	ok := i.statusOK
	i.mu.Unlock()
	if ok != "goal started" {
		t.Errorf("status = %q", ok)
	}
}

func TestSlashGoalSubcommands(t *testing.T) {
	i, gc := newGoalTestInteractive(runningGoal())
	for n, line := range []string{"/goal stop", "/goal resume", "/goal status"} {
		i.slashGoal(context.Background(), nil, line)
		gc.waitCalls(t, n+1)
	}
	got := gc.waitCalls(t, 3)
	if want := []string{"stop s1", "resume s1", "get s1"}; !reflect.DeepEqual(got, want) {
		t.Errorf("calls = %q, want %q", got, want)
	}
	waitFor(t, "the status block", func() bool {
		i.mu.Lock()
		defer i.mu.Unlock()
		return strings.Contains(strings.Join(i.helpBlock, "\n"), "objective: make it pass")
	})
	i.mu.Lock()
	block := strings.Join(i.helpBlock, "\n")
	i.mu.Unlock()
	for _, want := range []string{"goal running · attempt 3 · rung 1", "check: go test ./...", "ends as verified when the check passes"} {
		if !strings.Contains(block, want) {
			t.Errorf("status block lacks %q:\n%s", want, block)
		}
	}
}

// A carrier with no goal driver says so, and /goal with no words shows the
// usage line.
func TestSlashGoalWithoutADriver(t *testing.T) {
	i := newCtrlprotoTestInteractive()
	i.cfg.Carrier = newFakeCarrier()
	i.slashGoal(context.Background(), nil, "/goal fix it")
	if i.statusErr != "this terva runs no goal driver" {
		t.Errorf("status = %q", i.statusErr)
	}
	i.slashGoal(context.Background(), nil, "/goal")
	if !strings.HasPrefix(i.statusErr, "usage: /goal") {
		t.Errorf("status = %q", i.statusErr)
	}
}

// noteLine returns the index of the first note line whose plain text, after
// trimming, equals want, or -1.
func noteLine(notes []string, want string) int {
	for n, l := range notes {
		plain := strings.TrimSpace(stripANSICodes(l))
		if strings.TrimSpace(strings.TrimPrefix(plain, "[goal]")) == want {
			return n
		}
	}
	return -1
}

// The end report comes once per goal, from its end event. A stop's result
// writes none, because it does not carry the changed files. A self-checked
// goal never reads as verified, and the changed files keep the driver's
// order, test files first.
func TestTheEndReportComesOnceAndNamesTheTier(t *testing.T) {
	i, _ := newGoalTestInteractive(nil)
	g := runningGoal()
	g.State, g.Outcome, g.CheckKind, g.Check, g.Tier = "ended", "self-checked", "self", "", "self-checked"
	g.Attempts, g.Ended = 4, g.Started.Add(12*time.Minute)
	result := *g
	i.applyGoal("s1", &result, false)
	if len(i.extNotes) != 0 {
		t.Fatalf("a verb's result wrote a report: %q", i.extNotes)
	}
	g.Changed = []string{"pkg/a_test.go", "a.go"}
	i.applyGoal("s1", g, true)
	i.applyGoal("s1", g, true)
	notes := strings.Join(i.extNotes, "\n")
	if n := strings.Count(notes, "goal met and self-checked · 4 attempts · 12m · $1.80"); n != 1 {
		t.Errorf("the report appears %d times:\n%s", n, notes)
	}
	if strings.Contains(notes, "verified") {
		t.Errorf("a self-checked goal reads as verified:\n%s", notes)
	}
	if a, b := noteLine(i.extNotes, "pkg/a_test.go"), noteLine(i.extNotes, "a.go"); a < 0 || b < 0 || b < a {
		t.Errorf("the test file is not first (test line %d, other line %d):\n%s", a, b, stripANSICodes(notes))
	}
	if i.goalGlance() != "" {
		t.Error("an ended goal keeps its chip")
	}
	// The next goal's report stands beside the first.
	next := *g
	next.Started, next.Outcome = g.Started.Add(time.Hour), "stopped"
	i.applyGoal("s1", &next, true)
	notes = strings.Join(i.extNotes, "\n")
	if !strings.Contains(notes, "self-checked") || !strings.Contains(notes, "goal stopped") {
		t.Errorf("the second report did not stand beside the first:\n%s", notes)
	}
}

// A view that would move the cache backwards does not replace it: an older
// goal's late end, an open view of a goal already ended, and a result for a
// session the TUI no longer shows.
func TestALateGoalViewDoesNotMoveTheCacheBack(t *testing.T) {
	i, _ := newGoalTestInteractive(nil)
	old := runningGoal()
	cur := runningGoal()
	cur.Started = old.Started.Add(time.Minute)
	i.applyGoal("s1", cur, true)
	lateEnd := *old
	lateEnd.State, lateEnd.Outcome = "ended", "stopped"
	i.applyGoal("s1", &lateEnd, true)
	if i.goalGlance() == "" {
		t.Error("an older goal's late end cleared the current goal's chip")
	}
	// The older goal's report is still owed (TestAReplacedGoalStillGetsItsEndReport);
	// only the cache must keep the current goal.
	ended := *cur
	ended.State, ended.Outcome = "ended", "stopped"
	i.applyGoal("s1", &ended, false)
	i.applyGoal("s1", cur, true)
	if i.goalGlance() != "" {
		t.Error("a late running view reopened a goal that ended")
	}
	other := runningGoal()
	other.Started = cur.Started.Add(time.Hour)
	i.applyGoal("s0", other, false)
	if i.carrierGoal != &ended {
		t.Errorf("a result for another session replaced the cache: %+v", i.carrierGoal)
	}
}

// A snapshot refresh of a goal that already ended fills the cache and writes
// no report: the goal did not end while this client watched.
func TestARefreshOfAnEndedGoalWritesNoReport(t *testing.T) {
	g := runningGoal()
	g.State, g.Outcome = "ended", "verified"
	i, _ := newGoalTestInteractive(g)
	i.refreshCarrierGoal()
	if len(i.extNotes) != 0 {
		t.Errorf("notes = %q", i.extNotes)
	}
	i.applyGoal("s1", g, true)
	if len(i.extNotes) != 0 {
		t.Errorf("the event after the refresh wrote a report: %q", i.extNotes)
	}
}

func TestGoalGlanceWhilePaused(t *testing.T) {
	g := runningGoal()
	g.State, g.CheckKind = "paused", "self"
	if got := goalGlanceText(g, 0.5, time.Now()); got != "goal 3 · paused · $0.50 · check: self" {
		t.Errorf("chip = %q", got)
	}
}

func TestGoalNudgeLabel(t *testing.T) {
	if got := tui.SourceLabel(ctrlproto.QueueSourceGoalNudge); got != "goal" {
		t.Errorf("label = %q", got)
	}
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if ok() {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

// Inside double quotes a backslash stays unless it escapes ", \, $ or `, as
// in a shell, so a check's regular expression reaches it as typed.
func TestABackslashInDoubleQuotesStays(t *testing.T) {
	got, err := goalFields(`--check "grep -E 'a\.b' \"x\" \\ \$HOME" 'c\d' e\f`)
	if err != nil {
		t.Fatal(err)
	}
	want := []goalWord{{"--check", false}, {`grep -E 'a\.b' "x" \ $HOME`, true}, {`c\d`, true}, {"ef", false}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("fields = %+v, want %+v", got, want)
	}
}

// A snapshot refresh is slower than an event. A newer view that lands first
// stays.
func TestARefreshDoesNotMoveTheCacheBack(t *testing.T) {
	old := runningGoal()
	i, _ := newGoalTestInteractive(old)
	cur := runningGoal()
	cur.Started = old.Started.Add(time.Minute)
	i.applyGoal("s1", cur, true)
	i.refreshCarrierGoal()
	if i.carrierGoal != cur {
		t.Errorf("the refresh replaced a newer goal with %+v", i.carrierGoal)
	}
}

// Of two views of one goal, the one with the higher revision stays, so a
// late "running" cannot overwrite the pause that followed it.
func TestAnEarlierRevisionDoesNotOverwriteALaterOne(t *testing.T) {
	i, _ := newGoalTestInteractive(nil)
	running := runningGoal()
	running.Rev = 3
	paused := *running
	paused.State, paused.Rev = "paused", 4
	i.applyGoal("s1", &paused, true)
	i.applyGoal("s1", running, false)
	if i.carrierGoal.State != "paused" {
		t.Errorf("a stale running view overwrote the pause: %+v", i.carrierGoal)
	}
}

// A refresh that lands while this client watches the goal end does not take
// the end report away from the end event.
func TestARefreshDoesNotSwallowALiveEndReport(t *testing.T) {
	ended := runningGoal()
	ended.State, ended.Outcome, ended.Rev = "ended", "verified", 5
	i, _ := newGoalTestInteractive(ended)
	open := *ended
	open.State, open.Outcome, open.Rev = "running", "", 4
	i.applyGoal("s1", &open, true)
	i.refreshCarrierGoal()
	withFiles := *ended
	withFiles.Changed = []string{"a.go"}
	i.applyGoal("s1", &withFiles, true)
	if !strings.Contains(strings.Join(i.extNotes, "\n"), "goal met and verified") {
		t.Errorf("the end event wrote no report after the refresh: %q", i.extNotes)
	}
}

func TestGoalStartRefusesAnEmptyCheckAndANonFiniteCap(t *testing.T) {
	for _, line := range []string{`fix --check ""`, `fix --check=`, `fix --max-cost NaN`, `fix --max-cost Inf`, `fix --max-cost=+inf`} {
		words, err := goalFields(line)
		if err != nil {
			t.Fatal(err)
		}
		if p, err := parseGoalStart(words); err == nil {
			t.Errorf("%q parsed: %+v", line, p)
		}
	}
}

// A stop's result caches the end without the changed files. A refresh after
// it still leaves the report to the end event, because this client saw the
// goal open.
func TestARefreshAfterAStopResultLeavesTheReport(t *testing.T) {
	ended := runningGoal()
	ended.State, ended.Outcome, ended.Rev = "ended", "stopped", 5
	i, _ := newGoalTestInteractive(ended)
	open := *ended
	open.State, open.Outcome, open.Rev = "running", "", 4
	i.applyGoal("s1", &open, true)
	result := *ended
	i.applyGoal("s1", &result, false)
	i.refreshCarrierGoal()
	withFiles := *ended
	withFiles.Changed = []string{"a.go"}
	i.applyGoal("s1", &withFiles, true)
	if !strings.Contains(strings.Join(i.extNotes, "\n"), "goal stopped") {
		t.Errorf("the end event wrote no report after a stop result and a refresh: %q", i.extNotes)
	}
}

// A goal stopped and replaced at once can send its end after the next goal's
// start. Its report still appears, and the chip keeps the newer goal.
func TestAReplacedGoalStillGetsItsEndReport(t *testing.T) {
	i, _ := newGoalTestInteractive(nil)
	first := runningGoal()
	second := runningGoal()
	second.Started = first.Started.Add(time.Minute)
	i.applyGoal("s1", first, true)
	i.applyGoal("s1", second, true)
	end := *first
	end.State, end.Outcome, end.Changed = "ended", "stopped", []string{"a.go"}
	i.applyGoal("s1", &end, true)
	if !strings.Contains(strings.Join(i.extNotes, "\n"), "goal stopped") {
		t.Errorf("the replaced goal's end wrote no report: %q", i.extNotes)
	}
	if i.carrierGoal != second {
		t.Errorf("the older goal's end replaced the cache: %+v", i.carrierGoal)
	}
	before := len(i.extNotes)
	i.applyGoal("s1", &end, true)
	if len(i.extNotes) != before {
		t.Error("the replaced goal's end reported twice")
	}
}

// A lone unquoted ticket ID or prefix starts a ticket goal. A quoted one, or
// one with more words, stays an objective.
func TestParseGoalStartReadsATicket(t *testing.T) {
	for line, want := range map[string]ctrlproto.GoalStartParams{
		`TKT-01M8S9KXF --check "just ci"`:        {Ticket: "TKT-01M8S9KXF", Check: "just ci"},
		`tkt-01m8s9kxfz32s6ykaat9cx9xda`:         {Ticket: "tkt-01m8s9kxfz32s6ykaat9cx9xda"},
		`"TKT-01M8S9KXF"`:                        {Objective: "TKT-01M8S9KXF"},
		`finish TKT-01M8S9KXF`:                   {Objective: "finish TKT-01M8S9KXF"},
		`WIP-TEST`:                               {Objective: "WIP-TEST"},
		`ISO-8601`:                               {Objective: "ISO-8601"},
		`RFC-003339`:                             {Objective: "RFC-003339"},
		`--max-time 2h IDEA-01M8AB --max-cost 3`: {Ticket: "IDEA-01M8AB", MaxTime: "2h", MaxCostUSD: 3},
	} {
		words, _ := goalFields(line)
		p, err := parseGoalStart(words)
		if err != nil || p != want {
			t.Errorf("%s: %+v, %v; want %+v", line, p, err, want)
		}
	}
}

// A ticket goal names its ticket and its criteria, and without a check it
// reads as self-checked on the criteria, never as verified.
func TestATicketGoalReadsAsSelfCheckedOnItsCriteria(t *testing.T) {
	g := runningGoal()
	g.Kind, g.Ticket, g.CheckKind, g.Check, g.Tier = "ticket", "TKT-01M8S9KXF", "self", "", "self-checked"
	g.CriteriaChecked, g.CriteriaTotal = 1, 3
	text := strings.Join(goalStatusLines(g, 0, time.Now()), "\n")
	for _, want := range []string{"ticket: TKT-01M8S9KXF · 1 of 3 criteria checked", "ends as self-checked when every criterion is checked"} {
		if !strings.Contains(text, want) {
			t.Errorf("status lacks %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "verified") {
		t.Errorf("a self-checked ticket goal reads as verified:\n%s", text)
	}
	if chip := goalGlanceText(g, 0, time.Now()); !strings.Contains(chip, "TKT-01M8S9KXF criteria 1/3") {
		t.Errorf("chip %q lacks the criteria count", chip)
	}
	g.State, g.Outcome, g.CriteriaChecked = "ended", "self-checked", 3
	report := strings.Join(goalEndReport(g), "\n")
	if !strings.Contains(report, "met and self-checked") || !strings.Contains(report, "3 of 3 criteria checked") {
		t.Errorf("end report:\n%s", report)
	}
}
