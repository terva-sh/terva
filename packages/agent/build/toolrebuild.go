package build

import (
	"terva.sh/terva/packages/agent/extensions"
	"terva.sh/terva/packages/agent/hooks"
	"terva.sh/terva/packages/agent/tools"
	"terva.sh/terva/packages/agent/tools/tasks/tasktool"
	"terva.sh/terva/packages/core"
	"terva.sh/terva/packages/core/permission"
	"terva.sh/terva/packages/core/stall"
)

// LiveToolSet is the rebuild-survivor rule in one place.
//
// Re-resolving is how a host refreshes the model's tool set after something
// changed underneath it — an extension reload, a Workspace Trust flip. A
// rebuild passes the session's long-lived stores, host channels, and status
// hooks into build.Resolve via SessionToolDeps so built-in tools construct
// already bound, then re-merges extensions and MCP before publishing.
//
// The fixed-shape hosts (rpc, acp) call LiveToolSet.Rebuild rather than each
// keeping a copy. The workspace daemon passes the same SessionToolDeps into
// build.Resolve in rebuildTools and adds its own workspace-only tools and
// prompt-rebuilt notice; tool_rebuild_twin_test.go holds the two in step.
//
// Every field is optional; a nil one is simply nothing to carry.
type LiveToolSet struct {
	// Args is re-resolved to produce the fresh base registry. It carries the
	// approval mode and, through the trust store or a pin, the Workspace Trust
	// verdict the new tool set is gated on.
	//
	// It is read when Rebuild RUNS, not when the session is built, and that
	// distinction is load-bearing: a fresh Resolve re-mints every tool that
	// carries the session's identity — terva_status's provider/auth/base URL,
	// and read's SupportsVision, which is the resolved model's image
	// capability. A host whose model can move mid-session must therefore hand
	// this struct the CURRENT pair, not the one it launched with, or the
	// rebuild reverts the swap. Freezing the launch pair into a long-lived
	// LiveToolSet is how both fixed-shape hosts came to do exactly that; both
	// now assemble the struct inside their rebuild closure.
	Args Args

	// ReadOnly is retained for source compatibility.
	// Deprecated: rebuilds derive classification from the current tools.
	ReadOnly *core.ReadOnlySet
	// Gate is shared across generations; script bindings use it for approval.
	Gate *permission.ConfirmGate

	// Tasks is the session's task controller. Passed via SessionToolDeps.Tasks
	// so rebuilt task tools and ticket_claim construct bound to the live board.
	Tasks *tasktool.Controller

	// Memory is the session's durable-memory tool, holding the bound stores.
	// Passed via SessionToolDeps.Memory so rebuilt registries keep the same
	// stores the pane and injected block read.
	Memory *tools.MemoryTool

	// Files is the session's file-state tracker (what the model has seen of
	// each path). Passed via SessionToolDeps.Files so read/write/edit construct
	// bound to the session's existing tracker.
	Files *tools.FileState

	// Sandbox is the session's sandbox — the object /jail and /unjail mutate.
	// Passed via SessionToolDeps.Sandbox so every sandboxed tool constructs
	// against the live sandbox.
	Sandbox *tools.Sandbox

	// TicketCard is the session's per-turn ticket card. Passed via
	// SessionToolDeps.TicketCard so the rebuilt TicketCore adopts and binds it.
	TicketCard *tools.TicketCard

	// Ext and MCP are the two tool sources a fresh Resolve knows nothing about.
	// Their merge order is load-bearing, and toolSources holds it.
	Ext *extensions.Manager
	MCP *MCPToolAdapter

	// Hooks and Rungs are the non-gate rungs of the session's tool-call ladder,
	// carried into PublishTools so rebuilt script dispatchers stay on the exact
	// same gate ladder as model-issued calls.
	Hooks *hooks.Engine
	Rungs []Rung

	// Asker is the front-end question channel to carry onto a fresh registry.
	// Passed via SessionToolDeps.Asker so ask_user_question and ticket_init
	// construct bound on rebuild.
	Asker core.Asker

	// Escalator is the host's model-escalation channel to carry onto the
	// resolved session via SessionToolDeps.Escalator.
	Escalator stall.Escalator

	// OutsideData, when non-nil, marks reads of watcher/outside-event files on
	// ReadTool across rebuilds via SessionToolDeps.OutsideData.
	OutsideData func(path string) (source string, ok bool)

	// Status carries optional host-owned terva_status hooks.
	Status StatusToolHooks
}

// toolDeps builds the SessionToolDeps handed to build.Resolve on rebuild.
// It starts from any dependencies already carried on s.Args.ToolDeps and
// overlays every non-nil survivor field from s so rebuilds never drop a
// caller-supplied dependency such as OutsideData.
func (s LiveToolSet) toolDeps() *SessionToolDeps {
	var deps SessionToolDeps
	if s.Args.ToolDeps != nil {
		deps = *s.Args.ToolDeps
	}
	if s.Sandbox != nil {
		deps.Sandbox = s.Sandbox
	}
	if s.Tasks != nil {
		deps.Tasks = s.Tasks
	}
	if s.Memory != nil {
		deps.Memory = s.Memory
	}
	if s.Files != nil {
		deps.Files = s.Files
	}
	if s.TicketCard != nil {
		deps.TicketCard = s.TicketCard
	}
	if s.Asker != nil {
		deps.Asker = s.Asker
	}
	if s.Escalator != nil {
		deps.Escalator = s.Escalator
	}
	if s.OutsideData != nil {
		deps.OutsideData = s.OutsideData
	}
	if s.Status.Swarm != nil {
		deps.Status.Swarm = s.Status.Swarm
	}
	if s.Status.SwarmDefaultTier != nil {
		deps.Status.SwarmDefaultTier = s.Status.SwarmDefaultTier
	}
	if s.Status.Extensions != nil {
		deps.Status.Extensions = s.Status.Extensions
	}
	return &deps
}

// toolSources is the merge order of Rebuild's two tool sources. The merge is
// first-write-wins, so an extension's tool wins a name collision against an
// MCP server's.
//
// 🔑 A --team-socket run's bridge goes first. The run's policy allows the
// bridge's tool names (permissions.TeamBridgeTools), so an extension tool
// that took one of those names would skip the worker's gate as well.
func (s LiveToolSet) toolSources() []ExtensionToolSource {
	var out []ExtensionToolSource
	if s.MCP != nil && s.MCP.team {
		out = append(out, s.MCP)
	}
	if s.Ext != nil {
		out = append(out, &ExtToolAdapter{Mgr: s.Ext})
	}
	if s.MCP != nil && !s.MCP.team {
		out = append(out, s.MCP)
	}
	return out
}

// Rebuild re-resolves and swaps the result onto ag, reporting whether the
// model-facing surface actually changed (ag.SetTools' answer). A resolve that
// fails leaves the current tool set standing and reports false: a session that
// keeps the tools it has is strictly better than one that loses them to a
// transient config error.
func (s LiveToolSet) Rebuild(ag *core.Agent) bool {
	if ag == nil {
		return false
	}
	args := s.Args
	args.ToolDeps = s.toolDeps()
	r, err := Resolve(args, true)
	if err != nil {
		return false
	}
	for _, src := range s.toolSources() {
		r.MergeExtensionTools(src)
	}
	return r.PublishTools(ag, s.Hooks, s.Gate, s.Ext, s.Rungs...)
}
