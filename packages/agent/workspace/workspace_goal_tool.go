package workspace

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"terva.sh/terva/packages/agent/build"
	"terva.sh/terva/packages/agent/goal"
	"terva.sh/terva/packages/core"
	"terva.sh/terva/packages/i18n"
	"terva.sh/terva/packages/provider"
)

// The goal tool: stage 3 of docs/proposals/goal-driver.md. The model reports
// done, blocked or wait through it, and each action calls a driver entry point
// in workspace_goal.go. The tool adds no behavior of its own.
//
// 🔑 The tool is in the tool set only while the goal runs. injectExtraTools
// adds it from the goal's state, so every rebuild keeps it or drops it, and
// syncGoalTool asks for a rebuild when the state changes. The entry points
// refuse a call unless the goal runs, so a stale tool set grants nothing.

// goalToolDesc is the English default for tool.goal.description. A const,
// because the extractor cannot resolve an inline concatenation.
const goalToolDesc = "Report on the goal that a person set for this session. Use this tool only while a goal runs.\n\n" +
	"Call it with done when the work is complete, and give the evidence. When the goal has a check, terva runs the check after the turn, and the check decides. When the goal has no check, your claim ends the goal.\n\n" +
	"Call it with blocked when a person must act before the work can continue, and give the reason. The goal ends, and terva shows the reason to the person.\n\n" +
	"Call it with wait when the work waits for another system, such as a CI run. Give a duration, such as 10m. Your turn ends. terva then waits with no model call, runs the check again, and sends you the result. The time left on the goal limits the wait."

// goalTool is the model's side of the session's goal.
type goalTool struct{ s *wsSession }

func (t *goalTool) Name() string { return "goal" }

// PermissionMeta classifies goal as read-only and built-in: it records the
// model's report (done, blocked, or wait) without touching files or granting
// authority, so it runs unasked and stays available in plan mode.
func (t *goalTool) PermissionMeta() core.ToolPermissionMeta {
	return core.ToolPermissionMeta{ReadOnly: true, Builtin: true}
}

func (t *goalTool) Description() string {
	return i18n.D("tool.goal.description", goalToolDesc)
}

func (t *goalTool) Schema() json.RawMessage {
	return json.RawMessage(`{
  "type": "object",
  "properties": {
    "action": {
      "type": "string",
      "enum": ["done", "blocked", "wait"],
      "description": "The report: done, blocked, or wait."
    },
    "evidence": {
      "type": "string",
      "description": "For done: what shows that the work is complete, such as the command that passes."
    },
    "reason": {
      "type": "string",
      "description": "For blocked: what a person must do. For wait: the system that you wait for."
    },
    "duration": {
      "type": "string",
      "description": "For wait: how long to wait before the next check, such as 10m or 1h."
    }
  },
  "required": ["action"]
}`)
}

type goalToolArgs struct {
	Action   string `json:"action"`
	Evidence string `json:"evidence"`
	Reason   string `json:"reason"`
	Duration string `json:"duration"`
}

func (t *goalTool) Execute(_ context.Context, raw json.RawMessage, _ func(string)) (core.ToolResult, error) {
	var a goalToolArgs
	if err := json.Unmarshal(raw, &a); err != nil {
		return goalToolErr(fmt.Sprintf("goal: the arguments are not valid: %v", err)), nil
	}
	s := t.s
	switch strings.TrimSpace(a.Action) {
	case "done":
		evidence := strings.TrimSpace(a.Evidence)
		if evidence == "" {
			return goalToolErr("goal: done needs evidence"), nil
		}
		decider, err := s.goalDone(evidence)
		if err != nil {
			return goalToolErr("goal: " + err.Error()), nil
		}
		switch decider {
		case decidedByCriteria:
			return goalToolOK("terva evaluates the goal after this turn. The ticket's criteria decide whether the goal is met, so check each one off when it is complete."), nil
		case decidedByCheck:
			return goalToolOK("terva runs the check after this turn. The check decides whether the goal is met."), nil
		}
		return goalToolOK("terva ends the goal as self-checked after this turn."), nil
	case "blocked":
		reason := strings.TrimSpace(a.Reason)
		if reason == "" {
			return goalToolErr("goal: blocked needs a reason"), nil
		}
		if err := s.goalBlocked(reason); err != nil {
			return goalToolErr("goal: " + err.Error()), nil
		}
		s.goal.endTurn.Store(true)
		return goalToolOK("The goal ended as blocked. terva shows your reason to the person. Your turn ends now."), nil
	case "wait":
		d, err := time.ParseDuration(strings.TrimSpace(a.Duration))
		if err != nil || d <= 0 {
			return goalToolErr(fmt.Sprintf("goal: wait needs a positive duration such as 10m, not %q", a.Duration)), nil
		}
		got, err := s.goalWait(d, a.Reason)
		if err != nil {
			return goalToolErr("goal: " + err.Error()), nil
		}
		s.goal.endTurn.Store(true)
		return goalToolOK(fmt.Sprintf("terva waits %s, then evaluates the goal and sends you the result. Your turn ends now.", got.Round(time.Second))), nil
	}
	return goalToolErr(fmt.Sprintf("goal: the action must be done, blocked, or wait, not %q", a.Action)), nil
}

func goalToolOK(msg string) core.ToolResult {
	return core.ToolResult{Content: []provider.Content{provider.TextBlock{Text: msg}}}
}

func goalToolErr(msg string) core.ToolResult {
	return core.ToolResult{Content: []provider.Content{provider.TextBlock{Text: msg}}, IsError: true}
}

// goalTurnGate ends the turn after a batch in which the model called the goal
// tool with blocked or wait. The turn then ends cleanly, as a finished answer
// would, and the driver acts on the report.
type goalTurnGate struct{ s *wsSession }

var _ core.StepGater = goalTurnGate{}

func (g goalTurnGate) StepGate() core.StepGate {
	return core.StepGate{
		Cause: "goal",
		// A report from a turn that a cancel cut short belongs to no batch
		// that After sees.
		Begin: func() { g.s.goal.endTurn.Store(false) },
		After: func(context.Context, core.StepState, func(core.AgentEvent)) bool {
			return g.s.goal.endTurn.Swap(false)
		},
	}
}

// goalToolWanted reports whether the session's tool set carries the goal
// tool: while its goal runs, in a session with the base tools.
//
// 🔑 It takes the goal lock from inside injectExtraTools. The lock order is
// goal.mu, then s.mu, so no caller may hold s.mu here. Neither caller does:
// buildSession takes no lock around the injection, and rebuildTools calls
// argsSnapshot, which takes s.mu, so a caller that held it would already
// deadlock.
func (s *wsSession) goalToolWanted(args build.Args) bool {
	if !build.HasBaseWorkspaceTools(args) {
		return false
	}
	d := &s.goal
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.g != nil && d.g.State == goal.StateRunning
}

// syncGoalTool rebuilds the tool set when the goal tool's presence no longer
// matches the goal's state. The goal lock must not be held: a rebuild reads
// the state through injectExtraTools.
//
// 🔑 A rebuild that lands during a turn takes effect on the next turn,
// because a turn keeps the tool set it started with. A start or a resume
// syncs before it queues the goal's message, so that turn has the tool.
func (s *wsSession) syncGoalTool() {
	if s.agent == nil {
		return
	}
	_, have := s.agent.LookupTool("goal")
	if s.goalToolWanted(s.argsSnapshot()) != have {
		s.rebuildTools("goal")
	}
}
