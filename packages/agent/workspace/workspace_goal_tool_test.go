package workspace

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"terva.sh/terva/packages/agent/build"
	"terva.sh/terva/packages/agent/goal"
	"terva.sh/terva/packages/agent/internal/coretest"
	"terva.sh/terva/packages/core"
	"terva.sh/terva/packages/provider"
	"terva.sh/terva/packages/session"
)

// goalToolClient calls the goal tool on its first request with args, and
// answers every later request with text.
type goalToolClient struct {
	mu    sync.Mutex
	calls int
	args  string
}

func (c *goalToolClient) Name() string { return "goal-tool-fake" }

func (c *goalToolClient) Stream(_ context.Context, _ provider.Request) (<-chan provider.Event, error) {
	c.mu.Lock()
	c.calls++
	n := c.calls
	c.mu.Unlock()
	out := make(chan provider.Event, 1)
	msg := provider.Message{Role: provider.RoleAssistant, Content: []provider.Content{provider.TextBlock{Text: "working on it"}}}
	stop := provider.StopEnd
	if n == 1 {
		msg.Content = []provider.Content{provider.ToolCallBlock{ID: "goal-1", Name: "goal", Arguments: json.RawMessage(c.args)}}
		stop = provider.StopToolUse
	}
	out <- provider.EventDone{Stop: stop, Message: msg}
	close(out)
	return out, nil
}

func (c *goalToolClient) callCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.calls
}

// newGoalToolSession is a goal session whose agent carries the goal tool and
// the goal gate, as buildSession wires them.
func newGoalToolSession(t *testing.T, cl provider.Client, checks *scriptedChecks) *wsSession {
	t.Helper()
	s := newGoalSession(t, cl, checks)
	s.agent = coretest.NewAgent(cl, "fake-model", "", core.Registry{"goal": &goalTool{s: s}}, core.WithComponent(goalTurnGate{s: s}))
	s.agent.AttachTranscriptStore(session.NewStore(s.sess))
	return s
}

func goalToolResults(s *wsSession) []string {
	var out []string
	for _, m := range s.agent.Messages() {
		for _, c := range m.Content {
			if r, ok := c.(provider.ToolResultBlock); ok {
				for _, rc := range r.Content {
					if tb, ok := rc.(provider.TextBlock); ok {
						out = append(out, tb.Text)
					}
				}
			}
		}
	}
	return out
}

// A wait ends the turn after its batch: the model gets no second request in
// that turn, and the driver sleeps with no model call.
func TestAGoalWaitEndsTheTurn(t *testing.T) {
	cl := &goalToolClient{args: `{"action":"wait","duration":"1h","reason":"ci is running"}`}
	s := newGoalToolSession(t, cl, &scriptedChecks{seq: []goalCheckResult{fail("pending")}})
	if err := s.startGoal(goalSpec{Objective: "x", Check: "ci"}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the wait's tool result", func() bool { return len(goalToolResults(s)) > 0 })
	waitIdle(t, s)
	time.Sleep(50 * time.Millisecond)
	if n := cl.callCount(); n != 1 {
		t.Fatalf("the model got %d requests, want 1: a wait must end the turn", n)
	}
	if g := s.goalSnapshot(); g.State != goal.StateRunning {
		t.Fatalf("goal state %q, want running through the wait", g.State)
	}
	if r := goalToolResults(s)[0]; !strings.Contains(r, "waits") {
		t.Fatalf("tool result %q", r)
	}
}

// blocked ends the goal and the turn, and keeps the model's reason.
func TestAGoalBlockedEndsTheGoalAndTheTurn(t *testing.T) {
	cl := &goalToolClient{args: `{"action":"blocked","reason":"the deploy key is a person's to add"}`}
	s := newGoalToolSession(t, cl, &scriptedChecks{seq: []goalCheckResult{fail("x")}})
	if err := s.startGoal(goalSpec{Objective: "x", Check: "c"}); err != nil {
		t.Fatal(err)
	}
	g := waitGoal(t, s, "the goal to end", ended)
	waitIdle(t, s)
	if g.Outcome != goal.OutcomeBlocked || !strings.Contains(g.Reason, "deploy key") {
		t.Fatalf("outcome %q reason %q", g.Outcome, g.Reason)
	}
	if n := cl.callCount(); n != 1 {
		t.Fatalf("the model got %d requests, want 1: blocked must end the turn", n)
	}
}

// done does not end the turn: the driver evaluates after the turn ends on its
// own. A plain goal without a check then ends as self-checked.
func TestAGoalDoneLetsTheTurnFinishThenEndsSelfChecked(t *testing.T) {
	cl := &goalToolClient{args: `{"action":"done","evidence":"the docs build"}`}
	s := newGoalToolSession(t, cl, nil)
	if err := s.startGoal(goalSpec{Objective: "x"}); err != nil {
		t.Fatal(err)
	}
	g := waitGoal(t, s, "the goal to end", ended)
	if g.Outcome != goal.OutcomeSelfChecked {
		t.Fatalf("outcome %q, want self-checked", g.Outcome)
	}
	if n := cl.callCount(); n != 2 {
		t.Fatalf("the model got %d requests, want 2: done answers, and the model then finishes its turn", n)
	}
}

func TestTheGoalToolRefusesBadCalls(t *testing.T) {
	s := newGoalSession(t, &goalClient{block: true}, &scriptedChecks{seq: []goalCheckResult{fail("x")}})
	tool := &goalTool{s: s}
	call := func(args string) core.ToolResult {
		t.Helper()
		res, err := tool.Execute(context.Background(), json.RawMessage(args), nil)
		if err != nil {
			t.Fatalf("%s: %v", args, err)
		}
		return res
	}
	if res := call(`{"action":"done","evidence":"x"}`); !res.IsError || !strings.Contains(goalResultText(res), "no running goal") {
		t.Fatalf("done with no goal: %+v", res)
	}
	if err := s.startGoal(goalSpec{Objective: "x", Check: "c", MaxTime: time.Minute}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the goal's first turn", func() bool { return s.busy() })
	for _, args := range []string{
		`{"action":"done"}`,
		`{"action":"blocked","reason":"  "}`,
		`{"action":"wait","duration":"soon"}`,
		`{"action":"wait","duration":"-5m"}`,
		`{"action":"finish"}`,
		`not json`,
	} {
		if res := call(args); !res.IsError {
			t.Errorf("%s was accepted: %s", args, goalResultText(res))
		}
	}
	if res := call(`{"action":"done","evidence":"go test passes"}`); res.IsError || !strings.Contains(goalResultText(res), "check decides") {
		t.Fatalf("done on a goal with a check: %s", goalResultText(res))
	}
	// A ticket goal's criteria decide, never the claim.
	s.goal.mu.Lock()
	s.goal.g.Kind = goal.KindTicket
	s.goal.mu.Unlock()
	if res := call(`{"action":"done","evidence":"go test passes"}`); res.IsError || !strings.Contains(goalResultText(res), "criteria decide") {
		t.Fatalf("done on a ticket goal: %s", goalResultText(res))
	}
	// The time left caps a wait.
	if res := call(`{"action":"wait","duration":"6h"}`); res.IsError {
		t.Fatalf("wait: %s", goalResultText(res))
	}
	s.goal.mu.Lock()
	wait := s.goal.waitFor
	s.goal.mu.Unlock()
	if wait <= 0 || wait > time.Minute {
		t.Fatalf("wait %s, want the minute left at most", wait)
	}
}

func goalResultText(r core.ToolResult) string {
	var b strings.Builder
	for _, c := range r.Content {
		if tb, ok := c.(provider.TextBlock); ok {
			b.WriteString(tb.Text)
		}
	}
	return b.String()
}

// The tool is in the tool set while the goal runs, and leaves it when the
// goal pauses or ends. A session without the base tools never carries it.
func TestTheGoalToolFollowsTheGoalsState(t *testing.T) {
	cl := &toolsSeenClient{goalClient: goalClient{block: true}}
	s := newGoalSession(t, cl, nil)
	// A rebuild runs a real Resolve, which needs a provider. Nothing dials it.
	s.args = build.Args{Provider: "openai-compatible", BaseURL: "http://127.0.0.1:1", APIKey: "k", Model: "fake-model", CWD: s.cwd}
	if _, err := build.Resolve(s.args, true); err != nil {
		t.Fatalf("resolve: %v", err)
	}
	has := func() bool { _, ok := s.agent.LookupTool("goal"); return ok }
	if has() {
		t.Fatal("the goal tool is present before a goal")
	}
	if err := s.startGoal(goalSpec{Objective: "long work"}); err != nil {
		t.Fatal(err)
	}
	if !has() {
		t.Fatal("the goal tool is missing while the goal runs")
	}
	waitFor(t, "the goal's first turn", func() bool { return s.busy() })
	waitFor(t, "the first turn's request", func() bool { return len(cl.seen()) == 1 })
	if !cl.seen()[0] {
		t.Fatal("the goal's first turn was sent without the goal tool")
	}
	s.interruptTurn()
	waitGoal(t, s, "the goal to pause", func(g *goal.Goal) bool { return g.State == goal.StatePaused })
	// The rebuild follows the state change, so wait for it.
	waitFor(t, "the goal tool to leave on the pause", func() bool { return !has() })
	waitIdle(t, s)
	if err := s.resumeGoal(); err != nil {
		t.Fatal(err)
	}
	if !has() {
		t.Fatal("the goal tool is missing after a resume")
	}
	waitFor(t, "the resumed turn", func() bool { return s.busy() })
	// The request is what the model sees. A registry that gains the tool
	// after the resumed turn started would pass the check above.
	waitFor(t, "the resumed turn's request", func() bool { return len(cl.seen()) == 2 })
	if !cl.seen()[1] {
		t.Fatal("the resumed turn was sent without the goal tool")
	}
	if err := s.stopGoal(); err != nil {
		t.Fatal(err)
	}
	waitIdle(t, s)
	if has() {
		t.Fatal("the goal tool stayed after the goal ended")
	}

	// A chat session has no base tools, so a goal adds none.
	s.args.Experience = build.ExperienceChat
	if err := s.startGoal(goalSpec{Objective: "again"}); err != nil {
		t.Fatal(err)
	}
	if has() {
		t.Fatal("a chat session got the goal tool")
	}
	if strings.Contains(s.goalFirstMessage(), "goal tool") {
		t.Fatal("a chat session's goal message names a tool it does not have")
	}
}

// goalFirstMessage builds the opening message under the goal lock.
func (s *wsSession) goalFirstMessage() string {
	s.goal.mu.Lock()
	defer s.goal.mu.Unlock()
	return s.goalFirstMessageLocked()
}

// The cost cap ends a goal from the usage observer, on the turn's own
// goroutine. The rebuild that takes the tool away runs there too, and it
// must neither block the turn nor leave the tool behind.
func TestTheCostCapTakesTheGoalToolAway(t *testing.T) {
	cl := &goalClient{cost: 1.0, block: true}
	s := newGoalSession(t, cl, nil)
	s.args = build.Args{Provider: "openai-compatible", BaseURL: "http://127.0.0.1:1", APIKey: "k", Model: "fake-model", CWD: s.cwd}
	if err := s.startGoal(goalSpec{Objective: "x", MaxCostUSD: 0.5}); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.agent.LookupTool("goal"); !ok {
		t.Fatal("precondition: the goal tool is missing while the goal runs")
	}
	g := waitGoal(t, s, "the goal to end", ended)
	waitIdle(t, s)
	if g.Outcome != goal.OutcomeOutOfBudget {
		t.Fatalf("outcome %q, want out-of-budget", g.Outcome)
	}
	waitFor(t, "the goal tool to leave", func() bool { _, ok := s.agent.LookupTool("goal"); return !ok })
}

// toolsSeenClient records, for each request, whether it offered the goal tool.
type toolsSeenClient struct {
	goalClient
	seenMu sync.Mutex
	offers []bool
}

func (c *toolsSeenClient) Stream(ctx context.Context, req provider.Request) (<-chan provider.Event, error) {
	has := false
	for _, tl := range req.Tools {
		if tl.Name == "goal" {
			has = true
		}
	}
	c.seenMu.Lock()
	c.offers = append(c.offers, has)
	c.seenMu.Unlock()
	return c.goalClient.Stream(ctx, req)
}

func (c *toolsSeenClient) seen() []bool {
	c.seenMu.Lock()
	defer c.seenMu.Unlock()
	return append([]bool(nil), c.offers...)
}

// A done claim on a ticket goal leaves the decision to the criteria: with a
// criterion open the goal gets a nudge, and once every criterion is checked
// the next evaluation ends it.
func TestADoneClaimDoesNotEndATicketGoal(t *testing.T) {
	cl := &goalToolClient{args: `{"action":"done","evidence":"I think it is finished"}`}
	s := newGoalToolSession(t, cl, nil)
	var mu sync.Mutex
	checked := 1
	s.goal.criteria = func() (int, int) {
		mu.Lock()
		defer mu.Unlock()
		return checked, 3
	}
	s.goal.tickets = threeCriteria()
	if err := s.startGoal(goalSpec{Kind: goal.KindTicket, Ticket: testTicketID}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "a nudge after the done claim", func() bool { return len(goalNudges(s)) > 0 })
	if g := s.goalSnapshot(); g.State == goal.StateEnded {
		t.Fatalf("a done claim ended a ticket goal with criteria open: %s", g.Outcome)
	}
	mu.Lock()
	checked = 3
	mu.Unlock()
	g := waitGoal(t, s, "the goal to end on its criteria", ended)
	if g.Outcome != goal.OutcomeSelfChecked {
		t.Fatalf("outcome %q, want self-checked once every criterion is checked", g.Outcome)
	}
}
