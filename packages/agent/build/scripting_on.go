//go:build terva_scripting

package build

// The terva_scripting registration seam: this file (and its !terva_scripting
// twin scripting_off.go) is the ONLY place the tag is consulted in this
// package. Everything else goes through the extraBuiltinTools hook, the
// permissions maps this init() extends, and the wireScriptingHostCall
// call in WireHostToolDispatcher — so a surface can never half-support the
// feature by forgetting a tag check (the cli_ctrlproto relaunch-gate bug
// class). Surfaces that need to know ask ScriptingSupported().

import (
	"context"
	"encoding/json"
	"fmt"

	"terva.sh/terva/packages/agent/extensions"
	"terva.sh/terva/packages/agent/hooks"
	"terva.sh/terva/packages/agent/permissions"
	"terva.sh/terva/packages/agent/tools"
	"terva.sh/terva/packages/core"
	"terva.sh/terva/packages/core/permission"
	"terva.sh/terva/packages/provider"
)

// ScriptingSupported reports whether this binary carries the jsengine
// scripting consumers (the code_execution and code_execution_mutating
// tools). Built with terva_scripting: true.
func ScriptingSupported() bool { return true }

func init() {
	// Both scripting tools declare their own core.ToolPermissionMeta:
	// code_execution is read-only + built-in (its bindings are read/grep/glob +
	// read-only disclosure); code_execution_mutating is built-in ONLY (its
	// bindings include write/edit, so plan mode drops and refuses it).
	permissions.RegisterTools(&tools.CodeExecutionTool{}, &tools.CodeExecutionMutatingTool{})
	extraBuiltinTools = append(extraBuiltinTools, func(cwd string, sandbox *tools.Sandbox) (string, core.Tool) {
		return "code_execution", &tools.CodeExecutionTool{}
	})
	extraBuiltinTools = append(extraBuiltinTools, func(cwd string, sandbox *tools.Sandbox) (string, core.Tool) {
		return "code_execution_mutating", &tools.CodeExecutionMutatingTool{}
	})
}

// wireScriptingHostCall late-binds the gated host-tool dispatcher for BOTH
// scripting tools once the live agent and confirm gate exist (the registry
// is built before either). Each script binding call re-enters the SAME
// tool-call gate ladder a model-issued call uses (hostRungs, pre-tool hooks,
// confirm gate, extension tool intercepts, post-allow rungs, and audit) —
// reach, not authority, exactly like ext host_tool_call — so a script never
// bypasses approval, hooks, extension guards, or host rungs, and a nil gate
// means yolo mode (allow), matching every other tool path.
//
// Both tools share one dispatcher deliberately: the mutating tool's write
// and edit calls are gated by the very same code path that gates a read,
// so a script's write prompts exactly as a model-issued write does, with
// its own preview and its own audit line.
func wireScriptingHostCall(ag *core.Agent, hookEng *hooks.Engine, gate *permission.ConfirmGate, extMgr *extensions.Manager, rungs ...Rung) {
	reg, ro := ag.ToolsWithReadOnlySnapshot()
	wireScriptingRegistry(ag, hookEng, gate, extMgr, reg, ro, rungs...)
}

func wireScriptingRegistry(ag *core.Agent, hookEng *hooks.Engine, gate *permission.ConfirmGate, extMgr *extensions.Manager, reg core.Registry, ro *core.ReadOnlySet, rungs ...Rung) {
	dispatch := scriptHostDispatcher(ag, hookEng, gate, nonNilInterceptor(extMgr), rungs...)
	catalog := scriptCatalog(reg, ro)
	if tool, ok := reg["code_execution"]; ok {
		if ce, ok := tool.(*tools.CodeExecutionTool); ok {
			ce.HostCall = dispatch
			ce.Catalog = catalog
		}
	}
	if tool, ok := reg["code_execution_mutating"]; ok {
		if cm, ok := tool.(*tools.CodeExecutionMutatingTool); ok {
			cm.HostCall = dispatch
		}
	}
}

// scriptCatalog computes the disclosure catalog from one registry generation:
// curated inspection builtins and read-only extension/MCP tools. Publication
// binds a fresh catalog to each new script-tool instance before it can run.
//
// Only code_execution takes the catalog; the mutating tool's binding set is
// already the only true mutating pair, so disclosure gains it nothing.
func scriptCatalog(reg core.Registry, ro *core.ReadOnlySet) *tools.DisclosureCatalog {
	var entries []tools.CatalogEntry
	for name, tool := range reg {
		if tools.IsCuratedMetaBuiltin(name) {
			entries = append(entries, tools.CatalogEntry{
				Name:        name,
				Description: tool.Description(),
				Schema:      tool.Schema(),
				Source:      "builtin",
			})
			continue
		}
		// The authority-matched half: a plugin tool the session's ReadOnlySet
		// calls read-only. ToolGroup is CoreToolGroup for a builtin, so this
		// admits only extension and MCP tools.
		if core.ToolGroup(tool) != core.CoreToolGroup && ro.Has(name) {
			entries = append(entries, tools.CatalogEntry{
				Name:        name,
				Description: tool.Description(),
				Schema:      tool.Schema(),
				Source:      core.ToolGroup(tool),
			})
		}
	}
	return tools.NewDisclosureCatalog(entries)
}

// scriptHostDispatcher builds the gated crossing both scripting tools hold.
func scriptHostDispatcher(ag *core.Agent, hookEng *hooks.Engine, gate *permission.ConfirmGate, ext toolCallInterceptor, rungs ...Rung) func(context.Context, string, json.RawMessage) (core.ToolResult, error) {
	toolGate := buildToolGate(auditViaScriptBinding, hookEng, gate, ext, rungs...)
	return func(ctx context.Context, name string, args json.RawMessage) (core.ToolResult, error) {
		ctx, target, ok := ag.ToolForCall(ctx, name)
		if !ok {
			return core.ToolResult{}, fmt.Errorf("no such host tool %q", name)
		}
		// Route through the full tool-call gate ladder, stamped with
		// via=code_execution and a freshly minted call id (see hosttool.go: a
		// borrowed id collides in the confirmer's pending map when two parks
		// overlap).
		callID := fmt.Sprintf("script-%s-%d", name, hostGateSeq.Add(1))
		allowed, reason, modArgs := toolGate.CheckTool(ctx, provider.ToolCallBlock{
			ID:        callID,
			Name:      name,
			Arguments: args,
		}, target)
		if !allowed {
			return core.ToolResult{}, fmt.Errorf("%q denied: %s", name, reason)
		}
		if modArgs != nil {
			args = modArgs
		}
		return target.Execute(ctx, args, nil)
	}
}
