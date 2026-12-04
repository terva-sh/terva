package tools

import (
	"slices"
	"strings"

	"terva.sh/terva/packages/agent/swarm"
	"terva.sh/terva/packages/core"
	"terva.sh/terva/packages/core/i18n"
	"terva.sh/terva/packages/provider"
)

// A step moves a sub-agent that failed to the next rung of its ladder, once,
// and resumes it on its session and its worktree (swarm_step_up,
// TKT-01M8K145A1). A new sub-agent on a stronger tier would pay to read the
// same files again.

// nextRung is the rung a sub-agent steps to. Strong has no next rung, and a
// sub-agent with no rung never steps.
var nextRung = map[string]string{
	TierCheap: "weak",
	"weak":    "medium",
	"medium":  "strong",
}

// Step reasons, as the recap prints them.
const (
	stepReasonFailed = "the turn failed"
	stepReasonSchema = "the report did not match its schema"
)

// StepPlan is what a step does for one sub-agent.
type StepPlan struct {
	// Change is the model change for Swarm.Remodel. It carries the mark.
	Change swarm.ModelChange
	// Refused is why the step cannot run, and empty when it can. A refused
	// step records Change.Step through Swarm.MarkStep and restarts nothing.
	Refused string
	// Prompt is the turn that the resumed sub-agent receives.
	Prompt string
}

// StepUpRoute is the host route and the ladder that a step resolves against.
type StepUpRoute struct {
	HostProvider string
	HostModel    string
	Tiers        SwarmTierMap
	// CheckRoute refuses a rung on another provider that cannot run. A nil
	// check refuses every such rung, as it does for a spawn.
	CheckRoute func(provider, model string) error
}

// PlanStepUp decides whether a sub-agent whose task-level turn just ended
// steps to the next rung. errMsg is the turn's error. It returns false when
// the sub-agent does not step. The caller checks that swarm_step_up is on.
//
// A sub-agent steps when its turn failed with an error that another model
// could fix, or when its report did not match its schema. It never steps
// twice, never without a rung, never past the host cap, and never on a rate
// limit, a usage limit, a credential failure or a stop.
func PlanStepUp(snap swarm.AgentSnapshot, errMsg string, r StepUpRoute) (StepPlan, bool) {
	if snap.Step != nil || snap.Backend != "" {
		return StepPlan{}, false
	}
	next, ok := nextRung[snap.Tier]
	if !ok {
		return StepPlan{}, false
	}
	// 🔑 The class decides before the reason. A stopped turn can end with no
	// error and a report that misses its schema, and a stop is never a step.
	switch snap.TurnErrorClass {
	case core.TurnErrorRateLimit, core.TurnErrorUsageLimit, core.TurnErrorCredential, swarm.TurnInterrupted:
		return StepPlan{}, false
	}
	var reason, detail string
	switch {
	case strings.TrimSpace(errMsg) != "":
		reason, detail = stepReasonFailed, errMsg
	case snap.DeliverableError != "":
		reason, detail = stepReasonSchema, snap.DeliverableError
	default:
		return StepPlan{}, false
	}

	route, routeErr := resolveSpawnRoute(swarmSpawnArgs{Tier: next}, r.HostProvider, r.HostModel, r.Tiers, "")
	if routeErr != "" {
		// A call with a tier alone gets no error today. A route that does not
		// resolve is no route to step to.
		return StepPlan{}, false
	}
	// The cap can hand back the model the sub-agent runs on. Then the step
	// changes the effort alone, and it must raise the effort. An effort the
	// spawn named can outrank the rung's, and a change to the rung's effort
	// then clears it.
	if route.Provider == snap.Provider && route.Model == snap.Model && effortRank(route.Reasoning) <= effortRank(snap.Reasoning) {
		return StepPlan{}, false
	}
	mark := &swarm.StepMark{
		From:   routeLabel(snap.Provider, snap.Model, snap.Reasoning),
		To:     routeLabel(route.Provider, route.Model, route.Reasoning),
		Reason: reason,
	}
	plan := StepPlan{Change: swarm.ModelChange{
		Model: route.Model, Provider: route.Provider, Reasoning: route.Reasoning,
		Tier: next, ResetReasoning: true, Step: mark,
	}}
	if route.Tier.Provider != "" {
		setting := "swarm_tiers." + r.HostProvider + "." + next
		var err error
		switch {
		case route.Tier.Model == "":
			err = errNoRungModel
		case r.CheckRoute == nil:
			err = errNoRouteCheck
		default:
			err = r.CheckRoute(route.Tier.Provider, route.Tier.Model)
		}
		if err != nil {
			plan.Refused = setting + " names " + route.Tier.Label() + ", and that route cannot run: " + err.Error()
			mark.Refused = plan.Refused
			return plan, true
		}
	}
	plan.Prompt = stepPrompt(reason, detail, mark.To)
	return plan, true
}

type stepError string

func (e stepError) Error() string { return string(e) }

const (
	errNoRouteCheck = stepError("this host cannot check a route on another provider")
	errNoRungModel  = stepError("it names no model, and the provider has no built-in model for the rung")
)

// routeLabel names a route the way a recap prints it.
func routeLabel(provider, model, reasoning string) string {
	label := strings.TrimSpace(provider + " " + model)
	if reasoning != "" {
		label += " (thinking: " + reasoning + ")"
	}
	return label
}

// StepPromptFailed and StepPromptSchema are the turns that a stepped sub-agent
// receives. The model reads them.
const (
	StepPromptFailed = "[swarm step-up] Your last turn failed with this error: %s\n\nThe swarm moved you to a stronger model, %s. Your session and your worktree did not change. Continue the task from the point where it stopped."
	StepPromptSchema = "[swarm step-up] Your report did not match its schema: %s\n\nThe swarm moved you to a stronger model, %s. Your session and your worktree did not change. Continue the task, and deliver a report that matches the schema."
)

func stepPrompt(reason, detail, to string) string {
	detail = truncateStepDetail(detail)
	if reason == stepReasonSchema {
		return i18n.P("swarm.step_up.schema", StepPromptSchema, detail, to)
	}
	return i18n.P("swarm.step_up.failed", StepPromptFailed, detail, to)
}

// truncateStepDetail keeps an error short enough for one turn.
func truncateStepDetail(s string) string {
	s = strings.TrimSpace(s)
	const max = 600
	if r := []rune(s); len(r) > max {
		return string(r[:max]) + "…"
	}
	return s
}

// effortRank orders a thinking effort on provider.ReasoningLevels.
//
// 🔑 An empty effort lets the child pick its model's default, and it ranks as
// medium. So a cheap rung at minimum steps to a weak rung that names no
// effort, and an explicit high does not step down to the default. A word the
// ladder does not know ranks as medium too.
func effortRank(level string) int {
	l := strings.TrimSpace(level)
	n := provider.NormalizeReasoning(l)
	if l != "" && n == "" {
		return 0 // "off", "none" and the other spellings of no thinking
	}
	if i := slices.Index(provider.ReasoningLevels, n); i >= 0 {
		return i
	}
	return slices.Index(provider.ReasoningLevels, "medium")
}
