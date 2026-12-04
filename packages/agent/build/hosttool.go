package build

import (
	"context"
	"encoding/json"
	"fmt"
	"sync/atomic"

	"terva.sh/terva/packages/agent/extdriver"
	"terva.sh/terva/packages/agent/extensions"
	"terva.sh/terva/packages/agent/extproto"
	"terva.sh/terva/packages/agent/hooks"
	"terva.sh/terva/packages/core"
	"terva.sh/terva/packages/core/permission"
	"terva.sh/terva/packages/provider"
)

// hostToolSource is the slice of the extension manager the host-tool
// dispatcher needs: whether a tool name is extension-owned, so a
// host_tool_call can be refused from re-entering an extension.
type hostToolSource interface {
	HasTool(name string) bool
}

// hostGateSeq mints unique call ids for the gate doors that have no model
// tool-call id (host_tool_call and code_execution's script bindings). Process
// wide on purpose: uniqueness is the whole contract.
var hostGateSeq atomic.Uint64

// buildHostToolDispatcher returns the handler that runs host tools for
// extension host_tool_call frames (protocol 3, extproto.HostToolCallFromExt).
// It runs the named tool through the agent's live registry and the SAME
// tool-call gate ladder a model-issued call uses (hostRungs, pre-tool hooks,
// confirm gate, extension tool intercepts, post-allow rungs, and audit), so an
// extension gains reach, not authority. It refuses extension-owned tools, so a
// host_tool_call cannot recurse back into an extension (depth-1, mirroring
// swarm's MAX_DEPTH=1): the supported targets are the host's own built-in and
// MCP tools (read/grep/glob/bash/web/…). Trust is already enforced upstream —
// an untrusted project's extensions never load, so a loaded extension is either
// the user's own or one a trusted project shipped.
//
// A rung is the host's own, as in BuildToolGate. An extension that runs bash
// for a model must meet the same refusal as the model's own call, and its
// call counts where the model's own call counts.
func buildHostToolDispatcher(ag *core.Agent, hookEng *hooks.Engine, gate *permission.ConfirmGate, mgr hostToolSource, ext excludingToolCallInterceptor, rungs ...Rung) extdriver.HostToolDispatcher {
	return func(ctx context.Context, extName, toolName string, args json.RawMessage, silent bool) ([]extproto.ContentBlock, bool) {
		errOut := func(msg string) ([]extproto.ContentBlock, bool) {
			return []extproto.ContentBlock{{Type: "text", Text: msg}}, true
		}
		if ag == nil {
			return errOut("host_tool_call: no agent available")
		}
		if mgr != nil && mgr.HasTool(toolName) {
			return errOut(fmt.Sprintf("host_tool_call: %q is an extension tool; host_tool_call may only run the host's own built-in or MCP tools", toolName))
		}
		ctx, tool, ok := ag.ToolForCall(ctx, toolName)
		if !ok {
			return errOut(fmt.Sprintf("host_tool_call: no such host tool %q", toolName))
		}
		// Same full tool-call ladder as a model-issued call, stamped with
		// via=host_tool_call and a freshly minted call id (host_tool_call
		// dispatches on its own goroutine, so this approval can park
		// CONCURRENTLY with a model call's; a borrowed id would collide in the
		// confirmer's pending map). Exclude only the calling extension from
		// tool_call interception so a single-threaded extension does not
		// self-deadlock waiting on its own intercept response.
		callID := fmt.Sprintf("hostcall-%s-%d", extName, hostGateSeq.Add(1))
		toolGate := buildToolGate(auditViaHostToolCall, hookEng, gate, excludeExtInterceptor(ext, extName), rungs...)
		allowed, reason, modArgs := toolGate.CheckTool(ctx, provider.ToolCallBlock{
			ID:        callID,
			Name:      toolName,
			Arguments: args,
		}, tool)
		if !allowed {
			return errOut(fmt.Sprintf("host_tool_call: %q denied: %s", toolName, reason))
		}
		if modArgs != nil {
			args = modArgs
		}
		res, err := tool.Execute(ctx, args, nil)
		if err != nil {
			return errOut(fmt.Sprintf("host_tool_call: %q failed: %v", toolName, err))
		}
		return contentBlocksFromResult(res.Content), res.IsError
	}
}

// contentBlocksFromResult converts a tool result's content into the wire
// content blocks an extension receives. Text passes through; non-text
// content (images, …) isn't representable to a script expecting text, so
// it is described rather than silently dropped.
func contentBlocksFromResult(content []provider.Content) []extproto.ContentBlock {
	out := make([]extproto.ContentBlock, 0, len(content))
	for _, c := range content {
		switch b := c.(type) {
		case provider.TextBlock:
			out = append(out, extproto.ContentBlock{Type: "text", Text: b.Text})
		default:
			out = append(out, extproto.ContentBlock{Type: "text", Text: fmt.Sprintf("[%T content omitted]", c)})
		}
	}
	return out
}

// WireHostToolDispatcher lets an extension run the host's own tools via
// protocol-3 host_tool_call, under the same registry and full tool-call gate
// ladder the model uses. No-op when the agent is absent. Called from every
// agent-construction seam that already wires the extension tool-call ladder, so
// all run modes get it. It also late-binds the scripting host-call path
// (terva_scripting's code_execution — a no-op stub otherwise), which shares the
// same gate ladder but must not depend on an extension manager being present.
func WireHostToolDispatcher(ag *core.Agent, hookEng *hooks.Engine, gate *permission.ConfirmGate, extMgr *extensions.Manager, rungs ...Rung) {
	if ag == nil {
		return
	}
	wireScriptingHostCall(ag, hookEng, gate, extMgr, rungs...)
	if extMgr == nil {
		return
	}
	extMgr.SetHostToolDispatcher(buildHostToolDispatcher(ag, hookEng, gate, extMgr, nonNilExcludingInterceptor(extMgr), rungs...))
}
