// Package core implements the agent loop and the tool runtime. It reads and
// writes no file: a host that wants the transcript kept attaches a
// TranscriptStore. It is provider-agnostic: it talks to an LLM only through
// the provider.Client interface.
package core

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"

	"terva.sh/terva/packages/provider"
)

// Tool is a capability the agent can invoke.
type Tool interface {
	// Name is the unique tool id shown to the LLM.
	Name() string
	// Description is a one-line summary shown to the LLM.
	Description() string
	// Schema is a JSON Schema object for Execute's args.
	Schema() json.RawMessage
	// Execute runs the tool. progress may be called any number of times
	// with partial textual output (for UIs); it is not sent to the LLM.
	// Each call replaces the last. While the tool runs, the agent sends at
	// most one text per 250 ms for one call, always the latest, and it sends
	// a waiting text at once when Execute returns. A tool that needs every
	// line seen must put them in one text.
	Execute(ctx context.Context, args json.RawMessage, progress func(string)) (ToolResult, error)
}

// LedgerArgsRenderer is implemented by a Tool that renders its own calls'
// arguments for the executed-actions ledger, the list of state-changing calls
// that compaction appends to its summary. The engine clips what it returns, as
// it clips raw arguments. A tool without it is listed with the arguments
// exactly as the model sent them.
//
// The ledger's budget per call is small, and only the tool knows which of its
// arguments identify the call and which say nothing: BashTool drops a `cd` into
// the directory it already runs in. Decision 0004: the engine never names a
// concrete tool, so it cannot know this for any of them.
type LedgerArgsRenderer interface {
	LedgerArgs(args json.RawMessage) string
}

// LedgerFailureNoter is implemented by a Tool that says what one of its failed
// calls implies about the call's effect. Its note replaces the host policy's
// CompactionPrompts.LedgerFailed for that tool's calls. A shell command, for
// one, can change the workspace in its early stages and still exit non-zero.
type LedgerFailureNoter interface {
	LedgerFailed() string
}

// ToolResult is the outcome of Tool.Execute.
type ToolResult struct {
	// Content is sent back to the LLM (text and/or images).
	Content []provider.Content
	// StructuredContent is explicit JSON output for programmatic consumers.
	// Display text is never parsed to populate it; Details remains private UI data.
	StructuredContent json.RawMessage `json:"structuredContent,omitempty"`
	// StructuredContentOmitted reports that an output budget discarded structured JSON.
	// Display content remains available to text consumers.
	StructuredContentOmitted bool `json:"structuredContentOmitted,omitempty"`
	// IsError marks this result as an error to the LLM.
	IsError bool
	// Details is arbitrary data for UIs and logs; not sent to the LLM.
	Details any
	// LinesAdded/LinesRemoved are the line-change counts of a file-mutating
	// tool (edit ships its diff's +/- tallies, write its written line count).
	// First-class rather than buried in Details so they survive the event
	// wire (status-bar Δ segment on remote clients); zero for everything else.
	LinesAdded   int
	LinesRemoved int
	// Shared are files this call published for the human reading the transcript
	// (see [SharedFile]). Like Details it is not sent to the LLM — the model's
	// copy is a line of Content saying the share happened — but unlike Details it
	// is first-class, because Details stops at the event wire and a card only the
	// in-process UI can see is no use to the remote panel this exists for.
	//
	// Each entry's CallID is filled in by the agent loop, not by the tool.
	Shared []SharedFile
}

// Registry is a name->Tool map.
type Registry map[string]Tool

// Specs returns the tool definitions to advertise to the LLM: every
// registered tool. See SpecsVisible for advertising a subset.
func (r Registry) Specs() []provider.Tool { return r.SpecsVisible(nil) }

// SpecsVisible returns the tool definitions to advertise to the LLM, restricted
// to the tools the visible predicate admits (a nil predicate admits all — the
// Specs behavior). This filters only the *advertised* surface: the registry
// itself is not narrowed, so Get and the agent's dispatch still resolve every
// registered tool, and the permission gate still fires — a tool hidden here
// stays callable and stays gated. Advertisement is not authority (retro H2·b's
// visibility ≠ authority invariant).
//
// The output is sorted by tool name so the order is stable across requests.
// This is load-bearing for provider-side prompt caching: providers prefix-match
// tool definitions, and Go's map iteration order is randomized per call, which
// would otherwise bust the cache every single turn. The predicate must be a
// pure function of the name so the advertised set (hence the cached prefix) is
// stable when nothing has changed.
func (r Registry) SpecsVisible(visible func(name string) bool) []provider.Tool {
	names := make([]string, 0, len(r))
	for name := range r {
		if visible != nil && !visible(name) {
			continue
		}
		names = append(names, name)
	}
	sort.Strings(names)
	out := make([]provider.Tool, 0, len(names))
	for _, name := range names {
		t := r[name]
		out = append(out, provider.Tool{
			Name:        t.Name(),
			Description: t.Description(),
			Schema:      t.Schema(),
		})
	}
	return out
}

// CoreToolGroup is the always-visible capability group of first-party built-in
// tools — the coding tools that ARE the task, never an optional capability
// (retro H2·b). Lazy tool visibility never hides the core group.
const CoreToolGroup = "core"

// ToolGroup classifies a tool into its capability group for lazy tool
// visibility (retro H2·b). An extension or MCP tool reports its source through
// an Extension() accessor (the extension name, or "mcp:<server>"); a built-in
// that is an optional capability rather than a core coding tool may opt into a
// named group through a ToolGroupName() accessor (checked first — it is an
// explicit classification, where Extension() is a provenance fact); everything
// else is a built-in and belongs to CoreToolGroup. Both accessors are
// structural interfaces so core need not import the implementing packages.
func ToolGroup(t Tool) string {
	if g, ok := t.(interface{ ToolGroupName() string }); ok {
		if name := g.ToolGroupName(); name != "" {
			return name
		}
	}
	if e, ok := t.(interface{ Extension() string }); ok {
		if g := e.Extension(); g != "" {
			return g
		}
	}
	return CoreToolGroup
}

// ToolEssential reports whether a tool is load-bearing — declared essential by
// its extension (register_tool essential) so it stays advertised every turn
// even when its capability group is inactive under lazy tool visibility. This
// is what lets an extension whose static guidance names a tool ("search the
// index before reading") keep that tool in the advertised set, instead of the
// prompt pointing at a tool sitting deferred behind activate_tools. Read
// through a structural interface, like ToolGroup, so core need not import the
// wrapper package; built-ins and MCP tools never implement it (always false).
// Essential is visibility only — a hidden or shown tool is dispatched and
// permission-gated identically.
func ToolEssential(t Tool) bool {
	if e, ok := t.(interface{ Essential() bool }); ok {
		return e.Essential()
	}
	return false
}

// ToolPermissionMeta declares a tool's static permission classification for the
// approval-mode ladder. A tool that does not implement ToolPermissionMetadata
// fails closed with the zero value (foreign, mutating, not an editor, not
// interactive, not plan-kept, not personal).
//
// Unstable: the permission-metadata contract carries no promise before 1.0.
type ToolPermissionMeta struct {
	// ReadOnly marks side-effect-free local reads and tools whose writes are
	// confined to terva's own host-managed data dir ($TERVA_HOME). Auto-allowed
	// in auto-edit and workspace; permitted in plan mode.
	ReadOnly bool
	// Builtin marks first-party tools trusted by workspace approval mode.
	// First-party tools deliberately kept outside the trusted origin
	// (generate_image, terva_restart, terva_arm_restart, watch) leave this
	// false so workspace mode prompts for them as foreign.
	Builtin bool
	// PlanKeep marks side-effecting tools that plan mode still permits (such
	// as advisor and Talkoot coordination envelopes). Unlike Interactive,
	// deny and ask rules still stop them.
	PlanKeep bool
	// Edit marks file-editing tools auto-allowed in auto-edit mode (write/edit).
	Edit bool
	// Interactive marks tools whose only effect is asking the user
	// (ask_user_question). Permitted in every mode, plan included, without
	// prompting.
	Interactive bool
	// Personal marks tools whose every call a person must answer: no session
	// grant and no classifier answers for the person (watch).
	Personal bool
}

// ToolPermissionMetadata is an optional interface implemented by a Tool that
// declares its static permission classification. Hosts and policy builders
// consult it via PermissionMetaOf; tools that do not implement it fail closed
// with the zero ToolPermissionMeta.
//
// Unstable: the permission-metadata contract carries no promise before 1.0.
type ToolPermissionMetadata interface {
	PermissionMeta() ToolPermissionMeta
}

// PermissionMetaOf returns t's declared ToolPermissionMeta, or the zero
// (fail-closed) value when t is nil or does not implement
// ToolPermissionMetadata.
//
// Unstable: the permission-metadata contract carries no promise before 1.0.
func PermissionMetaOf(t Tool) ToolPermissionMeta {
	if m, ok := t.(ToolPermissionMetadata); ok {
		return m.PermissionMeta()
	}
	return ToolPermissionMeta{}
}

// Get looks up a tool by name.
func (r Registry) Get(name string) (Tool, error) {
	t, ok := r[name]
	if !ok {
		return nil, fmt.Errorf("unknown tool %q", name)
	}
	return t, nil
}
