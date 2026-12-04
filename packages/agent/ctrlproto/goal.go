package ctrlproto

import (
	"context"
	"time"
)

// A session's goal: an objective, a done check and a budget that a person
// sets. The workspace's goal driver re-prompts the session after each turn
// until the goal is met, the model reports it is blocked, or the budget runs
// out. docs/goals.md is the user guide and docs/proposals/goal-driver.md the
// design record.

// GoalController is optional. A replay carrier has no driver, and answers
// CodeUnsupported.
//
// 🔑 Only a person starts or resumes a goal. GoalStart and GoalResume need
// write and spend, as a prompt does, and the implementation refuses a session
// that a talkoot drives and a swarm sub-agent's session, because neither has
// a person at each turn. A caller that holds steer is refused too: steer lets
// a caller drive a team, not attend each of its turns.
type GoalController interface {
	// GoalStart starts a goal on sess. It refuses while sess has a goal that
	// has not ended.
	GoalStart(ctx context.Context, sess string, p GoalStartParams) (GoalResult, error)
	// GoalStop ends the open goal on sess as stopped. It cancels a running
	// turn, check or wait that belongs to the goal.
	GoalStop(ctx context.Context, sess string) (GoalResult, error)
	// GoalResume resumes the paused goal on sess. A goal whose wall clock or
	// cost cap ran out while it was paused ends instead, and the call fails
	// with the reason.
	GoalResume(ctx context.Context, sess string) (GoalResult, error)
	// GoalGet reads the goal on sess. Goal is nil when sess never had one.
	GoalGet(ctx context.Context, sess string) (GoalResult, error)
}

// GoalStartParams is the payload of [MethodGoalStart]. The durations are Go
// duration text, such as "20m" or "4h".
type GoalStartParams struct {
	// Objective is the goal in the person's words. Leave it empty with
	// Ticket set.
	Objective string `json:"objective"`
	// Ticket starts a ticket goal: a ticket ID or a unique prefix of one.
	// The objective comes from the ticket, and the goal is met when every
	// acceptance criterion is checked and, with Check set, the check
	// passes.
	Ticket string `json:"ticket,omitempty"`
	// Check is the command that decides the goal, or "@name" for a
	// goal_checks preset in the user configuration. Empty means a
	// self-check.
	Check string `json:"check,omitempty"`
	// CheckTimeout bounds one run of the check. Empty means
	// goal_check_timeout, or 10m.
	CheckTimeout string `json:"check_timeout,omitempty"`
	// MaxTime is the wall clock. Empty means 8h.
	MaxTime string `json:"max_time,omitempty"`
	// MaxCostUSD caps what the goal may spend. Zero means no cap.
	MaxCostUSD float64 `json:"max_cost_usd,omitempty"`
}

// GoalResult is the answer of every goal verb.
type GoalResult struct {
	Goal *GoalView `json:"goal"`
}

// GoalView is a goal as a client shows it.
type GoalView struct {
	Objective string `json:"objective"`
	// Kind is "plain" or "ticket".
	Kind   string `json:"kind"`
	Ticket string `json:"ticket,omitempty"`
	// CriteriaChecked and CriteriaTotal count a ticket goal's acceptance
	// criteria as of its last attempt.
	CriteriaChecked int `json:"criteria_checked,omitempty"`
	CriteriaTotal   int `json:"criteria_total,omitempty"`
	// CheckKind is "command" for an external check and "self" for a
	// self-check.
	CheckKind string `json:"check_kind"`
	// Check names the external check: "@name" for a preset, else the
	// command. A preset's command stays in the user configuration.
	Check string `json:"check,omitempty"`
	// Tier is what a met goal ends as: "verified" with an external check,
	// "self-checked" without one.
	Tier string `json:"tier"`
	// State is "running", "paused" or "ended".
	State string `json:"state"`
	// Outcome says why an ended goal ended: verified, self-checked,
	// blocked, out-of-time, out-of-budget, stopped or stuck.
	Outcome string `json:"outcome,omitempty"`
	// Reason is the model's blocked reason, or why the goal paused.
	Reason string `json:"reason,omitempty"`
	// Rev counts the goal's changes. Of two views of one goal (the same
	// Started), keep the one with the higher Rev: an event and a verb's
	// result can arrive in either order.
	Rev      int       `json:"rev"`
	Attempts int       `json:"attempts"`
	Rung     int       `json:"rung"`
	Started  time.Time `json:"started"`
	Deadline time.Time `json:"deadline"`
	// Ended is when the goal ended. Zero while it is open.
	Ended      time.Time `json:"ended,omitzero"`
	MaxCostUSD float64   `json:"max_cost_usd,omitempty"`
	// CostAtStart is the session's cost when the goal started. A client
	// that follows the session's cost shows the spend as cost minus this.
	CostAtStart float64 `json:"cost_at_start"`
	// SpentUSD is the spend when the view was taken.
	SpentUSD float64 `json:"spent_usd"`
	// LastOutput is the tail of the last check output.
	LastOutput string `json:"last_output,omitempty"`
	// Changed lists the files that an ended goal changed, test files
	// first. ChangedUnknown says that terva could not track them, such as
	// in a tree above the differ's file limit.
	Changed        []string `json:"changed,omitempty"`
	ChangedUnknown bool     `json:"changed_unknown,omitempty"`
}
