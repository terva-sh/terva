package swarm

import "fmt"

// StepMark records the one step of a sub-agent to the next rung of its ladder
// (swarm_step_up, TKT-01M8K145A1). The swarm keeps it on the meta record, so a
// sub-agent steps at most once, across a restart of the daemon too.
type StepMark struct {
	// From and To name the routes before and after the step, as a recap
	// prints them. To names the rung the step asked for, also when the step
	// was refused.
	From string `json:"from"`
	To   string `json:"to"`
	// Reason says why the sub-agent stepped: a failed turn, or a report that
	// did not match its schema.
	Reason string `json:"reason"`
	// Refused is why the step did not run, and empty when it ran. A refused
	// step still counts as the one step.
	Refused string `json:"refused,omitempty"`
}

func cloneStep(m *StepMark) *StepMark {
	if m == nil {
		return nil
	}
	c := *m
	return &c
}

// Step returns the agent's step mark, and nil when it has not stepped.
func (a *Agent) Step() *StepMark {
	a.mu.Lock()
	defer a.mu.Unlock()
	return cloneStep(a.step)
}

// MarkStep records a step that did not run. The agent keeps its model and its
// status, and the mark stops a second attempt. A step that runs records its
// mark through Remodel instead (ModelChange.Step).
func (f *Swarm) MarkStep(id string, mark StepMark) error {
	a := f.Get(id)
	if a == nil {
		return fmt.Errorf("swarm: no such agent %q", id)
	}
	a.mu.Lock()
	if a.step != nil {
		a.mu.Unlock()
		return fmt.Errorf("swarm: agent %s has already stepped", a.ID)
	}
	a.step = cloneStep(&mark)
	a.mu.Unlock()
	return writeAgentMeta(f.agentStateDir(a.ID), a)
}

// TurnInterrupted is the turn error class of a task-level turn that was asked
// to stop. The child's own classes are in core (core.TurnErrorClass).
const TurnInterrupted = "interrupted"
