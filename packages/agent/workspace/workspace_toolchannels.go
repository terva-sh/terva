package workspace

import (
	"terva.sh/terva/packages/agent/build"
	"terva.sh/terva/packages/core"
	"terva.sh/terva/packages/core/permission"
)

// Long-lived session stores, host channels, and status hooks that must survive
// every build.Resolve call.
//
// Most session state hangs off a long-lived object and survives a rebuild
// untouched: the confirmer lives on the gate, the extension host-tool
// dispatcher lives on the extension manager. Stores and channels that live on
// built-in tool instances (Sandbox, Tasks, Memory, Files, TicketCard, Asker,
// Escalator, OutsideData, Status.Swarm) flow into build.Resolve through
// wsSession.toolDeps so tools construct bound on both first build and every
// rebuild, rather than replaying a post-resolve re-binding chain.
//
// TestARebuildKeepsEveryToolChannel enforces generically that no function- or
// interface-valued field bound at session build vanishes after a rebuild.
//
// Startup passes toolDeps into build.Resolve, creates the agent, then binds
// the agent-side host dispatcher. Reloads pass the same toolDeps into
// build.Resolve and call PublishTools, which binds script dispatchers before
// publication. The manager's dispatcher survives.

// toolDeps assembles the caller-owned SessionToolDeps for build.Resolve on
// both initial session materialization and every subsequent tool rebuild.
func (s *wsSession) toolDeps() *build.SessionToolDeps {
	deps := &build.SessionToolDeps{
		Tasks:      s.tasks,
		Memory:     s.memory,
		Files:      s.files,
		TicketCard: s.ticketCard,
		Asker:      &webAsker{s: s},
		Escalator:  &sessionEscalator{s: s},
	}
	if s.ws != nil {
		deps.Sandbox = s.ws.sandbox
		deps.OutsideData = s.ws.outsideDataFile
		deps.Status.Swarm = s.ws.swarm
	}
	return deps
}

// bindAgentChannels re-points the channels that need the live agent, after its
// registry has been installed.
//
// gate is passed rather than read from s.gate because the session build binds
// this before it has finished assembling itself; a rebuild passes s.gate, which
// is the same gate — it outlives every rebuild by design.
func (s *wsSession) bindAgentChannels(ag *core.Agent, gate *permission.ConfirmGate) {
	build.WireHostToolDispatcher(ag, s.hookEng, gate, s.extMgr, s.rungs()...)
}
