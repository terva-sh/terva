package workspace

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"terva.sh/terva/packages/agent/build"
	"terva.sh/terva/packages/agent/config"
	"terva.sh/terva/packages/agent/ctrlproto"
	"terva.sh/terva/packages/agent/goal"
	"terva.sh/terva/packages/agent/tools"
	"terva.sh/terva/packages/core"
	"terva.sh/terva/packages/i18n"
	"terva.sh/terva/packages/privfs"
	"terva.sh/terva/packages/provider"
	"terva.sh/terva/packages/session"
)

// The goal driver: after each turn it decides whether the session's goal is
// met, and when it is not, it queues the next nudge. docs/proposals/
// goal-driver.md is the design record; packages/agent/goal holds the rules.
//
// 🔑 Only a person starts or resumes a goal. startGoal and resumeGoal are
// reached from the ctrlproto methods (stage 2) and from tests, and nothing in
// the timers, routines or wakes calls them. A wake that runs a turn in a
// session with a paused goal runs as an ordinary message: goalAfterTurn does
// nothing for a goal that is not running, and the done, blocked and wait
// entry points refuse.

// goalTag opens every goal nudge, so a transcript tells it from the other
// harness nudges (TestHarnessNudgeTagsAreDistinct).
const goalTag = "[goal]"

// DefaultGoalMaxTime is a goal's wall clock when the person names none.
const DefaultGoalMaxTime = 8 * time.Hour

// goalOutputTail bounds the check output a nudge quotes.
const goalOutputTail = 4 << 10

// errGoalEnded cancels a turn because the goal ended under it: the wall
// clock, the cost cap, or a person's stop.
var errGoalEnded = errors.New("goal ended")

// goalOpenError is a start that a goal already open on the session refuses.
// It reads as its message alone, and errors.As tells it from a bad request.
type goalOpenError struct{ msg string }

func (e goalOpenError) Error() string { return e.msg }

// goalSpec is what a person asks for when they start a goal.
type goalSpec struct {
	Objective string
	Kind      goal.Kind
	Ticket    string
	// Check is the command, or "@name" for a goal_checks preset. Empty means
	// a self-check only.
	Check        string
	CheckTimeout time.Duration // zero: goal_check_timeout or its default
	MaxTime      time.Duration // zero: DefaultGoalMaxTime
	MaxCostUSD   float64
}

// goalCheckResult is one run of a goal's external check.
type goalCheckResult struct {
	Ran      bool
	Pass     bool
	TimedOut bool
	Output   string
	// Denied is a refused approval: the person said no, or the mode's
	// policy refused the command. It pauses the goal.
	Denied bool
	// Err is a check that could not run. It pauses the goal, because a
	// check that cannot run says nothing about the work.
	Err string
}

// goalCheckRunner runs a goal's check. The real one is runGoalCheck. Tests
// swap it.
type goalCheckRunner func(ctx context.Context, command string, timeout time.Duration) goalCheckResult

// goalDriver is a session's goal state. Its mutex guards every field; a
// method never holds it across a check, a wait or a turn.
type goalDriver struct {
	mu sync.Mutex
	g  *goal.Goal
	// gen changes whenever the goal changes hands (start, resume, end), so
	// a check or a wait that finishes after its goal ended drops its result.
	gen int
	// ctx lives while the goal runs. Cancelling it stops a running check, a
	// parked approval and a wait.
	ctx    context.Context
	cancel context.CancelFunc
	timer  *time.Timer

	// Claims the model made in the turn that just ended.
	doneClaim  bool
	waitFor    time.Duration
	waitReason string
	// endTurn asks goalTurnGate to end the turn after the batch in which
	// the model called blocked or wait.
	endTurn atomic.Bool

	work    *tools.WorkspaceDiffer // rebased at each nudge, for the ladder
	workGen int                    // counts the attempts whose diff was not empty
	start   *tools.WorkspaceDiffer // rebased at the start, for the end report
	run     goalCheckRunner
	// criteria and tickets stand in for the ticket store in tests. Nil
	// reads the session's ticket tools.
	criteria func() (checked, total int)
	tickets  goalTicketSource
	// ticket is a ticket goal's ticket as the start read it, for the first
	// message. It does not persist: a restored goal never sends that
	// message again.
	ticket   *tools.GoalTicket
	now      func() time.Time
	checkSeq int
	// advGen and advTok name the evaluation that is running: its goal's
	// generation and its own token, both 0 when none runs. Keyed by
	// generation, not a bool, so an end or a pause abandons it and it can
	// never block the next goal. The token lets an evaluation release only
	// its own claim: it hands the claim back under the lock before it queues
	// the next nudge, so the turn that nudge starts can evaluate, and its
	// deferred cleanup then cannot clear the next evaluation's claim.
	advGen, advTok, advSeq int
	// afterAdvanceQueue runs in tests once an evaluation has queued its
	// nudge and before it returns.
	afterAdvanceQueue func()
	// saveMu orders saves: the snapshot and its write happen under it, so an
	// older snapshot cannot land after a newer one.
	saveMu sync.Mutex
	// changed is what an ended goal changed, test files first, taken once
	// at the first view after the end (goalView). A new goal clears it.
	changed        []string
	changedUnknown bool
	changedTaken   bool
}

func (d *goalDriver) clock() time.Time {
	if d.now != nil {
		return d.now()
	}
	return time.Now()
}

// goalSnapshot returns a copy of the session's goal, or nil.
func (s *wsSession) goalSnapshot() *goal.Goal {
	d := &s.goal
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.g == nil {
		return nil
	}
	c := *d.g
	return &c
}

// startGoal starts a goal from a person's request.
func (s *wsSession) startGoal(spec goalSpec) error {
	spec.Objective = strings.TrimSpace(spec.Objective)
	if spec.Kind == "" {
		spec.Kind = goal.KindPlain
	}
	if spec.Objective == "" && spec.Kind != goal.KindTicket {
		return errors.New(i18n.T("a goal needs an objective"))
	}
	if spec.MaxTime <= 0 {
		spec.MaxTime = DefaultGoalMaxTime
	}
	if spec.MaxCostUSD < 0 {
		return errors.New(i18n.T("the cost cap cannot be negative"))
	}
	pol := config.GoalChecks()
	if strings.HasPrefix(strings.TrimSpace(spec.Check), "@") {
		pol.ProjectNames = config.ProjectGoalCheckNames(s.goalRoot())
	}
	check, err := resolveGoalCheck(spec.Check, spec.CheckTimeout, pol)
	if err != nil {
		return err
	}
	var tk *tools.GoalTicket
	if spec.Kind == goal.KindTicket {
		// The seed writes the task board, so an open goal refuses before
		// it. The check under the lock below still decides a race.
		if g := s.goalSnapshot(); g != nil && g.State != goal.StateEnded {
			return goalOpenError{i18n.T("this session already has a goal; stop it first")}
		}
		if tk, err = s.prepareTicketGoal(&spec); err != nil {
			return err
		}
	}

	// The tree walks happen before the goal lock, which the usage observer
	// also takes. A refusal below wastes them, which is cheap next to
	// blocking the stream's events for the length of a walk.
	work, start := tools.NewWorkspaceDiffer(s.goalRoot), tools.NewWorkspaceDiffer(s.goalRoot)
	work.Rebase()
	start.Rebase()

	d := &s.goal
	d.mu.Lock()
	if d.g != nil && d.g.State != goal.StateEnded {
		d.mu.Unlock()
		return goalOpenError{i18n.T("this session already has a goal; stop it first")}
	}
	now := d.clock()
	g := goal.New(spec.Objective, spec.Kind, spec.Ticket, check, now, spec.MaxTime, spec.MaxCostUSD, s.agent.Cost().CostUSD)
	if tk != nil {
		g.CriteriaChecked, g.CriteriaTotal = len(tk.Criteria)-tk.Open(), len(tk.Criteria)
	}
	d.g = g
	d.ticket = tk
	d.doneClaim, d.waitFor, d.waitReason = false, 0, ""
	d.workGen = 0
	d.changed, d.changedUnknown, d.changedTaken = nil, false, false
	s.armGoalLocked()
	d.work, d.start = work, start
	gen, ctx := d.gen, d.ctx
	// The check before the first prompt is an evaluation too. Its claim keeps
	// a person's turn that ends meanwhile from starting a second check in the
	// same tree and a second goal message.
	d.advSeq++
	d.advGen, d.advTok = gen, d.advSeq
	tok := d.advTok
	d.mu.Unlock()

	s.saveGoal()
	s.saveGoalBaseline()
	detail := spec.Objective
	if spec.Ticket != "" {
		detail = spec.Ticket + ": " + detail
	}
	s.recordGoal(session.GoalRecord{Event: "start", Detail: detail})
	s.broadcastGoal()
	s.syncGoalTool()
	go s.beginGoal(ctx, gen, tok)
	return nil
}

// resolveGoalCheck turns the person's --check value into a check. "@name"
// names a goal_checks preset from user configuration. A goal_check_timeout
// that does not parse refuses a goal that would use it.
func resolveGoalCheck(raw string, timeout time.Duration, pol config.GoalCheckPolicy) (*goal.Check, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	c := &goal.Check{Command: raw}
	if name, ok := strings.CutPrefix(raw, "@"); ok {
		cmd, found := pol.Checks[name]
		if !found || strings.TrimSpace(cmd) == "" {
			if slices.Contains(pol.ProjectNames, name) {
				return nil, errors.New(i18n.T("the goal check %q is in the project configuration, and terva reads goal_checks from your user configuration only, so a cloned repository cannot choose what a goal runs; add it to goal_checks in your user configuration", name))
			}
			return nil, errors.New(i18n.T("no goal check named %q in goal_checks in your user configuration; project configuration cannot define one", name))
		}
		c.Command, c.Preset = cmd, name
	}
	switch {
	case timeout > 0:
		c.Timeout = timeout
	case pol.Problem != "":
		return nil, errors.New(pol.Problem)
	default:
		c.Timeout = pol.Timeout
	}
	return c, nil
}

// armGoalLocked gives a running goal its context and its deadline timer.
// d.mu is held.
func (s *wsSession) armGoalLocked() {
	d := &s.goal
	if d.cancel != nil {
		d.cancel()
	}
	if d.timer != nil {
		d.timer.Stop()
	}
	d.gen++
	d.g.Rev++
	d.doneClaim, d.waitFor, d.waitReason = false, 0, ""
	d.ctx, d.cancel = context.WithCancel(s.ws.ctx)
	gen := d.gen
	left := d.g.Deadline.Sub(d.clock())
	d.timer = time.AfterFunc(max(left, 0), func() { s.expireGoal(gen) })
}

// disarmGoalLocked stops the goal's context and timer. d.mu is held.
func (s *wsSession) disarmGoalLocked() {
	d := &s.goal
	d.gen++
	if d.g != nil {
		d.g.Rev++
	}
	// A claim belongs to the turn that made it. A pause, a resume or an end
	// drops it, so a resumed turn never inherits a done or a wait.
	d.doneClaim, d.waitFor, d.waitReason = false, 0, ""
	if d.cancel != nil {
		d.cancel()
		d.cancel = nil
	}
	if d.timer != nil {
		d.timer.Stop()
		d.timer = nil
	}
}

// beginGoal runs the check before the first prompt, then queues the first
// message. A passing check ends a plain goal with no model call.
func (s *wsSession) beginGoal(ctx context.Context, gen, tok int) {
	d := &s.goal
	defer func() {
		d.mu.Lock()
		if d.advTok == tok {
			d.advGen, d.advTok = 0, 0
		}
		d.mu.Unlock()
	}()
	d.mu.Lock()
	check := d.g.Check
	d.mu.Unlock()
	if check != nil {
		res := s.goalRunner()(ctx, check.Command, check.Timeout)
		d.mu.Lock()
		if d.gen != gen || d.g.State != goal.StateRunning {
			d.mu.Unlock()
			return
		}
		d.mu.Unlock()
		s.recordGoal(session.GoalRecord{Event: "check", Detail: goalCheckVerdict(res), Attempt: 0})
		d.mu.Lock()
		if d.gen != gen || d.g.State != goal.StateRunning {
			d.mu.Unlock()
			return
		}
		if res.Err != "" || res.Denied {
			s.pauseGoalLocked(goalCheckProblem(res))
			d.mu.Unlock()
			s.afterGoalChange("pause", goalCheckProblem(res))
			return
		}
		if d.g.MetBeforeStart(res.Ran && res.Pass) {
			s.disarmGoalLocked()
			d.mu.Unlock()
			s.afterGoalChange("end", string(goal.OutcomeVerified))
			return
		}
		d.mu.Unlock()
	}
	s.queueGoalMessage(gen, tok, s.goalFirstMessageLocked)
}

// queueGoalMessage queues a goal message only while generation gen still
// runs. It holds the goal lock across the queue, so a stop or a deadline
// cannot slip between the check and the delivery and start a turn for a goal
// that ended. The lock order goal.mu then s.mu is the one the differ's
// rootFn already takes. build runs under the goal lock. A non-zero tok is
// the queuing evaluation's claim, released before the delivery.
func (s *wsSession) queueGoalMessage(gen, tok int, build func() string) bool {
	d := &s.goal
	d.mu.Lock()
	defer d.mu.Unlock()
	if tok != 0 && d.advTok == tok {
		d.advGen, d.advTok = 0, 0
	}
	if d.gen != gen || d.g == nil || d.g.State != goal.StateRunning {
		return false
	}
	s.queueFrom(ctrlproto.QueueSourceGoalNudge, build())
	return true
}

// goalAfterTurn is called from launchTurn once endTurn has released the
// session. It reads how the turn ended and decides what the goal does next.
func (s *wsSession) goalAfterTurn(turnCtx context.Context, err error, stopped, restart bool) {
	d := &s.goal
	d.mu.Lock()
	if d.g == nil || d.g.State != goal.StateRunning {
		d.mu.Unlock()
		return
	}
	cause := context.Cause(turnCtx)
	switch {
	case errors.Is(cause, errGoalEnded):
		d.mu.Unlock()
		return
	case stopped || errors.Is(cause, core.ErrUserInterrupted):
		// A person stepped in. Do not re-prompt over them. Core can return
		// nil when the cancel lands on a step boundary, so the cause decides,
		// not the error.
		s.pauseGoalLocked(i18n.T("a person interrupted the turn"))
		d.mu.Unlock()
		s.afterGoalChange("pause", "interrupted")
		return
	case errors.Is(err, core.ErrBusy):
		d.mu.Unlock()
		return
	case err != nil && turnCtx.Err() != nil && (restart || s.ws.ctx.Err() != nil):
		// A person's queued message runs next, or the daemon is going down
		// and the restore path pauses the goal.
		d.mu.Unlock()
		return
	case err != nil && turnCtx.Err() != nil:
		// Something else in this process cancelled the turn. Nothing queues
		// a next prompt, so the goal waits for a person.
		why := i18n.T("the turn was cancelled")
		s.pauseGoalLocked(why)
		d.mu.Unlock()
		s.afterGoalChange("pause", why)
		return
	case err != nil:
		why := i18n.T("the turn failed: %s", err.Error())
		s.pauseGoalLocked(why)
		d.mu.Unlock()
		s.afterGoalChange("pause", why)
		return
	}
	if restart {
		// A person's queued message runs next. The goal evaluates after it.
		d.mu.Unlock()
		return
	}
	if d.g.OverBudget(s.agent.Cost().CostUSD) {
		d.g.End(goal.OutcomeOutOfBudget, "")
		s.disarmGoalLocked()
		d.mu.Unlock()
		s.afterGoalChange("end", string(goal.OutcomeOutOfBudget))
		return
	}
	if d.advTok != 0 && d.advGen == d.gen {
		d.mu.Unlock()
		return
	}
	d.advSeq++
	d.advGen, d.advTok = d.gen, d.advSeq
	tok := d.advTok
	wait, why, done := d.waitFor, d.waitReason, d.doneClaim
	d.doneClaim, d.waitFor, d.waitReason = false, 0, ""
	gen, ctx := d.gen, d.ctx
	d.mu.Unlock()
	if wait > 0 {
		s.recordGoal(session.GoalRecord{Event: "wait", Detail: why})
	}
	go s.advanceGoal(ctx, gen, tok, wait, done)
}

// advanceGoal waits when the model asked to, runs the check, and evaluates.
func (s *wsSession) advanceGoal(ctx context.Context, gen, tok int, wait time.Duration, done bool) {
	d := &s.goal
	defer func() {
		d.mu.Lock()
		if d.advTok == tok {
			d.advGen, d.advTok = 0, 0
		}
		d.mu.Unlock()
	}()
	if wait > 0 {
		t := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C:
		}
	}

	d.mu.Lock()
	if d.gen != gen || d.g.State != goal.StateRunning {
		d.mu.Unlock()
		return
	}
	if d.g.Expired(d.clock()) {
		// A wait is clamped to the time left, so its timer and the deadline
		// timer fire together. Whichever wins, the goal is out of time, and
		// no evaluation runs past the deadline.
		d.mu.Unlock()
		s.expireGoal(gen)
		return
	}
	g := d.g
	ev := goal.Evidence{DoneClaim: done, AfterWait: wait > 0}
	snap := *g
	check, work := g.Check, d.work
	next := g.Attempts + 1
	d.mu.Unlock()

	// The walk runs outside the goal lock; the count it feeds is updated
	// under the lock below.
	var tracking, changed bool
	if check == nil && work != nil {
		tracking = work.Tracking()
		changed = tracking && len(work.Diff()) > 0
	}

	if check != nil {
		res := s.goalRunner()(ctx, check.Command, check.Timeout)
		if ctx.Err() != nil {
			return
		}
		// Every verdict writes a row, an error or a denial too. Those two do
		// not count as an attempt, so the row carries the attempt to come.
		s.recordGoal(session.GoalRecord{Event: "check", Detail: goalCheckVerdict(res), Attempt: next})
		if res.Err != "" || res.Denied {
			d.mu.Lock()
			mine := d.gen == gen && d.g.State == goal.StateRunning
			if mine {
				s.pauseGoalLocked(goalCheckProblem(res))
			}
			d.mu.Unlock()
			if mine {
				s.afterGoalChange("pause", goalCheckProblem(res))
			}
			return
		}
		ev.CheckRan, ev.Pass, ev.TimedOut, ev.Output = res.Ran, res.Pass, res.TimedOut, res.Output
	}

	// The count reads the ticket file, so it runs outside the goal lock,
	// after the check, which is the slow part.
	var err error
	if ev.CriteriaChecked, ev.CriteriaTotal, err = s.goalCriteria(&snap); err != nil {
		why := i18n.T("cannot count the criteria of %s: %s", snap.Ticket, err.Error())
		d.mu.Lock()
		mine := d.gen == gen && d.g.State == goal.StateRunning
		if mine {
			s.pauseGoalLocked(why)
		}
		d.mu.Unlock()
		if mine {
			s.afterGoalChange("pause", why)
		}
		return
	}

	d.mu.Lock()
	if d.gen != gen || d.g.State != goal.StateRunning {
		d.mu.Unlock()
		return
	}
	if check == nil {
		ev.WorkSig = s.goalWorkSigLocked(tracking, changed)
	}
	dec := d.g.Evaluate(ev)
	d.g.Rev++
	attempt := d.g.Attempts
	if d.g.State == goal.StateEnded {
		s.disarmGoalLocked()
		outcome := string(d.g.Outcome)
		d.mu.Unlock()
		s.afterGoalChange("end", outcome)
		return
	}
	msg := s.goalNudgeLocked(dec.Rung)
	d.mu.Unlock()
	if work != nil {
		work.Rebase()
	}
	s.saveGoal()
	s.recordGoal(session.GoalRecord{Event: "rung", Attempt: attempt, Rung: dec.Rung})
	s.broadcastGoal()
	s.queueGoalMessage(gen, tok, func() string { return msg })
	d.mu.Lock()
	hook := d.afterAdvanceQueue
	d.mu.Unlock()
	if hook != nil {
		hook()
	}
}

// goalWorkSigLocked fingerprints the workspace for the no-check ladder from
// a diff taken outside the lock. It counts the attempts whose diff since the
// last nudge was not empty. An untracked differ returns "", which the ladder
// reads as unknown, never as unchanged. d.mu is held.
func (s *wsSession) goalWorkSigLocked(tracking, changed bool) string {
	d := &s.goal
	if !tracking {
		return ""
	}
	if changed {
		d.workGen++
	}
	return fmt.Sprintf("w%d", d.workGen)
}

// The entry points the goal tool (stage 3) calls. Each refuses unless the
// goal is running, so a turn that a wake ran in a session with a paused goal
// cannot resume it through the tool.

func (s *wsSession) goalRunningLocked() error {
	if s.goal.g == nil || s.goal.g.State != goal.StateRunning {
		return errors.New(i18n.T("this session has no running goal"))
	}
	return nil
}

// goalDone records the model's done claim. The driver evaluates after the
// turn: with an external check the check decides, and on a ticket goal the
// criteria decide.
// The result says what decides the goal, for the model's tool result.
func (s *wsSession) goalDone(evidence string) (goalDecider, error) {
	d := &s.goal
	d.mu.Lock()
	defer d.mu.Unlock()
	if err := s.goalRunningLocked(); err != nil {
		return 0, err
	}
	d.doneClaim = true
	switch {
	case d.g.Kind == goal.KindTicket:
		return decidedByCriteria, nil
	case d.g.Check != nil:
		return decidedByCheck, nil
	}
	return decidedByClaim, nil
}

// goalDecider names what decides a goal after a done claim.
type goalDecider int

const (
	decidedByClaim goalDecider = iota + 1
	decidedByCheck
	decidedByCriteria
)

// goalBlocked ends the goal with the model's reason for the person.
func (s *wsSession) goalBlocked(reason string) error {
	d := &s.goal
	d.mu.Lock()
	if err := s.goalRunningLocked(); err != nil {
		d.mu.Unlock()
		return err
	}
	d.g.End(goal.OutcomeBlocked, strings.TrimSpace(reason))
	s.disarmGoalLocked()
	d.mu.Unlock()
	s.afterGoalChange("end", string(goal.OutcomeBlocked)+": "+reason)
	return nil
}

// goalWait asks the driver to sleep before the next check. The time left on
// the wall clock caps it, and the result is the wait after the cap.
func (s *wsSession) goalWait(dur time.Duration, reason string) (time.Duration, error) {
	if dur <= 0 {
		return 0, errors.New(i18n.T("a wait needs a positive duration"))
	}
	d := &s.goal
	d.mu.Lock()
	defer d.mu.Unlock()
	if err := s.goalRunningLocked(); err != nil {
		return 0, err
	}
	if left := d.g.Deadline.Sub(d.clock()); dur > left {
		dur = max(left, 0)
	}
	d.waitFor, d.waitReason = dur, strings.TrimSpace(reason)
	return dur, nil
}

// stopGoal ends the goal at a person's request. It cancels a running turn, a
// running check, a parked approval and a wait.
func (s *wsSession) stopGoal() error {
	d := &s.goal
	d.mu.Lock()
	if d.g == nil || d.g.State == goal.StateEnded {
		d.mu.Unlock()
		return errors.New(i18n.T("this session has no open goal"))
	}
	// A paused goal owns no turn. A turn that runs while it is paused is a
	// person's message or a wake, and stopping the goal must not kill it.
	wasRunning := d.g.State == goal.StateRunning
	d.g.End(goal.OutcomeStopped, "")
	s.disarmGoalLocked()
	d.mu.Unlock()
	if wasRunning {
		s.cancelTurnCause(errGoalEnded)
	}
	s.afterGoalChange("end", string(goal.OutcomeStopped))
	return nil
}

// resumeGoal resumes a paused goal at a person's request. A goal whose wall
// clock ran out ends instead, and the error says so.
func (s *wsSession) resumeGoal() error {
	d := &s.goal
	d.mu.Lock()
	if d.g == nil || d.g.State != goal.StatePaused {
		var err error
		if d.g != nil && d.g.State == goal.StateEnded {
			err = errors.New(i18n.T("the goal ended (%s) and cannot resume", string(d.g.Outcome)))
		} else {
			err = errors.New(i18n.T("this session has no paused goal"))
		}
		d.mu.Unlock()
		return err
	}
	if d.g.Expired(d.clock()) {
		d.g.End(goal.OutcomeOutOfTime, "")
		s.disarmGoalLocked()
		d.mu.Unlock()
		s.afterGoalChange("end", string(goal.OutcomeOutOfTime))
		return errors.New(i18n.T("the goal ran out of time while it was paused"))
	}
	if d.g.OverBudget(s.agent.Cost().CostUSD) {
		d.g.End(goal.OutcomeOutOfBudget, "")
		s.disarmGoalLocked()
		d.mu.Unlock()
		s.afterGoalChange("end", string(goal.OutcomeOutOfBudget))
		return errors.New(i18n.T("the goal reached its cost cap while it was paused"))
	}
	// A resume restarts the work, so it restarts the ladder too: the nudge
	// it sends is rung 1, and the evaluation state agrees with it. A goal
	// that paused at rung 2 cannot end as stuck on its first attempt back.
	d.g.State, d.g.Reason = goal.StateRunning, ""
	d.g.Rung, d.g.LastSig = 0, ""
	s.armGoalLocked()
	msg := s.goalNudgeLocked(1)
	gen, work := d.gen, d.work
	d.mu.Unlock()
	if work != nil {
		work.Rebase()
	}
	s.afterGoalChange("resume", "")
	s.queueGoalMessage(gen, 0, func() string { return msg })
	return nil
}

// expireGoal ends the goal when its wall clock runs out. It cancels a running
// turn, including one parked on an approval prompt.
func (s *wsSession) expireGoal(gen int) {
	d := &s.goal
	d.mu.Lock()
	if d.gen != gen || d.g == nil || d.g.State == goal.StateEnded {
		d.mu.Unlock()
		return
	}
	d.g.End(goal.OutcomeOutOfTime, "")
	s.disarmGoalLocked()
	d.mu.Unlock()
	s.cancelTurnCause(errGoalEnded)
	s.afterGoalChange("end", string(goal.OutcomeOutOfTime))
}

// goalUsage checks the cost cap after each model response, so one long turn
// cannot run past it.
func (s *wsSession) goalUsage(costNow float64) {
	d := &s.goal
	d.mu.Lock()
	if d.g == nil || d.g.State != goal.StateRunning || !d.g.OverBudget(costNow) {
		d.mu.Unlock()
		return
	}
	d.g.End(goal.OutcomeOutOfBudget, "")
	s.disarmGoalLocked()
	d.mu.Unlock()
	s.cancelTurnCause(errGoalEnded)
	s.afterGoalChange("end", string(goal.OutcomeOutOfBudget))
}

// pauseGoalLocked pauses a running goal and stops its context and timer. The
// deadline is checked again on resume. d.mu is held.
func (s *wsSession) pauseGoalLocked(reason string) {
	d := &s.goal
	d.g.Pause(reason)
	s.disarmGoalLocked()
}

// afterGoalChange stamps an ended goal's end time, persists the goal,
// records the step, and tells every client.
func (s *wsSession) afterGoalChange(event, detail string) {
	d := &s.goal
	d.mu.Lock()
	if d.g != nil && d.g.State == goal.StateEnded && d.g.Ended.IsZero() {
		d.g.Ended = d.clock()
		d.g.CostAtEnd = s.agent.Cost().CostUSD
	}
	d.mu.Unlock()
	s.syncGoalTool()
	s.saveGoal()
	g := s.goalSnapshot()
	attempt := 0
	if g != nil {
		attempt = g.Attempts
	}
	s.recordGoal(session.GoalRecord{Event: event, Detail: detail, Attempt: attempt})
	s.broadcastGoal()
}

func goalCheckProblem(res goalCheckResult) string {
	if res.Denied {
		return i18n.T("the check was not approved: %s", res.Err)
	}
	return i18n.T("the check could not run: %s", res.Err)
}

// --- persistence ------------------------------------------------------------

// goalBaselinePath is where the goal's start snapshot lives, beside the
// session file.
func (s *wsSession) goalBaselinePath() string {
	if s.sess == nil || s.sess.Path == "" {
		return ""
	}
	return s.sess.Path + ".goal-baseline.json"
}

// saveGoal writes the goal into the session's state sidecar.
func (s *wsSession) saveGoal() {
	if s.sess == nil || s.sess.Path == "" {
		return
	}
	s.goal.saveMu.Lock()
	defer s.goal.saveMu.Unlock()
	g := s.goalSnapshot()
	var b []byte
	if g != nil {
		b, _ = json.Marshal(g)
	}
	if err := s.ws.editGoalState(s.sess.StatePath(), b); err != nil && s.ws.diag != nil {
		s.ws.diag("goal: save state: " + err.Error())
	}
}

// editGoalState writes the goal tenant into the state file at path. It holds
// the state lock, so the write cannot lose a draft that a client saves at the
// same time.
func (w *Workspace) editGoalState(path string, b []byte) error {
	if path == "" {
		return nil
	}
	w.stateMu.Lock()
	defer w.stateMu.Unlock()
	state := session.LoadSessionState(path)
	state.SetGoal(b)
	return session.SaveSessionState(path, state)
}

// goalState reads the goal tenant from the state file at path.
func (w *Workspace) goalState(path string) (json.RawMessage, bool) {
	if path == "" {
		return nil, false
	}
	w.stateMu.Lock()
	defer w.stateMu.Unlock()
	return session.LoadSessionState(path).Goal()
}

// saveGoalBaseline writes the start snapshot so the end report survives a
// restart. A differ that is off writes nothing, and the report then says it
// cannot list the changed files.
func (s *wsSession) saveGoalBaseline() {
	path := s.goalBaselinePath()
	s.goal.mu.Lock()
	start := s.goal.start
	s.goal.mu.Unlock()
	if path == "" {
		return
	}
	b := start.ExportBaseline()
	if b == nil {
		// An earlier goal's snapshot must not stand in for this one after a
		// restart.
		if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) && s.ws.diag != nil {
			s.ws.diag("goal: remove baseline: " + err.Error())
		}
		return
	}
	raw, err := json.Marshal(b)
	if err == nil {
		err = privfs.WriteFile(path, raw)
	}
	if err != nil && s.ws.diag != nil {
		s.ws.diag("goal: save baseline: " + err.Error())
	}
}

// restoreGoal rebuilds the goal after the session reopens. A goal that was
// running comes back paused, because a goal resumes only when a person is
// present. One whose wall clock ran out while terva was down ends instead.
func (s *wsSession) restoreGoal() {
	if s.sess == nil || s.sess.Path == "" {
		return
	}
	raw, ok := s.ws.goalState(s.sess.StatePath())
	if !ok {
		return
	}
	var g goal.Goal
	if err := json.Unmarshal(raw, &g); err != nil {
		return
	}
	// The no-check signal counts workspace changes in memory, and that count
	// starts over in this process. A stored signal from before the restart
	// could then match by accident and climb the ladder, so the comparison
	// starts over too: the next attempt is rung 1.
	g.LastSig = ""
	d := &s.goal
	d.mu.Lock()
	d.g = &g
	d.start = tools.NewWorkspaceDiffer(s.goalRoot)
	d.work = tools.NewWorkspaceDiffer(s.goalRoot)
	event := ""
	if g.State == goal.StateRunning {
		if g.Expired(d.clock()) {
			g.End(goal.OutcomeOutOfTime, "")
			event = "end"
		} else {
			g.Pause(i18n.T("terva restarted"))
			event = "pause"
		}
		g.Rev++
	}
	d.mu.Unlock()
	if path := s.goalBaselinePath(); path != "" {
		if b, err := readGoalBaseline(path); err == nil {
			d.start.ImportBaseline(b)
		}
	}
	if event != "" {
		s.afterGoalChange(event, string(g.Outcome))
	}
}

// recordGoal writes a goal row into the session file through the agent's
// serialized store writer.
func (s *wsSession) recordGoal(rec session.GoalRecord) {
	if s.agent == nil {
		return
	}
	s.agent.AppendRecord(func(ts core.TranscriptStore) error {
		if r, ok := ts.(interface {
			AppendGoal(session.GoalRecord) error
		}); ok {
			return r.AppendGoal(rec)
		}
		return nil
	})
}

// goalRoot is the directory the goal's differs walk.
func (s *wsSession) goalRoot() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cwd
}

func (s *wsSession) goalRunner() goalCheckRunner {
	s.goal.mu.Lock()
	defer s.goal.mu.Unlock()
	if s.goal.run != nil {
		return s.goal.run
	}
	return s.runGoalCheck
}

// --- the check ---------------------------------------------------------------

// runGoalCheck runs the goal's check command through the session's own bash
// tool and its own gate, so the check gets exactly the approval decision the
// model's bash call would get in the session's mode: no prompt in workspace
// and yolo, a prompt in auto-edit and ask, a refusal in plan.
//
// 🔑 The person typed the command, but the model can edit what it runs. A
// check that skipped the gate would run model-written code with no prompt in
// a mode where the model's own call would prompt.
//
// The bash timeout starts only once the gate allows the call, so the time a
// check waits for approval does not count toward it.
func (s *wsSession) runGoalCheck(ctx context.Context, command string, timeout time.Duration) goalCheckResult {
	tctx, tool, ok := s.agent.ToolForCall(ctx, "bash")
	if !ok {
		return goalCheckResult{Err: i18n.T("this session has no bash tool")}
	}
	secs := int(math.Ceil(timeout.Seconds()))
	args, _ := json.Marshal(map[string]any{"command": command, "timeout": secs})
	s.goal.mu.Lock()
	s.goal.checkSeq++
	id := fmt.Sprintf("goal-check-%d", s.goal.checkSeq)
	s.goal.mu.Unlock()
	call := provider.ToolCallBlock{ID: id, Name: "bash", Arguments: args}
	if gate := s.agent.Gate(); gate != nil {
		allowed, reason, mod := gate.CheckTool(tctx, call, tool)
		if ctx.Err() != nil {
			return goalCheckResult{Err: ctx.Err().Error()}
		}
		if !allowed {
			return goalCheckResult{Denied: true, Err: reason}
		}
		if len(mod) > 0 && json.Valid(mod) {
			args = mod
		}
	}
	res, err := tool.Execute(tctx, args, nil)
	if err != nil {
		return goalCheckResult{Err: err.Error()}
	}
	exit, timedOut, full := bashResultFacts(res.Details)
	out := cleanCheckOutput(resultText(res), full)
	if timedOut {
		// cleanCheckOutput drops the bash trailer, which is where bash says
		// it stopped the command. Say it here, with the bound, so the person
		// can tell a failing check from a timeout that is too short.
		out = strings.TrimSpace(i18n.T("check timed out after %s", fmtCheckTimeout(timeout)) + "\n" + out)
	}
	return goalCheckResult{Ran: true, Pass: exit == 0 && !timedOut, TimedOut: timedOut, Output: out}
}

// fmtCheckTimeout prints a timeout the way a person writes one: 10m, 90s,
// 1h30m.
func fmtCheckTimeout(d time.Duration) string {
	s := d.Round(time.Second).String() // 10m0s, 1m30s, 1h30m0s, 1h0m0s
	if strings.HasSuffix(s, "m0s") {
		s = strings.TrimSuffix(s, "0s")
	}
	if strings.HasSuffix(s, "h0m") {
		s = strings.TrimSuffix(s, "0m")
	}
	return s
}

func bashResultFacts(details any) (exit int, timedOut bool, fullPath string) {
	exit = -1
	m, ok := details.(map[string]any)
	if !ok {
		return exit, false, ""
	}
	switch v := m["exit_code"].(type) {
	case int:
		exit = v
	case float64:
		exit = int(v)
	}
	timedOut, _ = m["timed_out"].(bool)
	fullPath, _ = m["full_output_path"].(string)
	return exit, timedOut, fullPath
}

func resultText(res core.ToolResult) string {
	var b strings.Builder
	for _, c := range res.Content {
		if t, ok := c.(provider.TextBlock); ok {
			b.WriteString(t.Text)
		}
	}
	return b.String()
}

// cleanCheckOutput strips the bash tool's frame from a result: the "$ cmd"
// line, the trailing "[exit N] ... Took Xs" line, and the spill path. The
// ladder compares outputs, and a random spill path would make every failure
// look new.
func cleanCheckOutput(text, fullPath string) string {
	if strings.HasPrefix(text, "$ ") {
		if i := strings.IndexByte(text, '\n'); i >= 0 {
			text = text[i+1:]
		}
	}
	if i := strings.LastIndex(text, "\n[exit "); i >= 0 {
		text = text[:i]
	} else if strings.HasPrefix(text, "[exit ") {
		text = ""
	}
	if fullPath != "" {
		text = strings.ReplaceAll(text, fullPath, "<full output>")
	}
	return strings.TrimSpace(text)
}

// --- the messages -------------------------------------------------------------

// goalHasTool reports whether a running goal's turns carry the goal tool.
// The goal lock may be held: the lock order is goal.mu, then s.mu.
func (s *wsSession) goalHasTool() bool {
	return build.HasBaseWorkspaceTools(s.argsSnapshot())
}

// goalFirstMessageLocked is the goal's opening message. d.mu is held.
func (s *wsSession) goalFirstMessageLocked() string {
	d := &s.goal
	g := *d.g
	var b strings.Builder
	b.WriteString(goalTag + " " + i18n.P("goal.start", "Work toward this goal until it is met.") + "\n\n")
	b.WriteString(i18n.P("goal.objective", "Goal: %s", g.Objective) + "\n")
	if d.ticket != nil {
		b.WriteString(goalTicketBlock(d.ticket, s.goalHasTool()) + "\n\n")
	}
	b.WriteString(s.goalCheckLine(&g) + "\n")
	b.WriteString(i18n.P("goal.time_left", "Time left: %s.", fmtGoalLeft(g.Deadline.Sub(d.clock()))))
	return b.String()
}

// goalCheckVerdict is the word a check row records. Attempt 0 on a row is
// the check before the first prompt.
func goalCheckVerdict(res goalCheckResult) string {
	switch {
	case res.Denied:
		return "denied"
	case res.Err != "":
		return "error"
	case res.Pass:
		return "pass"
	case res.TimedOut:
		return "timeout"
	}
	return "fail"
}

// goalCheckLabel names the check in a model message. A preset shows as its
// @name. Its command text stays in user configuration, because a person can
// keep a literal credential there, and a model message reaches the provider
// and the transcript.
func goalCheckLabel(c *goal.Check) string {
	if c.Preset != "" {
		return "@" + c.Preset
	}
	return c.Command
}

func (s *wsSession) goalCheckLine(g *goal.Goal) string {
	hasTool := s.goalHasTool()
	switch {
	case g.Kind == goal.KindTicket && g.Check != nil && hasTool:
		return i18n.P("goal.ticket_check_tool", "After each turn, terva runs the check `%s`. The goal is met when the ticket has no open criteria and the check passes. If you must wait for another system, call the goal tool with wait.", goalCheckLabel(g.Check))
	case g.Kind == goal.KindTicket && g.Check != nil:
		return i18n.P("goal.ticket_check", "After each turn, terva runs the check `%s`. The goal is met when the ticket has no open criteria and the check passes.", goalCheckLabel(g.Check))
	case g.Kind == goal.KindTicket:
		return i18n.P("goal.ticket_self", "The goal has no check. The goal is met when the ticket has no open criteria.")
	case g.Check != nil && hasTool:
		return i18n.P("goal.check_tool", "After each turn, terva runs the check `%s`. The goal is met when the check passes. If you must wait for another system, call the goal tool with wait.", goalCheckLabel(g.Check))
	case g.Check != nil:
		return i18n.P("goal.check", "After each turn, terva runs the check `%s`. The goal is met when the check passes.", goalCheckLabel(g.Check))
	case hasTool:
		return i18n.P("goal.self_tool", "The goal has no check. When the work is complete, call the goal tool with done and give the evidence.")
	default:
		return i18n.P("goal.self", "The goal has no check. A person decides when the work is complete.")
	}
}

// goalNudgeLocked builds the message for a rung. d.mu is held.
func (s *wsSession) goalNudgeLocked(rung int) string {
	g := s.goal.g
	var b strings.Builder
	if rung >= 2 {
		b.WriteString(goalTag + " " + i18n.P("goal.rung2", "The result is the same as on the last attempt. Do not try the same fix again. List what blocks you. Then try a different approach."))
		if s.goalHasTool() {
			b.WriteString(" " + i18n.P("goal.rung2_blocked", "If a person must act, call the goal tool with blocked and give the reason."))
		}
	} else {
		b.WriteString(goalTag + " " + i18n.P("goal.rung1", "The goal is not met yet. Continue the work."))
	}
	b.WriteString("\n\n" + i18n.P("goal.objective", "Goal: %s", g.Objective) + "\n")
	b.WriteString(i18n.P("goal.attempt", "Attempt %d. Time left: %s.", g.Attempts+1, fmtGoalLeft(g.Deadline.Sub(s.goal.clock()))))
	if g.Kind == goal.KindTicket {
		b.WriteString("\n" + goalCriteriaLine(g))
	}
	if g.Check != nil && g.LastPass {
		// Only a ticket goal gets here: the check passes and criteria are
		// still open.
		b.WriteString("\n\n" + i18n.P("goal.check_passed_open", "The check `%s` passes, but the ticket still has open criteria. Finish them and check them off.", goalCheckLabel(g.Check)))
	} else if g.Check != nil && g.LastOutput != "" {
		b.WriteString("\n\n" + i18n.P("goal.check_failed", "The check `%s` did not pass. These are the last lines of its output:", goalCheckLabel(g.Check)))
		b.WriteString("\n```\n" + goal.Tail(g.LastOutput, goalOutputTail) + "\n```")
	}
	return b.String()
}

func fmtGoalLeft(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	return d.Round(time.Minute).String()
}

func readGoalBaseline(path string) (*tools.DifferBaseline, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var b tools.DifferBaseline
	if err := json.Unmarshal(raw, &b); err != nil {
		return nil, err
	}
	return &b, nil
}
