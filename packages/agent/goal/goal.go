// Package goal holds the rules of a goal: an objective, a done check, and a
// budget that a person sets with /goal. The workspace's goal driver re-prompts
// a session after each turn until the goal is met, the model reports it is
// blocked, or the budget runs out. This package decides; it runs nothing. The
// driver gathers the evidence, asks Evaluate what it means, and acts on the
// answer. docs/proposals/goal-driver.md is the design record.
package goal

import (
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// Kind says what decides a goal's self-check.
type Kind string

const (
	// KindPlain is a goal from a free-text objective. Its self-check is the
	// model's done claim.
	KindPlain Kind = "plain"
	// KindTicket is a goal seeded from a ticket. Its self-check is every
	// acceptance criterion checked, and a done claim only asks for an
	// evaluation.
	KindTicket Kind = "ticket"
)

// State is where a goal is in its life.
type State string

const (
	StateRunning State = "running"
	// StatePaused waits for a person to resume it. An interrupt, a denied
	// check approval, a check that cannot run, and a restart all pause.
	StatePaused State = "paused"
	StateEnded  State = "ended"
)

// Outcome is why a goal ended.
type Outcome string

const (
	OutcomeVerified    Outcome = "verified"     // met, and the external check passed
	OutcomeSelfChecked Outcome = "self-checked" // met on the model's own claim or the ticket's criteria
	OutcomeBlocked     Outcome = "blocked"      // the model handed back with a reason
	OutcomeOutOfTime   Outcome = "out-of-time"  // the wall clock ran out
	OutcomeOutOfBudget Outcome = "out-of-budget"
	OutcomeStopped     Outcome = "stopped" // a person stopped it
	OutcomeStuck       Outcome = "stuck"   // the ladder reached its top rung
)

// TopRung is the rung at which the ladder stops the goal.
const TopRung = 3

// Check is a goal's external check. In v1 it is always a command.
type Check struct {
	// Command is the shell line the driver runs. A preset is resolved into
	// it when the goal starts, so a later edit of goal_checks does not
	// change a running goal.
	Command string `json:"command"`
	// Preset names the goal_checks entry the command came from, if any. For
	// display only.
	Preset string `json:"preset,omitempty"`
	// Timeout bounds one run.
	Timeout time.Duration `json:"timeout"`
}

// Goal is one goal's whole state. It round-trips through the session's
// state sidecar, so a reload rebuilds it exactly.
type Goal struct {
	Objective string    `json:"objective"`
	Kind      Kind      `json:"kind"`
	Ticket    string    `json:"ticket,omitempty"` // KindTicket only
	Check     *Check    `json:"check,omitempty"`  // nil: self-check only
	Started   time.Time `json:"started"`
	Deadline  time.Time `json:"deadline"`
	// Ended is when the goal ended. The driver stamps it, and it is zero
	// while the goal is open.
	Ended time.Time `json:"ended,omitzero"`
	// MaxCostUSD caps what the goal may spend, counted from CostAtStart.
	// Zero means no cap.
	MaxCostUSD  float64 `json:"max_cost_usd,omitempty"`
	CostAtStart float64 `json:"cost_at_start"`
	// CostAtEnd is the session's cost when the goal ended, stamped with
	// Ended, so the work a session does after its goal does not count as
	// the goal's spend.
	CostAtEnd float64 `json:"cost_at_end,omitempty"`

	State   State   `json:"state"`
	Outcome Outcome `json:"outcome,omitempty"`
	// Reason carries the model's blocked reason, the check error that paused
	// the goal, or why a person's resume was refused.
	Reason string `json:"reason,omitempty"`

	// Rev counts the goal's changes: each start, resume, pause, attempt and
	// end. A client that holds a view keeps the higher one, because views
	// reach it by more than one path. It persists, so a restart does not
	// count from zero below a view a client already holds.
	Rev int `json:"rev,omitempty"`

	Attempts   int    `json:"attempts"`
	Rung       int    `json:"rung"`
	LastSig    string `json:"last_sig,omitempty"`
	LastOutput string `json:"last_output,omitempty"`
	// LastPass says the last check passed. A ticket goal can pass its check
	// with criteria still open, and its nudge must not call that a failure.
	LastPass bool `json:"last_pass,omitempty"`
	// CriteriaChecked and CriteriaTotal are a ticket goal's acceptance
	// criteria as the last count found them: at the start, then at each
	// attempt.
	CriteriaChecked int `json:"criteria_checked,omitempty"`
	CriteriaTotal   int `json:"criteria_total,omitempty"`
}

// New builds a running goal. maxTime must be positive: the wall clock is
// required.
func New(objective string, kind Kind, ticket string, check *Check, now time.Time, maxTime time.Duration, maxCostUSD, costNow float64) *Goal {
	return &Goal{
		Objective:   objective,
		Kind:        kind,
		Ticket:      ticket,
		Check:       check,
		Started:     now,
		Deadline:    now.Add(maxTime),
		MaxCostUSD:  maxCostUSD,
		CostAtStart: costNow,
		State:       StateRunning,
	}
}

// Expired reports whether the wall clock has run out at now. The clock counts
// real time from the start, through pauses and approval waits.
func (g *Goal) Expired(now time.Time) bool { return !now.Before(g.Deadline) }

// Spent is what the goal has cost so far, given the session's cumulative cost.
func (g *Goal) Spent(costNow float64) float64 { return costNow - g.CostAtStart }

// OverBudget reports whether the goal's spend has reached its cap.
func (g *Goal) OverBudget(costNow float64) bool {
	return g.MaxCostUSD > 0 && g.Spent(costNow) >= g.MaxCostUSD
}

// End moves the goal to its terminal state. A goal that already ended keeps
// its first outcome: the first reason to stop is the one the person reads.
func (g *Goal) End(o Outcome, reason string) {
	if g.State == StateEnded {
		return
	}
	g.State, g.Outcome = StateEnded, o
	if reason != "" {
		g.Reason = reason
	}
}

// Pause moves a running goal to paused. Anything else is left alone.
func (g *Goal) Pause(reason string) {
	if g.State != StateRunning {
		return
	}
	g.State, g.Reason = StatePaused, reason
}

// Evidence is what the driver gathered after a turn.
type Evidence struct {
	// CheckRan is true when the external check ran this attempt. A goal with
	// a check that did not run (it errored, or approval was denied) never
	// reaches Evaluate: the driver pauses it first.
	CheckRan bool
	Pass     bool
	Output   string
	// TimedOut marks a check that ran past its timeout. It is a failure.
	TimedOut bool

	// DoneClaim is true when the model called goal with done this turn.
	DoneClaim bool
	// CriteriaChecked and CriteriaTotal count a ticket goal's acceptance
	// criteria. Ignored for a plain goal.
	CriteriaChecked, CriteriaTotal int
	// WorkSig fingerprints the workspace. Empty means unknown: the differ is
	// off for a tree that size, and the workspace half of the signal then
	// counts as unknown, never as unchanged.
	WorkSig string
	// AfterWait is true when this attempt follows a wait. The ladder never
	// climbs on it.
	AfterWait bool
}

// Decision is what Evaluate concluded.
type Decision struct {
	Met  bool
	Tier Outcome // OutcomeVerified or OutcomeSelfChecked when Met
	// Rung is the nudge to send when not Met. TopRung means stop.
	Rung int
}

// Evaluate applies the completion rule and, when the goal is not met, the
// ladder. It updates the goal's attempt count, rung and signal, and ends it
// when it is met or stuck. It does nothing to a goal that is not running.
func (g *Goal) Evaluate(ev Evidence) Decision {
	if g.State != StateRunning {
		return Decision{}
	}
	g.Attempts++
	if g.Kind == KindTicket {
		g.CriteriaChecked, g.CriteriaTotal = ev.CriteriaChecked, ev.CriteriaTotal
	}
	if met, tier := g.met(ev); met {
		g.End(tier, "")
		return Decision{Met: true, Tier: tier}
	}

	sig := g.signal(ev)
	switch {
	case ev.AfterWait:
		// Hold the rung. A CI run still pending gives the same output by
		// design, and a wait leaves the workspace unchanged.
		if g.Rung == 0 {
			g.Rung = 1
		}
	case g.LastSig != "" && sig == g.LastSig:
		g.Rung++
	default:
		g.Rung = 1
	}
	g.LastSig = sig
	if ev.CheckRan {
		g.LastOutput, g.LastPass = ev.Output, ev.Pass
	}
	if g.Rung >= TopRung {
		g.Rung = TopRung
		g.End(OutcomeStuck, "")
	}
	return Decision{Rung: g.Rung}
}

// MetBeforeStart reports whether a passing check before the first prompt ends
// the goal. Only a plain goal ends there. A ticket goal starts with at least
// one unchecked criterion, so a passing check never ends it at this point.
func (g *Goal) MetBeforeStart(pass bool) bool {
	if g.State != StateRunning || g.Check == nil || !pass || g.Kind != KindPlain {
		return false
	}
	g.End(OutcomeVerified, "")
	return true
}

// met is the completion rule. With an external check, the check decides; a
// done claim adds nothing to a pass. A ticket goal also needs every criterion
// checked, and its done claim never ends it.
func (g *Goal) met(ev Evidence) (bool, Outcome) {
	if g.Kind == KindTicket {
		if ev.CriteriaTotal == 0 || ev.CriteriaChecked < ev.CriteriaTotal {
			return false, ""
		}
		if g.Check == nil {
			return true, OutcomeSelfChecked
		}
		return ev.CheckRan && ev.Pass, OutcomeVerified
	}
	if g.Check != nil {
		return ev.CheckRan && ev.Pass, OutcomeVerified
	}
	return ev.DoneClaim, OutcomeSelfChecked
}

// signal is what the ladder compares between attempts. With a check it is
// the normalised output, and for a ticket goal the checked count joins it, so
// a model that checks one criterion per attempt never climbs. Without a
// check it is the workspace fingerprint and the checked count. A plain goal
// with no check and no fingerprint has no signal, so it never climbs.
func (g *Goal) signal(ev Evidence) string {
	count := "c=" + strconv.Itoa(ev.CriteriaChecked)
	if g.Check != nil {
		// The prefix keeps the signal non-empty: a check that fails silently
		// (false) still repeats, and an empty LastSig means "no attempt yet".
		s := "out:" + Normalize(ev.Output)
		if ev.TimedOut {
			s = "timeout|" + s
		}
		if g.Kind == KindTicket {
			s += "|" + count
		}
		return s
	}
	work := ev.WorkSig
	if work == "" {
		if g.Kind != KindTicket {
			// No evidence either way. An empty signal never matches, so the
			// ladder holds and only the budgets end the goal. A ticket goal
			// still climbs on its criteria count.
			return ""
		}
		work = "unknown"
	}
	return work + "|" + count
}

var digitRun = regexp.MustCompile(`[0-9]+`)

// Normalize prepares check output for comparison. Each run of digits becomes
// one placeholder, so durations and timestamps (ok 0.42s, ok 0.44s) do not
// read as progress. The rule is simple on purpose: it can merge two failures
// that differ only in a line number, and a failure that prints a random value
// outside digits never repeats. The budgets still end that goal.
func Normalize(out string) string {
	return digitRun.ReplaceAllString(strings.TrimSpace(out), "#")
}

// Tail returns at most the last n bytes of s, cut at a line start when one
// falls inside the window, for quoting in a nudge.
func Tail(s string, n int) string {
	if len(s) <= n {
		return s
	}
	t := s[len(s)-n:]
	// Step past continuation bytes, so the quote starts on a whole rune.
	for len(t) > 0 && !utf8.RuneStart(t[0]) {
		t = t[1:]
	}
	if i := strings.IndexByte(t, '\n'); i >= 0 && i < len(t)-1 {
		t = t[i+1:]
	}
	return t
}

// IsTestPath reports whether a slash-separated path names a test file or a
// file under a test directory. The end report lists these first, so a person
// sees at once when a goal changed the tests its check runs.
func IsTestPath(p string) bool {
	base := path.Base(p)
	for _, dir := range strings.Split(path.Dir(p), "/") {
		switch dir {
		case "test", "tests", "testdata", "__tests__", "spec":
			return true
		}
	}
	stem := strings.TrimSuffix(base, path.Ext(base))
	return strings.HasSuffix(stem, "_test") || strings.HasPrefix(stem, "test_") ||
		strings.HasSuffix(stem, ".test") || strings.HasSuffix(stem, ".spec") ||
		strings.HasSuffix(stem, "_spec")
}

// OrderChanged sorts the paths a goal changed: test files first, then the
// rest, each group in path order. It sorts a copy.
func OrderChanged(paths []string) []string {
	out := slices.Clone(paths)
	slices.SortStableFunc(out, func(a, b string) int {
		ta, tb := IsTestPath(a), IsTestPath(b)
		switch {
		case ta && !tb:
			return -1
		case tb && !ta:
			return 1
		}
		return strings.Compare(a, b)
	})
	return out
}
