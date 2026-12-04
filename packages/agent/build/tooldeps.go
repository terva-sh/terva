package build

import (
	"slices"

	"terva.sh/terva/packages/agent/config"
	"terva.sh/terva/packages/agent/swarm"
	"terva.sh/terva/packages/agent/tools"
	"terva.sh/terva/packages/agent/tools/tasks/tasktool"
	"terva.sh/terva/packages/core"
	"terva.sh/terva/packages/core/stall"
)

// StatusToolHooks carries optional host-owned bindings for terva_status on top
// of the cross-host defaults Resolve populates (provider, auth, build info,
// advisor, swarm posture, step-up, tier providers, and SwarmDefaultTier).
type StatusToolHooks struct {
	// Swarm, when set, lets terva_status report spend and active count for
	// sub-agents still in flight.
	Swarm *swarm.Swarm

	// SwarmDefaultTier overrides Resolve's default SwarmDefaultTier reader when
	// non-nil. Nil keeps SessionSwarmDefaultTier on base-workspace sessions.
	SwarmDefaultTier func() string

	// Extensions, when non-nil, supplies the loaded extension identities for
	// terva_status ahead of any later extension merge.
	Extensions func() []tools.ExtensionIdentity
}

// SessionToolDeps carries caller-owned long-lived stores, host channels, and
// status hooks into build.Resolve so tools construct bound on both first build
// and every rebuild — removing the post-resolve re-binding chain.
//
// Every field is optional. A nil field tells Resolve to mint a fresh default
// (Sandbox, Tasks, Memory, Files, TicketCard) or leave the channel unset
// (Asker, Escalator, OutsideData, Status.Swarm).
type SessionToolDeps struct {
	// Sandbox is the caller-owned filesystem sandbox (e.g. Workspace.sandbox
	// or a session's surviving sandbox across rebuilds). When non-nil, Resolve
	// binds every sandboxed tool to it directly instead of minting a fresh one.
	Sandbox *tools.Sandbox

	// Tasks is the session's long-lived task controller. When non-nil, Resolve
	// registers its tools (filtered by --tools) and binds ticket_claim and the
	// criterion checker directly to it.
	Tasks *tasktool.Controller

	// Memory is the session's durable memory tool holding its bound stores.
	Memory *tools.MemoryTool

	// Files is the session's shared read/write/edit file-state tracker.
	Files *tools.FileState

	// TicketCard is the session's per-turn ticket card. When non-nil, the
	// resolved TicketCore adopts and binds it at construction.
	TicketCard *tools.TicketCard

	// Asker is the front-end question channel bound onto ask_user_question,
	// ticket_init, and Resolved (for NewAgent).
	Asker core.Asker

	// Escalator is the host's stuck-loop model-escalation channel retained on
	// Resolved (for NewAgent).
	Escalator stall.Escalator

	// OutsideData, when non-nil, marks reads of watcher/outside-event files on
	// ReadTool at construction time.
	OutsideData func(path string) (source string, ok bool)

	// Status carries optional host-owned StatusTool hooks.
	Status StatusToolHooks
}

// toolDeps returns the caller-supplied SessionToolDeps, or a zero value when
// none were passed.
func (a Args) toolDeps() SessionToolDeps {
	if a.ToolDeps == nil {
		return SessionToolDeps{}
	}
	return *a.ToolDeps
}

// SessionSwarmDefaultTier returns the default swarm tier as terva_status
// reports it: the tier a swarm_spawn call with no explicit tier resolves now,
// and empty when none applies. Reads both config keys live on each call.
// delegate reports whether the session's prompt holds the delegate posture,
// which adds the cheap fallback.
//
// Empty while auto_swarm_enabled is off, because a session cannot spawn then
// and reporting a default tier would describe a route nothing takes.
func SessionSwarmDefaultTier(delegate bool) string {
	if !config.AutoSwarmEnabled() {
		return ""
	}
	return tools.SpawnDefaultTier(config.SwarmDefaultTier(), delegate)
}

// toolAllowed reports whether name passes the --tools allowlist. An empty
// allowlist allows every built-in tool. Shared by Stage 1 (BuildToolRegistry)
// and Stage 2 (Resolve) so --tools filters all built-in tools uniformly.
func toolAllowed(allowlist []string, name string) bool {
	if len(allowlist) == 0 {
		return true
	}
	return slices.Contains(allowlist, name)
}
