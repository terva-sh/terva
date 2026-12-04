package workspace

import (
	"terva.sh/terva/packages/agent/config"
	"terva.sh/terva/packages/agent/tools"
)

// stepSwarmEntry moves a tracked sub-agent to the next rung of its ladder when
// swarm_step_up is on and its turn calls for a step (tools.PlanStepUp). It
// reports true when the sub-agent resumed on the next rung, and the entry then
// stays open for the turn that the step sends. It reports false for every
// other case, and the caller finalizes the entry. A refused step still marks
// the sub-agent, so the next turn end does not try again.
func (s *wsSession) stepSwarmEntry(entry *swarmWatchEntry, errMsg string) bool {
	if s == nil || s.ws == nil || s.ws.swarm == nil {
		return false
	}
	route := s.swarmStepRoute.Load()
	if route == nil {
		return false
	}
	s.swarmWatchMu.Lock()
	a := entry.agent
	closed := entry.done || entry.stepping || s.swarmWatchStopped
	s.swarmWatchMu.Unlock()
	if closed || a == nil {
		return false
	}
	// 🔑 The effective config, and not the user file alone. The project
	// overlay leaves the key out, and a test holds that. A read of the user
	// file alone would pass that test whatever the overlay held.
	if !config.ResolveConfig(s.cwd, s.trusted.Load()).Config.SwarmStepUp {
		return false
	}
	plan, ok := tools.PlanStepUp(a.Snapshot(), errMsg, *route)
	if !ok {
		return false
	}
	if plan.Refused != "" {
		_ = s.ws.swarm.MarkStep(a.ID, *plan.Change.Step)
		return false
	}

	s.swarmWatchMu.Lock()
	if entry.done || s.swarmWatchStopped {
		s.swarmWatchMu.Unlock()
		return false
	}
	entry.stepping = true
	s.swarmWatchMu.Unlock()

	next, err := s.ws.swarm.Remodel(a.ID, plan.Change)
	if err != nil {
		// The swarm refused the change, for a sub-agent whose owner holds its
		// lease among others. Mark it, so it does not try again.
		mark := *plan.Change.Step
		mark.Refused = err.Error()
		_ = s.ws.swarm.MarkStep(a.ID, mark)
		s.swarmWatchMu.Lock()
		entry.stepping = false
		s.swarmWatchMu.Unlock()
		return false
	}

	s.swarmWatchMu.Lock()
	entry.agent = next
	entry.stepping = false
	s.swarmWatchMu.Unlock()
	s.waitSwarmEntry(entry, next)
	if err := s.ws.swarm.SendUserTurn(next.ID, plan.Prompt); err != nil {
		// The resumed sub-agent waits for a turn that cannot reach it, so
		// it stops, and the entry ends here, with the reason.
		s.finalizeSwarmEntry(entry, "swarm step-up: the turn did not reach the resumed sub-agent: "+err.Error())
		_ = s.ws.swarm.Stop(next.ID)
	}
	return true
}

// setSwarmStepRoute records the host route and the ladder that a step resolves
// against. The registry wiring sets it beside swarm_spawn, so a step resolves
// the next rung as a spawn would.
func (s *wsSession) setSwarmStepRoute(r tools.StepUpRoute) {
	s.swarmStepRoute.Store(&r)
}
