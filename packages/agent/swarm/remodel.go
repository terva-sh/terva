package swarm

import (
	"errors"
	"fmt"
	"strings"
	"time"
)

// ModelChange is the model Remodel moves an agent to.
type ModelChange struct {
	// Model is the new model id. It is required.
	Model string
	// Provider is the new provider. Empty keeps the agent's provider, which
	// suits a move between models of one provider.
	Provider string
	// Reasoning is the new thinking effort. Empty keeps the agent's effort,
	// because the effort is independent of the model.
	Reasoning string
	// Tier is the agent's new rung, and empty keeps its rung. A step sets it,
	// so the record names the rung the agent runs on.
	Tier string
	// ResetReasoning makes an empty Reasoning clear the agent's effort, so
	// the child resolves its own. A step to a rung that names no effort uses
	// it, or the effort of the rung below would stay.
	ResetReasoning bool
	// Step, when set, marks the change as the agent's one step to the next
	// rung (swarm_step_up). Remodel refuses a step for an agent that has
	// already stepped.
	Step *StepMark
}

func (c ModelChange) applyTo(m *agentMeta) {
	m.Model = c.Model
	if c.Provider != "" {
		m.Provider = c.Provider
	}
	if c.Reasoning != "" || c.ResetReasoning {
		m.Reasoning = c.Reasoning
	}
	if c.Tier != "" {
		m.Tier = c.Tier
	}
	if c.Step != nil {
		m.Step = cloneStep(c.Step)
	}
}

// ErrAlreadyStepped refuses a second step for an agent. A step is one step,
// because a loop of steps with no bound multiplies the spend.
var ErrAlreadyStepped = errors.New("it has already stepped once")

// ErrOwnerSetsModel refuses a model change on an agent whose lease its
// spawn's caller keeps. That caller decides the agent's model. Today the only
// such caller is a talkoot, whose roster holds each member's model and
// restarts the worker when it changes there.
var ErrOwnerSetsModel = errors.New("the owner of its lease sets its model; for a talkoot member, change the model in the roster")

// remodelStopMargin is how long past cfg.StopGrace Remodel waits for the
// stopped runner to return. Stop cancels the runner when the grace runs out,
// so only a runner that ignores cancellation uses the margin.
const remodelStopMargin = 2 * time.Second

// Remodel moves agent id to another model through a restart. It stops a
// running agent gracefully, writes the new model into the meta record, and
// resumes the agent on its session, worktree and inbox. The resumed agent
// waits for its next user turn. The interrupted turn is not sent again.
//
// The typical use is an agent whose model hit a rate limit.
//
// 🔑 A running agent's worktree lease moves to the resumed agent. A plain
// Stop releases the lease, and the release reclaims a clean worktree, so the
// resumed agent would start in a directory that no longer exists.
//
// Remodel blocks until the stopped runner returns, up to cfg.StopGrace plus
// a short margin.
func (f *Swarm) Remodel(id string, change ModelChange) (*Agent, error) {
	change.Model = strings.TrimSpace(change.Model)
	change.Provider = strings.TrimSpace(change.Provider)
	change.Reasoning = strings.TrimSpace(change.Reasoning)
	if change.Model == "" {
		return nil, errors.New("swarm: a model change needs a model")
	}
	existing := f.Get(id)
	if existing == nil {
		return nil, fmt.Errorf("swarm: no such agent %q", id)
	}
	if existing.OwnerLease {
		return nil, fmt.Errorf("swarm: agent %s: %w", existing.ID, ErrOwnerSetsModel)
	}
	if change.Step != nil && existing.Step() != nil {
		return nil, fmt.Errorf("swarm: agent %s: %w", existing.ID, ErrAlreadyStepped)
	}

	existing.mu.Lock()
	running := existing.status == StatusRunning || existing.status == StatusPending
	var release func()
	if running {
		// Taken before Stop, so neither the runner's end nor Stop's
		// backstop releases the lease.
		release = existing.releaseWorktree
		existing.releaseWorktree = nil
	}
	done := existing.done
	hooks := Hooks{OnTurnEnd: existing.OnTurnEnd, OnEvent: existing.OnEvent}
	existing.mu.Unlock()

	// giveBack hands the lease back to the old agent and releases it there,
	// which is what a plain Stop would have done.
	giveBack := func() {
		existing.mu.Lock()
		existing.releaseWorktree = release
		existing.mu.Unlock()
		existing.finish()
	}

	if running {
		if err := f.Stop(existing.ID); err != nil {
			giveBack()
			return nil, err
		}
		wait := f.cfg.StopGrace + remodelStopMargin
		select {
		case <-done:
		case <-time.After(wait):
			giveBack()
			return nil, fmt.Errorf("swarm: agent %s did not stop within %s; it is stopped, and its model is unchanged", existing.ID, wait)
		}
	}

	a, err := f.resume(existing.ID, "", hooks, &change, release)
	if err != nil {
		if running {
			giveBack()
		}
		return nil, err
	}
	return a, nil
}
