package workspace

import (
	"errors"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"

	"github.com/terva-sh/git-ticket/ticket"

	"terva.sh/terva/packages/agent/ctrlproto"
	"terva.sh/terva/packages/agent/goal"
	"terva.sh/terva/packages/agent/tools"
	"terva.sh/terva/packages/agent/tools/tasks"
	"terva.sh/terva/packages/agent/tools/tasks/tasktool"
	"terva.sh/terva/packages/core"
	"terva.sh/terva/packages/testsupport"
)

// fakeTickets stands in for the session's ticket store. The seeding path
// itself is tested against a real store in packages/agent/tools
// (TestTicketGoalSeedThenCloseChecksTheCriterion).
type fakeTickets struct {
	mu       sync.Mutex
	tk       tools.GoalTicket
	checked  int
	countErr error
	seeds    int
	seedErr  error
}

func (f *fakeTickets) Read(ref string) (*tools.GoalTicket, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !strings.HasPrefix(f.tk.ID, ref) {
		return nil, errors.New("ticket_not_found")
	}
	c := f.tk
	return &c, nil
}

func (f *fakeTickets) Criteria(string) (int, int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.checked, len(f.tk.Criteria), f.countErr
}

func (f *fakeTickets) Seed(tools.TaskBoard, *tools.GoalTicket) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.seeds++
	return len(f.tk.Criteria) - f.checked, f.seedErr
}

func (f *fakeTickets) check(n int) {
	f.mu.Lock()
	f.checked = n
	f.mu.Unlock()
}

const testTicketID = "TKT-01M8S9KXFZ32S6YKAAT9CX9XDA"

// threeCriteria is a ticket with its first criterion already checked.
func threeCriteria() *fakeTickets {
	return &fakeTickets{
		tk: tools.GoalTicket{
			ID:          testTicketID,
			Title:       "Parse the config",
			Description: "The loader reads TOML.",
			Criteria: []ticket.ChecklistItem{
				{Checked: true, Text: "a loader exists"},
				{Text: "it reads TOML"},
				{Text: "a bad file names the line"},
			},
		},
		checked: 1,
	}
}

func newTicketGoalSession(t *testing.T, cl *goalClient, checks *scriptedChecks, ft *fakeTickets) *wsSession {
	t.Helper()
	s := newGoalSession(t, cl, checks)
	s.goal.tickets = ft
	return s
}

func TestATicketGoalTakesItsObjectiveAndCriteriaFromTheTicket(t *testing.T) {
	ft := threeCriteria()
	cl := &goalClient{}
	s := newTicketGoalSession(t, cl, nil, ft)
	if err := s.startGoal(goalSpec{Kind: goal.KindTicket, Ticket: "TKT-01M8S9"}); err != nil {
		t.Fatal(err)
	}
	g := s.goalSnapshot()
	if g.Objective != "Parse the config" || g.Ticket != testTicketID || g.CriteriaChecked != 1 || g.CriteriaTotal != 3 {
		t.Fatalf("goal %+v: want the ticket's title, its full ID, and 1 of 3 criteria", g)
	}
	if ft.seeds != 1 {
		t.Fatalf("seeded %d times, want once", ft.seeds)
	}
	waitFor(t, "a nudge after the first turn", func() bool { return len(goalNudges(s)) >= 2 })
	_ = s.stopGoal()
	waitIdle(t, s)
	nudges := goalNudges(s)
	for _, want := range []string{"Ticket: " + testTicketID, "The loader reads TOML.", "- [x] a loader exists", "- [ ] it reads TOML", "- [ ] a bad file names the line", "close its task with the evidence", "met when the ticket has no open criteria"} {
		if !strings.Contains(nudges[0], want) {
			t.Errorf("the first message lacks %q:\n%s", want, nudges[0])
		}
	}
	if !strings.Contains(nudges[1], "Criteria checked: 1 of 3") {
		t.Errorf("the nudge lacks the criteria count:\n%s", nudges[1])
	}
}

func TestATicketWithNoUncheckedCriteriaCannotStartAGoal(t *testing.T) {
	for _, tc := range []struct {
		name     string
		criteria []ticket.ChecklistItem
		want     string
	}{
		{"every criterion checked", []ticket.ChecklistItem{{Checked: true, Text: "a"}, {Checked: true, Text: "b"}}, "already checked"},
		{"no criteria", nil, "no acceptance criteria"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ft := &fakeTickets{tk: tools.GoalTicket{ID: testTicketID, Title: "x", Criteria: tc.criteria}, checked: len(tc.criteria)}
			cl := &goalClient{}
			s := newTicketGoalSession(t, cl, nil, ft)
			err := s.startGoal(goalSpec{Kind: goal.KindTicket, Ticket: testTicketID})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("start: err %v, want one that says %q", err, tc.want)
			}
			if s.goalSnapshot() != nil || ft.seeds != 0 || cl.callCount() != 0 {
				t.Fatalf("a refused start left a goal, a seed (%d) or a model call (%d)", ft.seeds, cl.callCount())
			}
		})
	}
}

func TestATicketGoalNeedsTicketToolsAndATaskBoard(t *testing.T) {
	s := newGoalSession(t, &goalClient{}, nil)
	err := s.startGoal(goalSpec{Kind: goal.KindTicket, Ticket: testTicketID})
	if err == nil || !strings.Contains(err.Error(), "no ticket tools") {
		t.Fatalf("start without ticket tools: err %v", err)
	}
	ft := threeCriteria()
	ft.seedErr = tools.ErrNoTaskBoard
	s = newTicketGoalSession(t, &goalClient{}, nil, ft)
	err = s.startGoal(goalSpec{Kind: goal.KindTicket, Ticket: testTicketID})
	if err == nil || !strings.Contains(err.Error(), "no task tools") || s.goalSnapshot() != nil {
		t.Fatalf("start without a task board: err %v", err)
	}
}

// Without --check the last criterion ends the goal as self-checked. The model
// makes no done call: goalClient only answers with text.
func TestATicketGoalEndsSelfCheckedOnItsLastCriterion(t *testing.T) {
	ft := threeCriteria()
	cl := &goalClient{during: func(n int) {
		if n == 2 {
			ft.check(3)
		}
	}}
	s := newTicketGoalSession(t, cl, nil, ft)
	if err := s.startGoal(goalSpec{Kind: goal.KindTicket, Ticket: testTicketID}); err != nil {
		t.Fatal(err)
	}
	g := waitGoal(t, s, "the goal to end", ended)
	if g.Outcome != goal.OutcomeSelfChecked || g.Attempts != 2 {
		t.Fatalf("outcome %q after %d attempts, want self-checked after 2", g.Outcome, g.Attempts)
	}
	v := s.goalView(false)
	if v.Tier != "self-checked" || v.Outcome != "self-checked" || v.CriteriaChecked != 3 || v.CriteriaTotal != 3 {
		t.Fatalf("view %+v: want self-checked with 3 of 3 criteria", v)
	}
}

// A passing check never ends a ticket goal while a criterion is open, the
// check before the first prompt included. The goal is verified once the
// criteria and the check both hold.
func TestAPassingCheckDoesNotEndATicketGoalWithACriterionOpen(t *testing.T) {
	ft := threeCriteria()
	checks := &scriptedChecks{seq: []goalCheckResult{pass()}}
	cl := &goalClient{during: func(n int) {
		if n == 3 {
			ft.check(3)
		}
	}}
	s := newTicketGoalSession(t, cl, checks, ft)
	if err := s.startGoal(goalSpec{Kind: goal.KindTicket, Ticket: testTicketID, Check: "go test ./..."}); err != nil {
		t.Fatal(err)
	}
	g := waitGoal(t, s, "the goal to end", ended)
	waitIdle(t, s)
	if cl.callCount() == 0 {
		t.Fatal("the passing check before the first prompt ended a ticket goal with criteria open")
	}
	if g.Outcome != goal.OutcomeVerified || g.Attempts != 3 {
		t.Fatalf("outcome %q after %d attempts, want verified after 3: a passing check ended the goal with a criterion open", g.Outcome, g.Attempts)
	}
	nudges := goalNudges(s)
	if len(nudges) < 2 || !strings.Contains(nudges[1], "passes, but the ticket still has open criteria") {
		t.Fatalf("the nudge after a pass with open criteria: %q", nudges)
	}
}

// The check before the first prompt alone: a pass there sends the first
// message, and does not end the goal.
func TestThePassingCheckBeforeTheFirstPromptDoesNotEndATicketGoal(t *testing.T) {
	ft := threeCriteria()
	cl := &goalClient{block: true}
	s := newTicketGoalSession(t, cl, &scriptedChecks{seq: []goalCheckResult{pass()}}, ft)
	if err := s.startGoal(goalSpec{Kind: goal.KindTicket, Ticket: testTicketID, Check: "true"}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the first message", func() bool { return cl.callCount() > 0 || s.goalSnapshot().State == goal.StateEnded })
	if g := s.goalSnapshot(); g.State == goal.StateEnded {
		t.Fatalf("the check before the first prompt ended a ticket goal with criteria open: %s", g.Outcome)
	}
	_ = s.stopGoal()
	waitIdle(t, s)
}

// A count that cannot be read pauses the goal rather than guess.
func TestATicketGoalPausesWhenItsCriteriaCannotBeRead(t *testing.T) {
	ft := threeCriteria()
	ft.countErr = errors.New("ticket_unreadable")
	s := newTicketGoalSession(t, &goalClient{}, nil, ft)
	if err := s.startGoal(goalSpec{Kind: goal.KindTicket, Ticket: testTicketID}); err != nil {
		t.Fatal(err)
	}
	g := waitGoal(t, s, "the goal to pause", func(g *goal.Goal) bool { return g.State == goal.StatePaused })
	if !strings.Contains(g.Reason, "ticket_unreadable") || g.Attempts != 0 {
		t.Fatalf("paused with %q after %d attempts", g.Reason, g.Attempts)
	}
}

func TestGoalStartParamsForATicket(t *testing.T) {
	spec, err := goalSpecFromParams(ctrlproto.GoalStartParams{Ticket: " TKT-01M8 ", Check: "just ci"})
	if err != nil || spec.Kind != goal.KindTicket || spec.Ticket != "TKT-01M8" || spec.Check != "just ci" {
		t.Fatalf("spec %+v, err %v", spec, err)
	}
	if _, err := goalSpecFromParams(ctrlproto.GoalStartParams{Ticket: "TKT-01M8", Objective: "also this"}); err == nil {
		t.Fatal("an objective and a ticket together were accepted")
	}
}

// The first message names the ticket file as the source of the ticket text,
// and quotes an oversized description within its bound.
func TestATicketGoalBoundsTheTicketText(t *testing.T) {
	tk := &tools.GoalTicket{
		ID:          testTicketID,
		Description: strings.Repeat("é", goalTicketDescMax),
		Criteria:    []ticket.ChecklistItem{{Text: strings.Repeat("x", 2*goalTicketCriterionMax)}},
	}
	block := goalTicketBlock(tk, false)
	if !strings.Contains(block, "come from the ticket file in the repository") {
		t.Errorf("the block does not name its source:\n%.300s", block)
	}
	if len(block) > goalTicketDescMax+goalTicketCriterionMax+2048 {
		t.Errorf("the block is %d bytes, past the bounds", len(block))
	}
	if !utf8.ValidString(block) || strings.Count(block, "[…]") != 2 {
		t.Errorf("the cut is not marked twice on rune boundaries")
	}
}

// An unchecked criterion with no text gets no task, so nothing could check
// it. The start refuses rather than run a goal that can never be met.
func TestATicketWithABlankOpenCriterionCannotStartAGoal(t *testing.T) {
	ft := threeCriteria()
	ft.tk.Criteria = append(ft.tk.Criteria, ticket.ChecklistItem{Text: "  "})
	s := newTicketGoalSession(t, &goalClient{}, nil, ft)
	err := s.startGoal(goalSpec{Kind: goal.KindTicket, Ticket: testTicketID})
	if err == nil || !strings.Contains(err.Error(), "criterion 4") || !strings.Contains(err.Error(), "no text") {
		t.Fatalf("start: err %v, want the refusal that names criterion 4", err)
	}
	if s.goalSnapshot() != nil || ft.seeds != 0 {
		t.Fatalf("a refused start left a goal or a seed (%d)", ft.seeds)
	}
}

// The first message lists at most goalTicketCriteriaMax criteria, and says
// how many it left out.
func TestATicketGoalCapsTheCriteriaList(t *testing.T) {
	tk := &tools.GoalTicket{ID: testTicketID}
	for range goalTicketCriteriaMax + 25 {
		tk.Criteria = append(tk.Criteria, ticket.ChecklistItem{Text: "a criterion"})
	}
	block := goalTicketBlock(tk, false)
	if got := strings.Count(block, "- [ ] a criterion"); got != goalTicketCriteriaMax {
		t.Errorf("listed %d criteria, want %d", got, goalTicketCriteriaMax)
	}
	if !strings.Contains(block, "And 25 more criteria") {
		t.Errorf("the block does not count what it left out")
	}
}

// A board is not enough: the model must be able to close a task, or nothing
// checks a criterion. A --tools allowlist can keep the board and drop
// task_update.
func TestATicketGoalNeedsATaskToolThatClosesTasks(t *testing.T) {
	s := newGoalSession(t, &goalClient{}, nil)
	ctrl := tasktool.New(tasks.NewStore(tasks.NewDirFS(testsupport.TempDir(t)), "agent"))
	s.tasks = ctrl
	if s.goalTaskBoard() != nil {
		t.Fatal("a board without task_update counts as a board the model can work")
	}
	reg := s.agent.ToolsSnapshot()
	if reg == nil {
		reg = core.Registry{}
	}
	for _, tool := range ctrl.Tools() {
		reg[tool.Name()] = tool
	}
	s.agent.SetTools(reg)
	if s.goalTaskBoard() == nil {
		t.Fatal("a board with task_update reads as no board")
	}
}
