package build

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"terva.sh/terva/packages/agent/config"
	"terva.sh/terva/packages/agent/extdriver"
	"terva.sh/terva/packages/agent/extensions"
	"terva.sh/terva/packages/agent/extproto"
	"terva.sh/terva/packages/agent/exttool"
	"terva.sh/terva/packages/agent/hooks"
	"terva.sh/terva/packages/agent/mcp"
	"terva.sh/terva/packages/agent/mcpbridge"
	"terva.sh/terva/packages/agent/permissions"
	"terva.sh/terva/packages/agent/swarm"
	"terva.sh/terva/packages/agent/tools"
	"terva.sh/terva/packages/core"
	"terva.sh/terva/packages/core/permission"
	"terva.sh/terva/packages/privfs"
	"terva.sh/terva/packages/provider"
	"terva.sh/terva/packages/session"
)

// Agent wiring: the adapters, hook engine, MCP setup and event fan-out that
// turn a Resolved into a running core.Agent. These lived in cli.go only
// because, until Workspace arrived, cli.go was the one thing that built an
// agent. They are construction, not command-line handling.

// ExtToolAdapter bridges *extensions.Manager to the
// ExtensionToolSource interface declared in go (kept narrow to
// avoid a build->extensions import cycle). One adapter instance per
// run; used at every Resolve point so re-built agents pick up the
// same set of extension tools.
type ExtToolAdapter struct {
	Mgr *extensions.Manager
}

// StaticContext exposes the extensions' aggregated static context
// contribution to MergeExtensionTools (optional ExtensionToolSource
// extension), which folds it into the cached system-prompt addendum.
func (a *ExtToolAdapter) StaticContext() string {
	return a.Mgr.StaticContext()
}

// Identities exposes the loaded extensions' names and versions to
// MergeExtensionTools (a second optional ExtensionToolSource extension), which
// hands them to terva_status. MCP sources do not implement it — an MCP server
// declares no version terva can vouch for — so they are simply absent from the
// report rather than listed as unknown.
//
// An extension that failed to load is skipped: it contributes no tools, so
// naming it in "what am I running" would describe a surface the agent does not
// have. `terva ext doctor` is where a failure is meant to surface, with the
// reason attached.
func (a *ExtToolAdapter) Identities() []tools.ExtensionIdentity {
	diags := a.Mgr.Diagnostics()
	out := make([]tools.ExtensionIdentity, 0, len(diags))
	for _, d := range diags {
		if d.FailedReason != "" {
			continue
		}
		out = append(out, tools.ExtensionIdentity{Name: d.Name, Version: d.Version})
	}
	return out
}

func (a *ExtToolAdapter) Tools() []ExtensionToolInfo {
	infos := a.Mgr.Tools()
	out := make([]ExtensionToolInfo, 0, len(infos))
	for _, t := range infos {
		// This is the single model-facing feed into MergeToolsForMode, so
		// skipping a withdrawn tool here drops it from the registry AND the
		// system-prompt tool list (set_withdrawn_tools, protocol 4). The
		// /extensions dialog reads the driver's unfiltered Tools() directly,
		// so its registered count is unaffected.
		if t.Withdrawn {
			continue
		}
		out = append(out, ExtensionToolInfo{
			tool: exttool.New(t, exttool.Info{
				Extension: t.Extension, Name: t.Name, Description: t.Description,
				Schema: t.Schema, Essential: t.Essential,
			}),
			Extension:   t.Extension,
			Name:        t.Name,
			Description: t.Description,
			Schema:      t.Schema,
			ReadOnly:    t.ReadOnly,
			Authority:   t.Authority,
			Essential:   t.Essential,
		})
	}
	return out
}

func (a *ExtToolAdapter) NewExtensionTool(info ExtensionToolInfo) core.Tool {
	return info.tool
}

// MCPToolAdapter bridges *mcp.Manager to the same ExtensionToolSource
// seam extension tools ride (the roadmap's "MCP adapter behind
// ExtensionToolSource" bet). MCP tools therefore inherit every
// downstream behavior for free: registry merge, system-prompt
// re-render, the confirm-gate ladder, and plan mode's
// side-effect rules (a readOnlyHint-annotated tool on a stdio server that is
// not a marked relay is admitted, the rest excluded; see mcpToolAuthority).
type MCPToolAdapter struct {
	Mgr *mcp.Manager

	// allowed is the run's --mcp allowlist (nil = no allowlist). Kept on
	// the adapter so the /mcp dialog's LIVE enable path is gated by the
	// same rule as startup — a run scoped with --mcp cannot have an
	// excluded server resurrected mid-session.
	allowed map[string]bool

	// team marks a --team-socket run, whose bridge tools plan mode keeps.
	team bool

	// Per-server stderr log handles are tracked here (not in a SetupMCP
	// closure) so a server started LIVE via the /mcp dialog — long after
	// SetupMCP returned — gets its log handle closed by the same stop func.
	// An MCP server's log left open blocks temp-dir cleanup on Windows.
	logMu    sync.Mutex
	logFiles []*os.File
}

// StderrFor opens (append) and tracks the per-server log sink. Safe for
// the several goroutines StartAll spawns, and reused by live StartOne.
func (a *MCPToolAdapter) StderrFor(server string) io.Writer {
	if mkErr := privfs.MkdirAll(config.LogsPath()); mkErr != nil {
		return nil
	}
	f, ferr := privfs.OpenFile(filepath.Join(config.LogsPath(), "mcp-"+server+".log"), os.O_APPEND|os.O_CREATE|os.O_WRONLY)
	if ferr != nil {
		return nil
	}
	a.logMu.Lock()
	a.logFiles = append(a.logFiles, f)
	a.logMu.Unlock()
	return f
}

func (a *MCPToolAdapter) closeLogs() {
	a.logMu.Lock()
	for _, f := range a.logFiles {
		_ = f.Close()
	}
	a.logFiles = nil
	a.logMu.Unlock()
}

func (a *MCPToolAdapter) Tools() []ExtensionToolInfo {
	infos := a.Mgr.Tools()
	out := make([]ExtensionToolInfo, len(infos))
	for i, t := range infos {
		out[i] = ExtensionToolInfo{
			tool:        a.Mgr.NewTool(t),
			Extension:   "mcp:" + t.Server,
			Name:        t.Name,
			Description: t.Description,
			Schema:      t.Schema,
			ReadOnly:    t.ReadOnly,
			Authority:   mcpToolAuthority(t),
			PlanKeep:    a.team && t.Server == mcpbridge.TeamServerName,
		}
	}
	return out
}

// mcpToolAuthority is the authority an MCP tool carries, since MCP has no
// field to declare one. A read-only tool on a remote server reads nothing
// here, but every call sends the model's arguments to that server, so it is
// network-read (decision 0005). A stdio server's read-only tool stays a local
// read: installing the server was already consent to run it. A stdio server
// that marks itself as a relay, as terva-mcp-bridge does, sends each call on
// to a remote server, so its read-only tools are network-read too
// (mcp.ToolInfo.Remote). Every other tool leaves the authority empty and is
// side-effecting by its ReadOnly bool.
func mcpToolAuthority(t mcp.ToolInfo) string {
	if t.ReadOnly && t.Remote() {
		return string(permission.AuthNetworkRead)
	}
	return ""
}

func (a *MCPToolAdapter) NewExtensionTool(info ExtensionToolInfo) core.Tool {
	return info.tool
}

// SetupMCP starts the user-configured MCP servers — plus a TRUSTED project's
// servers (merged, user wins on a name collision) — and merges their tools into
// the resolved registry. Returns a stop func (never nil). Startup problems are
// stderr notes, never fatal — one broken server must not take the session down.
// Server stderr goes to $TERVA_HOME/logs/mcp-<name>.log, like extensions.
//
// r.Trusted is the Workspace Trust verdict: when false the project's MCP
// servers are NEVER started (only the user's), so a cloned repo cannot spawn
// subprocesses until the user trusts it (Phase 6).
//
// A run with --team-socket starts the Talkoot bridge alone (Args.TeamSocket).
func SetupMCP(ctx context.Context, args Args, r *Resolved) (*MCPToolAdapter, func()) {
	mcpCfg, allowed, ok := mcpServersFor(args, r)
	if !ok {
		return nil, func() {}
	}
	// Build a Manager even when nothing is configured or everything is
	// disabled: the /mcp dialog can live-enable a server later via
	// StartOne, and an empty Manager is a valid no-op (no subprocesses).
	// Only --no-mcp (handled above) skips the Manager entirely.
	adapter := &MCPToolAdapter{allowed: allowed, team: args.TeamSocket != ""}
	mgr := mcp.StartAll(ctx, mcpCfg, args.CWD, adapter.StderrFor)
	adapter.Mgr = mgr
	for _, w := range mgr.Warnings() {
		fmt.Fprintln(os.Stderr, "note:", w)
	}
	r.MergeExtensionTools(adapter)
	// StopAll first so the stderr pumps have finished writing, then release
	// the log handles (including any opened by a live StartOne).
	stop := func() {
		mgr.StopAll()
		adapter.closeLogs()
	}
	return adapter, stop
}

// mcpServersFor chooses the servers SetupMCP starts and the run's --mcp
// allowlist (nil for none). ok is false when the run starts no Manager.
func mcpServersFor(args Args, r *Resolved) (cfg *mcp.Config, allowed map[string]bool, ok bool) {
	if args.TeamSocket != "" {
		// The bridge is the run's one server, and the allowlist keeps the /mcp
		// dialog's live enable from adding another beside it.
		cfg, err := teamMCPConfig(args.TeamSocket)
		if err != nil {
			fmt.Fprintln(os.Stderr, "talkoot bridge:", err)
			return nil, nil, false
		}
		return cfg, map[string]bool{mcpbridge.TeamServerName: true}, true
	}
	if args.NoMCP {
		return nil, nil, false
	}
	user, err := config.LoadConfig()
	if err != nil {
		return nil, nil, false
	}
	mcpCfg := config.MergeMCPConfigs(user.MCP, config.TrustedProjectMCP(args.CWD, r.Trusted))
	// Drop servers the user or (restrict-only) project has disabled before
	// they ever spawn. This is the same list the /mcp dialog writes.
	if mcpCfg != nil {
		disabled := config.ResolvedDisableMCP(args.CWD, r.Trusted)
		for name := range mcpCfg.Servers {
			if disabled[name] {
				delete(mcpCfg.Servers, name)
			}
		}
	}
	// The --mcp allowlist narrows further (restrict-only, like the
	// --extensions sibling): when set, only the named servers survive to
	// spawn. The same set rides the adapter so the /mcp dialog's live
	// enable path can't resurrect a server this run excluded.
	applyMCPAllowlist(mcpCfg, args.WithMCP)
	return mcpCfg, mcpAllowSet(args.WithMCP), true
}

// tervaExecutable locates this binary, which serves the Talkoot bridge. A test
// points it at a built terva, since os.Executable is the test binary there.
var tervaExecutable = os.Executable

// teamMCPConfig is the one server a --team-socket run starts: this binary's
// mcp-talkoot-bridge, relaying to socket.
func teamMCPConfig(socket string) (*mcp.Config, error) {
	exe, err := tervaExecutable()
	if err != nil {
		return nil, fmt.Errorf("locate terva: %w", err)
	}
	return &mcp.Config{Servers: map[string]mcp.ServerConfig{
		mcpbridge.TeamServerName: {Command: exe, Args: []string{"mcp-talkoot-bridge", "--socket", socket}, TimeoutMS: mcpbridge.TeamCallTimeoutMS},
	}}, nil
}

// TeamBridgeReady reports whether a --team-socket run's bridge started and
// listed every seat tool. A member without them cannot answer its team, so
// the caller refuses to run rather than let it work unheard, as the worker
// runner stops a claude member whose bridge did not load.
func (a *MCPToolAdapter) TeamBridgeReady() error {
	if a == nil || a.Mgr == nil {
		return errors.New("the Talkoot bridge did not start")
	}
	have := map[string]bool{}
	for _, t := range a.Mgr.Tools() {
		if t.Server == mcpbridge.TeamServerName {
			have[t.Name] = true
		}
	}
	for _, name := range permissions.TeamBridgeTools() {
		if !have[name] {
			return fmt.Errorf("the Talkoot bridge did not list %s (%s)", name, strings.Join(a.Mgr.Warnings(), "; "))
		}
	}
	return nil
}

// AllowsThisRun reports whether the --mcp allowlist admits the named
// server (vacuously true without an allowlist). Consulted by the /mcp
// dialog's live-enable path so a scoped run stays scoped.
func (a *MCPToolAdapter) AllowsThisRun(name string) bool {
	return a.allowed == nil || a.allowed[name]
}

// ResumeWindow is the in-memory transcript a resume trim produced, plus what a
// caller needs to map its indices back onto the on-disk transcript.
//
// It exists because the caller used to RECONSTRUCT that mapping by subtracting
// lengths — workspace.go did base := len(full) - len(trimmed) — which silently
// assumes every message this function removes comes off the FRONT. That is not
// true, and the untrimmed early return is the clearest case: it still runs
// RepairOrphanedToolResults, which deletes any message whose content is entirely
// orphaned tool_result blocks, from anywhere in the slice.
//
// The path is real. A user deletes an assistant message carrying a tool_use;
// core's loader stubs missing tool_RESULTS but never drops orphans, so the
// orphaned result survives on disk; the next resume of that session — under a
// hundred messages, never trimmed — has one row quietly removed from the middle.
// The old subtraction returned base=1, and from then on every delete and edit
// persisted its amend one index too far, rewriting a message the user never
// touched on the next reload. That is exactly the corruption the revise-base
// machinery was added to prevent, re-opened from the other side.
type ResumeWindow struct {
	// Messages is the trimmed, repaired transcript to hydrate the agent with.
	Messages []provider.Message
	// Base is how many leading on-disk messages the window skips: in-memory
	// index i is on-disk index i+Base. 0 when nothing was dropped from the
	// front.
	Base int
	// Head is true when Messages[0] is the prepended compaction summary. That
	// row maps to on-disk index 0 rather than to Base, and is not revisable.
	Head bool
	// Inexact reports that the Base offset does NOT describe the mapping.
	//
	// It is set when the orphan repair removed a message from INSIDE the
	// window, because no single offset can express that — an index below the
	// removal maps one way and an index above it another. A caller that cannot
	// map indices must REFUSE to persist an amend rather than persist it at a
	// guess: a refused edit is visible, and a misplaced one silently rewrites a
	// message the user never touched.
	//
	// Stated negatively so the ZERO ResumeWindow — an untrimmed transcript,
	// Base 0, no head — is the identity mapping and is exact, which is what a
	// caller that never trimmed should get without having to say so.
	Inexact bool
}

func TrimMessagesForResume(msgs []provider.Message, keepTail int) ResumeWindow {
	if keepTail <= 0 || len(msgs) <= keepTail {
		repaired := provider.RepairOrphanedToolResults(msgs)
		// No leading drop on this path, so any length change came from the
		// middle and the offset model does not hold.
		return ResumeWindow{Messages: repaired, Inexact: len(repaired) != len(msgs)}
	}
	var out []provider.Message
	start := len(msgs) - keepTail
	// Preserve the synthetic compaction summary when present so an
	// already-compacted session stays compacted after resume.
	head := len(msgs) > 0 && msgs[0].Meta["compaction"] == "true" && start > 1
	if head {
		out = append(out, msgs[0])
	}
	// Avoid hydrating a tail that starts with orphan tool_result rows;
	// provider APIs require those to be paired with an earlier tool_use.
	for start < len(msgs) && msgs[start].Role == provider.RoleTool {
		start++
	}
	out = append(out, msgs[start:]...)
	// Base is the leading count this function ACTUALLY skipped, not a length
	// delta: the compaction head is carried over from index 0 and is not part of
	// the offset, which is what Head marks.
	before := len(out)
	repaired := provider.RepairOrphanedToolResults(out)
	return ResumeWindow{
		Messages: repaired,
		Base:     start,
		Head:     head,
		Inexact:  len(repaired) != before,
	}
}

// FanoutAgentEvent translates a core.AgentEvent into the wire-format
// EventFromHost and pushes it through the extension manager. Only
// the events that have a clear extension-facing meaning are
// forwarded; internal-only ones (text_delta, tool_progress) are
// dropped to keep the per-extension stream sane.
func FanoutAgentEvent(mgr *extensions.Manager, ev core.AgentEvent) {
	if mgr == nil {
		return
	}
	switch e := ev.(type) {
	case core.EvTurnStart:
		mgr.EmitEvent(extproto.EventFromHost{Event: extproto.EventTurnStart, Step: e.Step})
	case core.EvToolCall:
		mgr.EmitEvent(extproto.EventFromHost{
			Event: extproto.EventToolCall, ToolID: e.ID, ToolName: e.Name, ToolArgs: e.Args,
		})
	case core.EvUserMessage:
		// Surface genuine user prompts (initial and queued) so an
		// extension can observe what the human asked — the symmetric
		// counterpart to assistant_message. The synthetic at-close gate
		// nudge is suppressed: it's a host re-prompt, not the user's
		// words, and a memory/index extension must not record it as such.
		if e.Synthetic {
			return
		}
		var text string
		for _, c := range e.Message.Content {
			if tb, ok := c.(provider.TextBlock); ok {
				text += tb.Text
			}
		}
		mgr.EmitEvent(extproto.EventFromHost{Event: extproto.EventUserMessage, Text: text})
	case core.EvAssistantMessage:
		// Concat the visible text portions of the message; binary
		// blocks (tool_use, etc.) are skipped because subscribers
		// usually want a string they can grep / display.
		var text string
		for _, c := range e.Message.Content {
			if tb, ok := c.(provider.TextBlock); ok {
				text += tb.Text
			}
		}
		mgr.EmitEvent(extproto.EventFromHost{Event: extproto.EventAssistantMessage, Text: text})
	case core.EvToolResult:
		// Fan tool results out to subscribers so an extension can
		// observe what a tool produced, not just that it was called
		// (the tool_call event carries args; this carries the
		// outcome). The result content is flattened to its text
		// blocks — subscribers want a string they can grep/display.
		mgr.EmitEvent(extproto.EventFromHost{
			Event:   extproto.EventToolResult,
			ToolID:  e.ID,
			Text:    toolResultText(e.Result),
			IsError: e.Result.IsError,
		})
	case core.EvTurnEnd:
		ev := extproto.EventFromHost{Event: extproto.EventTurnEnd, Stop: string(e.Stop)}
		if e.Err != nil {
			ev.Error = e.Err.Error()
		}
		mgr.EmitEvent(ev)
	case core.EvDone:
		// The agent finished the whole prompt (all steps, tool loops, and
		// the at-close gate done) — the per-prompt bookend to user_message,
		// distinct from the per-step turn_end. Lets an extension act when
		// the agent goes idle (summarize the exchange, run a post-turn
		// check, flush). Fires once per run, in every mode (EvDone rides
		// the wrapped Prompt sink).
		mgr.EmitEvent(extproto.EventFromHost{Event: extproto.EventRunEnd})
	case core.EvCompactStart:
		// Compaction is about to squash the transcript. Unlike the post
		// event, this fires BEFORE detail is summarized away, so a memory
		// extension can harvest salient facts from the about-to-be-dropped
		// messages (read_session) while compaction's own LLM summarization
		// runs. Reason is short human-readable prose.
		mgr.EmitEvent(extproto.EventFromHost{Event: extproto.EventCompactStart, Text: e.Reason})
	case core.EvCompactEnd:
		// Tell subscribed extensions the transcript was compacted so they
		// can re-snapshot refreshable context (e.g. a memory extension
		// re-injecting its notes, which the frozen session-start snapshot
		// no longer reflects). Fire only on success — a failed compaction
		// left the transcript unchanged. The event is enqueued before the
		// post-compaction turn's tool calls (the FIFO outbox), the same
		// ordering session_start relies on. Additive + subscription-gated:
		// an extension that didn't subscribe never sees it.
		if e.Err == "" {
			mgr.EmitEvent(extproto.EventFromHost{Event: extproto.EventTranscriptCompacted})
		}
	}
}

// OpenWorkGateMessage is the at-close re-prompt injected once when the
// model tries to finish while an extension still has a blocking context
// card (open work). A soft nudge — it grants one more turn, not a hard
// stop — and core caps it to once per prompt. The canonical text lives
// in the swarm package: the supervisor must recognize the nudge in a
// child's event stream so the child's housekeeping answer to it can't
// clobber the recap findings (swarm.AgentSnapshot.Findings).
//
// A function, not a const, since the body became a prompts-catalog entry:
// i18n resolves at render time, so the text must be built per call rather
// than frozen at init (a package-level var would bind the boot locale).
func OpenWorkGateMessage() string { return swarm.OpenWorkGateMessage() }

// EmitSessionStart fires the session_start lifecycle event carrying the
// active session's identity, so session-aware extensions (protocol 2+)
// can key per-session state. It is the single point that announces the
// active session: once after the session opens and again on every
// switch (/sessions resume, fork, /new, /cd). sess may be nil — under
// --no-session or just after a close — in which case the id/path/title
// are empty, which the SDK surfaces as "no active session". The host
// emits this before the turn that can invoke extension tools, so a
// subscriber always sees session_start before that session's first
// tool_call (the ordered-delivery guarantee).
func EmitSessionStart(mgr *extensions.Manager, sess *session.Session) {
	if mgr == nil {
		return
	}
	ev := extproto.EventFromHost{Event: extproto.EventSessionStart}
	if sess != nil {
		ev.SessionID = sess.ID
		ev.SessionPath = sess.Path
		ev.SessionTitle = sess.Meta.Title
		// cwd + its stable project key ride session_start so an extension
		// follows the working directory across a /cd (which re-fires this
		// event with the new cwd) instead of staying on the launch cwd.
		ev.CWD = sess.Meta.CWD
		if sess.Meta.CWD != "" {
			ev.ProjectID = session.ProjectKey(sess.Meta.CWD)
		}
	}
	// Bookend a switch: if a DIFFERENT session was last announced, tell
	// subscribers it ended before the new one starts (FIFO: end old, then
	// start new). A /cd re-announces the same id, so it ends nothing.
	// Closing to no-session (empty id) still ends the outgoing session.
	if prev, changed := mgr.SwapAnnouncedSession(extensions.SessionIdentity{
		ID: ev.SessionID, Path: ev.SessionPath, Title: ev.SessionTitle,
		CWD: ev.CWD, ProjectID: ev.ProjectID,
	}); changed {
		mgr.EmitSessionEnd(prev)
	}
	mgr.EmitEvent(ev)
}

// WorkspaceChangeObserver returns an OnEvent observer that snapshots the
// workspace at the start of each run (EvTurnStart step 1, before any tool
// touches the tree) and emits the net diff at the end (EvDone) as a
// workspace_changed event. The armed flag suppresses a diff for a blocked
// prompt (EvDone with no turn) so it can't report a stale baseline.
// Compose it into a host's OnEvent. Touched only on the serial event
// goroutine, so the closure bool needs no lock. A nil differ disables it.
func WorkspaceChangeObserver(differ *tools.WorkspaceDiffer, extMgr *extensions.Manager) func(core.AgentEvent) {
	if differ == nil {
		return func(core.AgentEvent) {}
	}
	armed := false
	return func(ev core.AgentEvent) {
		switch e := ev.(type) {
		case core.EvTurnStart:
			if e.Step == 1 {
				differ.Rebase()
				armed = true
			}
		case core.EvDone:
			if armed {
				armed = false
				emitWorkspaceChanged(extMgr, differ.Diff())
			}
		}
	}
}

// TicketEditWarnResetObserver returns an OnEvent observer that arms the ticket
// direct-edit warning again at the start of every model step, giving one
// warning per turn instead of one per session. Compose it into a host's
// OnEvent. A nil registry function disables it.
//
// EVERY EvTurnStart, not step 1. This is the one place it differs from
// WorkspaceChangeObserver directly above, which wants step 1 because a run has
// exactly one baseline. Step 1 is the start of a RUN, so gating on it here
// would reset once per user prompt, and a model that works for thirty steps
// would see the warning once. The warning exists to interrupt a habit inside
// long autonomous stretches, which is exactly where step 1 never comes round
// again.
//
// It walks the registry on each turn rather than holding the warner, because a
// tool rebuild mints a fresh one. A captured handle would still reset, silently
// and on an instance no tool reads. The walk is a few map entries against a
// model round trip.
//
// The registry read must be race-free: pass Agent.ToolsSnapshot, which takes
// the lock SetTools writes under. Reading the registry outside it races a
// mid-session /reload-ext.
func TicketEditWarnResetObserver(registry func() core.Registry) func(core.AgentEvent) {
	if registry == nil {
		return func(core.AgentEvent) {}
	}
	return func(ev core.AgentEvent) {
		if _, ok := ev.(core.EvTurnStart); !ok {
			return
		}
		for _, t := range registry() {
			if b, ok := t.(tools.TicketEditWarnResetBinder); ok {
				b.ResetTicketEditWarning()
			}
		}
	}
}

// NonInteractiveExtHooks is the HostHooks impl used by print / json
// modes. They have no TUI, so notify / display go to stderr and
// submit / insert are no-ops (the extension can't steer a
// single-shot run once it's in flight anyway).
type NonInteractiveExtHooks struct{}

func (NonInteractiveExtHooks) Notify(ext, level, message string) {
	fmt.Fprintf(os.Stderr, "[%s] %s: %s\n", ext, level, message)
}

func (NonInteractiveExtHooks) Submit(string) {}

func (NonInteractiveExtHooks) SubmitSlash(string) {}

func (NonInteractiveExtHooks) Insert(string) {}

func (NonInteractiveExtHooks) Display(string, string) {}

func (NonInteractiveExtHooks) ClearNotes(string) {}

func (NonInteractiveExtHooks) OpenPanel(string, extproto.PanelSpec) {}

func (NonInteractiveExtHooks) UpdatePanel(string, string, string, []string, string, []extproto.Widget) {
}

func (NonInteractiveExtHooks) ClosePanel(string, string) {}

func (NonInteractiveExtHooks) RefreshStatus() {}

func (NonInteractiveExtHooks) RefreshContext() {}

func (NonInteractiveExtHooks) RefreshTools() {}

// buildHookEngine loads the user config's hooks into an engine, plus a
// TRUSTED project's hooks (appended — both fire, user first), or nil when
// none are configured. Hook misbehavior (timeouts, bad JSON) logs to
// $TERVA_HOME/logs/hooks.log — stderr would corrupt the TUI and a broken
// hook must never break a turn.
//
// trusted is the Workspace Trust verdict for this launch (r.Trusted). When
// false the project's hooks are NEVER loaded — only the user's — so a cloned
// repo cannot run code on tool calls until the user trusts it (Phase 6). Every
// call site must thread the real verdict; defaulting to true would re-open the
// RCE-on-clone gap this gate closes.
func buildHookEngine(args Args, trusted, liveTrust bool) *hooks.Engine {
	user, err := config.LoadConfig()
	if err != nil {
		return nil
	}
	cfg := config.MergeHookConfigs(user.Hooks, config.TrustedProjectHooks(args.CWD, trusted))
	if cfg == nil {
		// Nothing applies NOW. For a long-lived host that can flip trust
		// mid-run, that is not the same as nothing ever applying: an untrusted
		// repo with hooks on disk needs an engine standing by, or trusting it
		// would have nowhere to put them (HookSpecsFor is how the specs then
		// arrive). One with no hooks anywhere still gets nil — an engine whose
		// chains can only ever be empty is a log file for no reason.
		if !liveTrust || config.ProjectHooksOnDisk(args.CWD) == nil {
			return nil
		}
		cfg = &hooks.Config{}
	}
	logf := func(string, ...any) {}
	var logCloser io.Closer
	if err := privfs.MkdirAll(config.LogsPath()); err == nil {
		if f, ferr := privfs.OpenFile(filepath.Join(config.LogsPath(), "hooks.log"), os.O_APPEND|os.O_CREATE|os.O_WRONLY); ferr == nil {
			logCloser = f
			logf = func(format string, a ...any) {
				fmt.Fprintf(f, time.Now().Format(time.RFC3339)+" "+format+"\n", a...)
			}
		}
	}
	// Only the live-trust host bypasses NewEngine's nil-for-empty guard; a
	// fixed-trust host keeps the cheap nil it has always had for an empty set.
	newEngine := hooks.NewEngine
	if liveTrust {
		newEngine = hooks.NewStandingEngine
	}
	eng := newEngine(*cfg, args.CWD, logf)
	if eng == nil {
		// Empty set on a fixed-trust host: hand back the cheap nil, but do not
		// leak the log file we just opened for it.
		if logCloser != nil {
			_ = logCloser.Close()
		}
		return nil
	}
	eng.SetCloser(logCloser)
	return eng
}

// BuildHookEngine builds the hook engine for a host whose trust verdict is
// fixed for the process's lifetime (the one-shot CLI, rpc, a swarm child).
// nil means no hook can ever fire here.
//
// The test of "fixed" is whether the host has a way to CHANGE the verdict, not
// whether it happens to be long-lived. acp was on this list and should not have
// been: it carries /trust and /untrust on its wire, so a newly trusted repo's
// hooks stayed inert until the editor opened a new session.
func BuildHookEngine(args Args, trusted bool) *hooks.Engine {
	return buildHookEngine(args, trusted, false)
}

// BuildLiveTrustHookEngine builds it for a host that can flip Workspace Trust
// while running (the workspace daemon behind `terva web` and the TUI, and the
// acp editor session). It differs in one way: it returns a standing engine when
// the project has hooks on disk that trust would admit, so HookSpecsFor has
// somewhere to put them. Pair it with HookSpecsFor on every trust change.
func BuildLiveTrustHookEngine(args Args, trusted bool) *hooks.Engine {
	return buildHookEngine(args, trusted, true)
}

// HookSpecsFor is the merged hook config for a trust verdict — what a host
// hands to Engine.SetSpecs when the verdict changes. Kept beside the builder so
// the launch merge and the re-merge cannot drift.
func HookSpecsFor(args Args, trusted bool) *hooks.Config {
	user, err := config.LoadConfig()
	if err != nil {
		return nil
	}
	return config.MergeHookConfigs(user.Hooks, config.TrustedProjectHooks(args.CWD, trusted))
}

// shellBoundsGuard refuses a bash call whose command terva does not split
// into its commands (tools.ShellUnreadable). It is a guard of every host,
// ahead of each host's own.
//
// 🚨 The policy splits a bash command with a shell parser. The parser ends the
// process on a line past its bounds, and a line of commands inside commands
// splits into text of many times its length. A line that is not split is
// judged as one unit, and then a rule for one program would cover every
// command that hides in the line. So the call is refused, and it is not
// given to the policy as one unit.
func shellBoundsGuard(_ context.Context, tool string, args json.RawMessage) string {
	if tool != "bash" {
		return ""
	}
	var a struct {
		Command string `json:"command"`
	}
	// Arguments that do not decode never run: the tool refuses them.
	if json.Unmarshal(args, &a) != nil || !tools.ShellUnreadable(a.Command) {
		return ""
	}
	return tools.ShellTooLong
}

// Rung is a rung that a host adds to the ladder: a CallGuard ahead of it, or
// an AfterAllow behind it.
type Rung interface{ hostRung() }

// CallGuard is a rung that a host puts ahead of the ladder. It returns why a
// call is refused, or an empty text for a call that it has no word on.
type CallGuard func(ctx context.Context, tool string, args json.RawMessage) string

func (CallGuard) hostRung() {}

// AfterAllow is a rung that a host puts behind the ladder. It runs one time
// for a call that every other rung allowed, with the arguments that the tool
// gets. It returns why the call is refused after all, or an empty text.
//
// 🔑 A rung that keeps a count stands here. A guard runs again for each
// rewrite of the arguments, and it runs for a call that a hook, the policy
// or a person then refuses. A count in a guard would count calls that never
// ran.
type AfterAllow func(ctx context.Context, tool string, args json.RawMessage) string

func (AfterAllow) hostRung() {}

// hostRungs sorts a host's rungs into the two places of the ladder. The
// first guard is shellBoundsGuard, for every host.
func hostRungs(rungs []Rung) (guarded, counted func(ctx context.Context, tool string, args json.RawMessage) string) {
	guards := []CallGuard{shellBoundsGuard}
	var last []AfterAllow
	for _, r := range rungs {
		switch r := r.(type) {
		case CallGuard:
			if r != nil {
				guards = append(guards, r)
			}
		case AfterAllow:
			if r != nil {
				last = append(last, r)
			}
		}
	}
	guarded = func(ctx context.Context, tool string, args json.RawMessage) string {
		for _, g := range guards {
			if why := g(ctx, tool, args); why != "" {
				return why
			}
		}
		return ""
	}
	counted = func(ctx context.Context, tool string, args json.RawMessage) string {
		for _, a := range last {
			if why := a(ctx, tool, args); why != "" {
				return why
			}
		}
		return ""
	}
	return guarded, counted
}

// toolCallInterceptor is the slice of extensions.Manager consulted by the
// tool-call gate ladder. Narrow so secondary-door tests can verify extension
// interception without spawning subprocesses.
type toolCallInterceptor interface {
	InterceptToolCall(ctx context.Context, toolID, toolName string, args json.RawMessage) extdriver.InterceptResult
}

// excludingToolCallInterceptor is the slice of extensions.Manager required by
// host_tool_call so it excludes the calling extension from interception
// (avoiding single-threaded self-deadlock) while every other guard extension
// still intercepts. Typed rather than an optional assertion so a caller cannot
// silently fall back to self-interception.
type excludingToolCallInterceptor interface {
	toolCallInterceptor
	InterceptToolCallExcluding(ctx context.Context, excludeExt, toolID, toolName string, args json.RawMessage) extdriver.InterceptResult
}

var _ excludingToolCallInterceptor = (*extensions.Manager)(nil)

func nonNilInterceptor(extMgr *extensions.Manager) toolCallInterceptor {
	if extMgr == nil {
		return nil
	}
	return extMgr
}

func nonNilExcludingInterceptor(extMgr *extensions.Manager) excludingToolCallInterceptor {
	if extMgr == nil {
		return nil
	}
	return extMgr
}

type excludingToolCallAdapter struct {
	mgr        excludingToolCallInterceptor
	excludeExt string
}

func (e excludingToolCallAdapter) InterceptToolCall(ctx context.Context, toolID, toolName string, args json.RawMessage) extdriver.InterceptResult {
	return e.mgr.InterceptToolCallExcluding(ctx, e.excludeExt, toolID, toolName, args)
}

func excludeExtInterceptor(ext excludingToolCallInterceptor, excludeExt string) toolCallInterceptor {
	if ext == nil || excludeExt == "" {
		return ext
	}
	return excludingToolCallAdapter{mgr: ext, excludeExt: excludeExt}
}

// BuildToolGate composes the tool-call ladder in its canonical order —
// pre-hooks (may rewrite args; allow/deny are final), the confirm gate
// (sees post-rewrite args), then the extension intercept — as the
// core.Gate every host hands to core.New. One implementation shared
// by every mode so the ladders cannot drift apart. hookEng, gate, and
// extMgr may each be nil; the result never is, and it always writes the
// audit line.
//
// The ladder takes the TURN's context, per call, rather than closing over the
// host's at wiring time. All three rungs can block — a hook is a subprocess, the
// gate can wait on a human for minutes, an intercept is an RPC — and each was
// previously bounded only by the process's lifetime, so cancelling a turn left
// them running for a turn that no longer existed. The per-call context is a
// descendant of the one the host used to pass, so anything carried in it is
// still there; what it adds is an end.
//
// The engine passes the tool the call will run, resolved from the registry it
// pinned for the turn, and the confirm gate's preview comes from that tool's
// optional Preview accessor. A nil tool falls back to BuildPreview like any
// tool that does not opt in. This used to take the agent and resolve the tool
// itself through ag.ToolForCall, which forced every host to build the agent
// before its gate; inside a turn that lookup returned this same tool.
//
// A guard is a rung of the host's own, ahead of all three. Its refusal is
// final: no hook's allow, no rule and no posture reaches past it. A hook or
// an extension can rewrite the arguments after a guard read them, so each
// guard reads a rewrite again.
//
// An AfterAllow is the host's rung behind all three. It runs one time, for a
// call that the rest of the ladder allowed, and its refusal is final too.
func BuildToolGate(hookEng *hooks.Engine, gate *permission.ConfirmGate, extMgr *extensions.Manager, rungs ...Rung) core.Gate {
	return buildToolGate(auditViaToolCall, hookEng, gate, nonNilInterceptor(extMgr), rungs...)
}

func buildToolGate(via string, hookEng *hooks.Engine, gate *permission.ConfirmGate, ext toolCallInterceptor, rungs ...Rung) core.Gate {
	guarded, counted := hostRungs(rungs)
	return core.GateFunc(func(ctx context.Context, call provider.ToolCallBlock, tool core.Tool) (allowed bool, reason string, modArgs json.RawMessage) {
		args := call.Arguments
		// Audit every call with the gate's decision and the mode in force, so
		// even a yolo session leaves a durable record of what ran and why it
		// was permitted. Recorded once on the way out: args tracks hook/ext
		// rewrites, and the named returns carry the final verdict. auditSink is
		// nil (no-op) outside a real run, e.g. in tests.
		defer func() {
			mode := ""
			if gate != nil {
				mode = string(gate.Mode())
			}
			auditSink.Record(time.Now(), via, call.Name, args, mode, allowed, reason)
		}()

		if why := guarded(ctx, call.Name, args); why != "" {
			return false, why, nil
		}
		hookModified := false
		skipGate := false
		if hookEng != nil {
			hr := hookEng.RunPre(ctx, call.Name, args)
			if hr.UpdatedArgs != nil {
				args = hr.UpdatedArgs
				hookModified = true
				if why := guarded(ctx, call.Name, args); why != "" {
					return false, why, nil
				}
			}
			switch hr.Decision {
			case hooks.DecisionDeny:
				return false, hr.Reason, nil
			case hooks.DecisionAllow:
				skipGate = true
			}
			// DecisionAsk falls through to the gate; in a gateless
			// (pure yolo) session that is a no-op by design — deny /
			// exit 2 is the enforcement spelling.
		}
		if !skipGate && gate != nil {
			// args is post-rewrite, so the preview the approver reads describes
			// what will actually run.
			ok, denyReason, _ := gate.Check(ctx, call.Name, args, permission.ToolPreview(tool, args, 120), call.ID)
			if !ok {
				return false, denyReason, nil
			}
		}
		rewritten := hookModified
		if ext != nil {
			res := ext.InterceptToolCall(ctx, call.ID, call.Name, args)
			if res.Block {
				return false, res.Reason, nil
			}
			if res.ModifiedArgs != nil {
				args = res.ModifiedArgs // reflect the rewrite in the audit line
				if why := guarded(ctx, call.Name, args); why != "" {
					return false, why, nil
				}
				rewritten = true
			}
		}
		// 🚨 Every other rung allowed the call, and args is what the tool
		// gets. So this is the one place where a host's count is a count of
		// calls that run.
		if why := counted(ctx, call.Name, args); why != "" {
			return false, why, nil
		}
		if rewritten {
			return true, "", args
		}
		return true, "", nil
	})
}

// ObserveAgentEventForHooks feeds the two tool events into the hook
// engine's post-tool-use correlator. Nil-safe.
func ObserveAgentEventForHooks(eng *hooks.Engine, ev core.AgentEvent) {
	if eng == nil {
		return
	}
	switch e := ev.(type) {
	case core.EvToolCall:
		eng.Observe("tool_call", e.ID, e.Name, e.Args, false)
	case core.EvToolResult:
		eng.Observe("tool_result", e.ID, "", nil, e.Result.IsError)
	}
}

// SwarmTierMap converts the user config's per-provider tier pins into the
// tools-layer override map (provider -> {tier -> pick}). Empty rungs are
// dropped so they fall back to the built-in family guess; an all-empty result
// is nil so resolution is a clean no-op.
//
// A rung carrying ONLY a reasoning level survives: "the built-in model for
// this rung, thinking this hard" is a complete instruction, and the resolver
// fills the model in. That is the cheapest way to get a real ladder out of a
// provider whose families terva already knows.
func SwarmTierMap(tiers map[string]config.TierConfig) tools.SwarmTierMap {
	if len(tiers) == 0 {
		return nil
	}
	out := make(tools.SwarmTierMap, len(tiers))
	for prov, tc := range tiers {
		m := map[string]tools.TierPick{}
		for tier, rung := range tc.Rungs() {
			p := tools.TierPick{
				Provider:  strings.TrimSpace(rung.Provider),
				Model:     strings.TrimSpace(rung.Model),
				Reasoning: strings.TrimSpace(rung.Reasoning),
			}
			if !p.IsZero() {
				m[tier] = p
			}
		}
		if len(m) > 0 {
			out[prov] = m
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// FirstText returns the first text content block of an extension tool
// result, or "" when there is none. Used to parse worktree_create's
// JSON payload (the extension returns it as a single text block).
func FirstText(res extproto.ToolResultFromExt) string {
	for _, b := range res.Content {
		if b.Type == "text" {
			return b.Text
		}
	}
	return ""
}

// SlugAgent derives a stable, filesystem/branch-safe worktree name for
// an agent. The agent id is already unique (slug-of-task + nanoseconds),
// so we lead with it for collision-resistance and append a short,
// readable task slug. The terva-git-worktree extension re-slugs the
// name itself, but we hand it something already safe.
func SlugAgent(agentID, task string) string {
	safe := func(s string, max int) string {
		var b strings.Builder
		dash := false
		for _, r := range strings.ToLower(s) {
			switch {
			case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
				b.WriteRune(r)
				dash = false
			case r == '-' || r == '_':
				b.WriteRune(r)
				dash = false
			default:
				if !dash && b.Len() > 0 {
					b.WriteByte('-')
					dash = true
				}
			}
			if b.Len() >= max {
				break
			}
		}
		return strings.Trim(b.String(), "-_")
	}
	id := safe(agentID, 48)
	if id == "" {
		id = "agent"
	}
	t := safe(task, 24)
	if t == "" {
		return id
	}
	return id + "-" + t
}

// WireHeadlessSessionPersist makes the on-disk session the agent's transcript
// store: every appended message, usage row, post-compaction transcript, and
// image exclusion flows to disk as it happens, so the real terva session IS the
// transcript and a crash costs at most the in-flight turn. Used by the
// long-lived headless front ends — ACP sessions, the workspace daemon, and the
// bot daemon's paired-DM agent. Also records the session identity on the agent
// so terva_status can report it.
//
// The store is attached rather than assigned, so a host that also wants to
// observe messages (a chat-bridge mirror, say) adds its own observer instead of
// silently replacing durable persistence.
//
// A write failure latches on the agent. The active run returns it at a safe
// boundary; later runs refuse to start. The live transcript stays available for
// recovery. See core.AttachTranscriptStore.
func WireHeadlessSessionPersist(ag *core.Agent, sess *session.Session) {
	ag.AdoptSessionIdentity(sess.Identity())
	ag.AttachTranscriptStore(session.NewStore(sess))
}

// mcpAllowSet folds the --mcp names into a set; nil when no allowlist.
func mcpAllowSet(names []string) map[string]bool {
	if len(names) == 0 {
		return nil
	}
	set := make(map[string]bool, len(names))
	for _, n := range names {
		if n != "" {
			set[n] = true
		}
	}
	return set
}

// applyMCPAllowlist deletes every server the --mcp allowlist does not
// name from the merged config, before anything spawns. A nil or empty
// allowlist changes nothing; the config disable list has already been
// subtracted, so this only ever narrows (restrict-only).
func applyMCPAllowlist(cfg *mcp.Config, allow []string) {
	set := mcpAllowSet(allow)
	if cfg == nil || set == nil {
		return
	}
	for name := range cfg.Servers {
		if !set[name] {
			delete(cfg.Servers, name)
		}
	}
}

// emitWorkspaceChanged fires the per-turn workspace diff to subscribed
// extensions as a workspace_changed event. A no-op when nothing changed,
// so a read-only turn stays silent. Paths are workspace-relative; the
// change kind is added/modified/deleted.
func emitWorkspaceChanged(mgr *extensions.Manager, changes []tools.FileChange) {
	if mgr == nil || len(changes) == 0 {
		return
	}
	files := make([]extproto.FileChange, len(changes))
	for i, c := range changes {
		files[i] = extproto.FileChange{Path: c.Path, Change: c.Kind}
	}
	mgr.EmitEvent(extproto.EventFromHost{Event: extproto.EventWorkspaceChanged, Files: files})
}

// toolResultText flattens a tool result's content blocks to their
// concatenated text, for the tool_result fanout event. Non-text
// blocks (images) are skipped — subscribers get the textual outcome.
func toolResultText(r core.ToolResult) string {
	var sb strings.Builder
	for _, c := range r.Content {
		if tb, ok := c.(provider.TextBlock); ok {
			if sb.Len() > 0 {
				sb.WriteString("\n")
			}
			sb.WriteString(tb.Text)
		}
	}
	return sb.String()
}
