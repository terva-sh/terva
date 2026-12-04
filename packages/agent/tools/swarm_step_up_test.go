package tools

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"terva.sh/terva/packages/agent/swarm"
	"terva.sh/terva/packages/core"
)

// stepLadder is an anthropic ladder with an opus host. The host matches the
// strong rung, so the cap is strong, and no catalog price decides a case.
var stepLadder = SwarmTierMap{"anthropic": {
	TierCheap: {Model: "claude-haiku-5-5", Reasoning: "minimum"},
	"weak":    {Model: "claude-haiku-5-5"},
	"medium":  {Model: "claude-sonnet-5-5"},
	"strong":  {Model: "claude-opus-5-5"},
}}

func stepRoute(tiers SwarmTierMap, check func(string, string) error) StepUpRoute {
	return StepUpRoute{HostProvider: "anthropic", HostModel: "claude-opus-5-5", Tiers: tiers, CheckRoute: check}
}

// weakSnap is a sub-agent on the weak rung whose turn failed.
func weakSnap() swarm.AgentSnapshot {
	return swarm.AgentSnapshot{ID: "a1", Tier: "weak", Provider: "anthropic", Model: "claude-haiku-5-5"}
}

// A weak sub-agent whose turn failed with an error of no class steps to the
// medium model, and the turn it receives names the error.
func TestAFailedWeakSubAgentStepsToMedium(t *testing.T) {
	plan, ok := PlanStepUp(weakSnap(), "anthropic: http 400: the tool input did not parse", stepRoute(stepLadder, nil))
	if !ok || plan.Refused != "" {
		t.Fatalf("no step: ok=%v refused=%q", ok, plan.Refused)
	}
	c := plan.Change
	if c.Provider != "anthropic" || c.Model != "claude-sonnet-5-5" || c.Step == nil {
		t.Fatalf("change = %+v, want anthropic claude-sonnet-5-5 with a mark", c)
	}
	if c.Step.From != "anthropic claude-haiku-5-5" || c.Step.To != "anthropic claude-sonnet-5-5" || c.Step.Reason != stepReasonFailed {
		t.Errorf("mark = %+v", c.Step)
	}
	if !strings.Contains(plan.Prompt, "the tool input did not parse") || !strings.Contains(plan.Prompt, "claude-sonnet-5-5") {
		t.Errorf("the turn should name the error and the new model:\n%s", plan.Prompt)
	}
}

// A report that does not match its schema steps the sub-agent, and the turn
// names the schema error. A report that matches does not step.
func TestAReportThatMissesItsSchemaSteps(t *testing.T) {
	snap := weakSnap()
	snap.DeliverableError = "missing property \"verdict\""
	plan, ok := PlanStepUp(snap, "", stepRoute(stepLadder, nil))
	if !ok || plan.Change.Model != "claude-sonnet-5-5" || plan.Change.Step.Reason != stepReasonSchema {
		t.Fatalf("plan = %+v (ok %v), want a schema step to sonnet", plan, ok)
	}
	if !strings.Contains(plan.Prompt, `missing property "verdict"`) || !strings.Contains(plan.Prompt, "matches the schema") {
		t.Errorf("the turn should name the schema error:\n%s", plan.Prompt)
	}

	snap.DeliverableError = ""
	if _, ok := PlanStepUp(snap, "", stepRoute(stepLadder, nil)); ok {
		t.Error("a sub-agent whose report matched its schema stepped")
	}
}

// A rate limit, a usage limit, a credential failure and a stop say nothing
// about the model, so none of them steps.
func TestTheExcludedReasonsDoNotStep(t *testing.T) {
	for _, class := range []string{core.TurnErrorRateLimit, core.TurnErrorUsageLimit, core.TurnErrorCredential, swarm.TurnInterrupted} {
		snap := weakSnap()
		snap.TurnErrorClass = class
		if plan, ok := PlanStepUp(snap, "the turn failed", stepRoute(stepLadder, nil)); ok {
			t.Errorf("class %s stepped: %+v", class, plan)
		}
	}
	// A stopped turn can end with no error and a report that misses its
	// schema. It does not step either.
	snap := weakSnap()
	snap.TurnErrorClass, snap.DeliverableError = swarm.TurnInterrupted, `missing property "verdict"`
	if plan, ok := PlanStepUp(snap, "", stepRoute(stepLadder, nil)); ok {
		t.Errorf("a stopped turn with a schema miss stepped: %+v", plan)
	}
}

// A sub-agent never steps twice, and a refused step counts as the one step.
func TestASubAgentStepsOnce(t *testing.T) {
	for _, mark := range []swarm.StepMark{
		{From: "x", To: "y", Reason: stepReasonFailed},
		{From: "x", To: "y", Reason: stepReasonFailed, Refused: "no credential"},
	} {
		snap := weakSnap()
		snap.Model, snap.Tier = "claude-sonnet-5-5", "weak"
		snap.Step = &mark
		if _, ok := PlanStepUp(snap, "it failed again", stepRoute(stepLadder, nil)); ok {
			t.Errorf("a sub-agent with the mark %+v stepped again", mark)
		}
	}
}

// What never steps: no rung, a backend, the top rung, and a sub-agent at the
// host cap.
func TestWhatNeverSteps(t *testing.T) {
	sonnetHost := StepUpRoute{HostProvider: "anthropic", HostModel: "claude-sonnet-5-5", Tiers: stepLadder}
	for _, c := range []struct {
		name  string
		snap  swarm.AgentSnapshot
		route StepUpRoute
	}{
		{"no rung (a pinned model, the host tier, or no tier and no default)", swarm.AgentSnapshot{Provider: "anthropic", Model: "claude-haiku-5-5"}, stepRoute(stepLadder, nil)},
		{"a backend", swarm.AgentSnapshot{Tier: "weak", Backend: "claude", Provider: "anthropic", Model: "claude-haiku-5-5"}, stepRoute(stepLadder, nil)},
		{"the strong rung", swarm.AgentSnapshot{Tier: "strong", Provider: "anthropic", Model: "claude-opus-5-5"}, stepRoute(stepLadder, nil)},
		{"at the host cap", swarm.AgentSnapshot{Tier: "medium", Provider: "anthropic", Model: "claude-sonnet-5-5"}, sonnetHost},
	} {
		if plan, ok := PlanStepUp(c.snap, "it failed", c.route); ok {
			t.Errorf("%s: stepped to %+v", c.name, plan.Change)
		}
	}
}

// At the host cap the next rung can run the sub-agent's own model. Then a
// step that does not raise the effort is no step. A spawn that named high on
// a sonnet host, where the strong rung caps back to sonnet with no effort,
// keeps high and does not step. A step that raises the effort still runs.
func TestAStepAtTheCapMustRaiseTheEffort(t *testing.T) {
	sonnetHost := StepUpRoute{HostProvider: "anthropic", HostModel: "claude-sonnet-5-5", Tiers: stepLadder}
	for _, effort := range []string{"high", "medium", "max"} {
		snap := swarm.AgentSnapshot{Tier: "medium", Provider: "anthropic", Model: "claude-sonnet-5-5", Reasoning: effort}
		if plan, ok := PlanStepUp(snap, "it failed", sonnetHost); ok {
			t.Errorf("effort %s at the cap stepped to %+v", effort, plan.Change)
		}
	}
	raises := SwarmTierMap{"anthropic": {
		"medium": {Model: "claude-sonnet-5-5", Reasoning: "low"},
		"strong": {Model: "claude-sonnet-5-5", Reasoning: "high"},
	}}
	snap := swarm.AgentSnapshot{Tier: "medium", Provider: "anthropic", Model: "claude-sonnet-5-5", Reasoning: "low"}
	plan, ok := PlanStepUp(snap, "it failed", StepUpRoute{HostProvider: "anthropic", HostModel: "claude-sonnet-5-5", Tiers: raises})
	if !ok || plan.Change.Reasoning != "high" {
		t.Errorf("low to high on one model did not step: ok=%v %+v", ok, plan.Change)
	}
}

// The effort order: off spellings at the bottom, the empty effort and an
// unknown word at medium, and max above maximum.
func TestEffortRank(t *testing.T) {
	order := []string{"none", "minimum", "low", "", "high", "maximum", "max"}
	for i := 1; i < len(order); i++ {
		lo, hi := effortRank(order[i-1]), effortRank(order[i])
		if order[i] == "" {
			if hi != effortRank("medium") {
				t.Errorf("the empty effort ranks %d, want medium", hi)
			}
		}
		if lo >= hi {
			t.Errorf("%q (%d) should rank below %q (%d)", order[i-1], lo, order[i], hi)
		}
	}
	if effortRank("off") != 0 || effortRank("bogus") != effortRank("medium") {
		t.Errorf("off %d, bogus %d", effortRank("off"), effortRank("bogus"))
	}
}

// A cheap sub-agent steps to the weak rung. Here both rungs run one model, so
// the step changes the effort alone, and the change clears the effort of the
// cheap rung.
func TestACheapSubAgentStepsToWeak(t *testing.T) {
	snap := swarm.AgentSnapshot{Tier: TierCheap, Provider: "anthropic", Model: "claude-haiku-5-5", Reasoning: "minimum"}
	plan, ok := PlanStepUp(snap, "it failed", stepRoute(stepLadder, nil))
	if !ok {
		t.Fatal("a cheap sub-agent did not step")
	}
	if c := plan.Change; c.Model != "claude-haiku-5-5" || c.Reasoning != "" || !c.ResetReasoning {
		t.Errorf("change = %+v, want haiku with the effort cleared", c)
	}
}

// A next rung on another provider resumes the sub-agent on that provider and
// that model, after the route check passes.
func TestAStepToARungOnAnotherProviderTakesItsProvider(t *testing.T) {
	tiers := SwarmTierMap{"anthropic": {
		"weak":   {Model: "claude-haiku-5-5"},
		"medium": {Provider: "deepseek", Model: "deepseek-v4-pro"},
		"strong": {Model: "claude-opus-5-5"},
	}}
	var checked string
	check := func(p, m string) error { checked = p + "/" + m; return nil }
	plan, ok := PlanStepUp(weakSnap(), "it failed", stepRoute(tiers, check))
	if !ok || plan.Refused != "" {
		t.Fatalf("no step: %+v", plan)
	}
	if plan.Change.Provider != "deepseek" || plan.Change.Model != "deepseek-v4-pro" {
		t.Errorf("change = %+v, want deepseek deepseek-v4-pro", plan.Change)
	}
	if checked != "deepseek/deepseek-v4-pro" {
		t.Errorf("route check = %q, want deepseek/deepseek-v4-pro", checked)
	}
}

// A next rung that cannot run refuses the step. The mark names the rung and
// the reason, and no change runs. A host with no route check refuses too.
func TestAStepToARungThatCannotRunIsRefused(t *testing.T) {
	tiers := SwarmTierMap{"anthropic": {
		"weak":   {Model: "claude-haiku-5-5"},
		"medium": {Provider: "nocred", Model: "nocred-model"},
	}}
	noCred := func(p, _ string) error { return errors.New(`no credential for provider "` + p + `"`) }
	for _, check := range []func(string, string) error{noCred, nil} {
		plan, ok := PlanStepUp(weakSnap(), "it failed", stepRoute(tiers, check))
		if !ok || plan.Refused == "" {
			t.Fatalf("the step was not refused: %+v", plan)
		}
		for _, want := range []string{"swarm_tiers.anthropic.medium", "nocred"} {
			if !strings.Contains(plan.Refused, want) || !strings.Contains(plan.Change.Step.Refused, want) {
				t.Errorf("the refusal should name %q: %q", want, plan.Refused)
			}
		}
		if plan.Prompt != "" {
			t.Errorf("a refused step has a turn: %q", plan.Prompt)
		}
	}
}

// The spawn records the rung that a step climbs from: the tier it named, or
// the default that applied. A spawn on the host model or a named model records
// none, so it never steps.
func TestTheSpawnRecordsTheRungAStepClimbsFrom(t *testing.T) {
	for _, c := range []struct {
		name, args, def, want string
	}{
		{"a named tier", `{"task":"x","tier":"weak"}`, "", "weak"},
		{"the default tier", `{"task":"x"}`, "cheap", "cheap"},
		{"no tier and no default", `{"task":"x"}`, "", ""},
		{"the host tier", `{"task":"x","tier":"host"}`, "cheap", ""},
		{"a named model", `{"task":"x","tier":"weak","provider":"anthropic","model":"claude-haiku-5-5"}`, "", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			tool, sw := providerTierTool(t, nil)
			tool.HostProvider, tool.HostModel, tool.Tiers = "anthropic", "claude-opus-5-5", stepLadder
			def := c.def
			tool.DefaultTier = func() string { return def }
			res, err := tool.Execute(context.Background(), json.RawMessage(c.args), nil)
			if err != nil || res.IsError {
				t.Fatalf("Execute: err=%v result=%s", err, resultText(res))
			}
			agents := sw.List()
			if len(agents) != 1 {
				t.Fatalf("%d agents, want 1", len(agents))
			}
			if agents[0].Tier != c.want {
				t.Fatalf("rung = %q, want %q", agents[0].Tier, c.want)
			}
		})
	}
}

// A next rung that names another provider and no model is refused, and the
// check never sees an empty model.
func TestAStepToARungWithNoModelIsRefused(t *testing.T) {
	tiers := SwarmTierMap{"anthropic": {
		"weak":   {Model: "claude-haiku-5-5"},
		"medium": {Provider: "nofamily"},
	}}
	called := false
	plan, ok := PlanStepUp(weakSnap(), "it failed", stepRoute(tiers, func(string, string) error { called = true; return nil }))
	if !ok || !strings.Contains(plan.Refused, "swarm_tiers.anthropic.medium") || !strings.Contains(plan.Refused, "no model") {
		t.Fatalf("plan = %+v, want a refusal of the rung with no model", plan)
	}
	if called {
		t.Error("the route check ran on an empty model")
	}
}
