package workspace

import (
	"context"
	"encoding/json"

	"terva.sh/terva/packages/agent/ctrlproto"
	"terva.sh/terva/packages/agent/tools"
	"terva.sh/terva/packages/core"
)

var _ ctrlproto.StatusController = (*Workspace)(nil)

// statusToolName is the tool that status.get runs.
const statusToolName = "terva_status"

// SessionStatus serves status.get: it runs the session's own terva_status tool
// with no model call and returns the result.
//
// 🔑 It runs the tool the session's registry holds, and it does not build a
// report of its own. The registry's tool is the one that the workspace bound
// to this session's swarm and extensions, so the answer is the answer the
// model gets. A second assembly of the same figures would be a twin that
// drifts from it.
//
// Only a live session answers. A session that sits on disk has no swarm and no
// registry to ask, and usage.get already reads its total from the file.
func (w *Workspace) SessionStatus(ctx context.Context, sess string) (ctrlproto.StatusResult, error) {
	s := w.live(sess)
	if s == nil || s.agent == nil {
		return ctrlproto.StatusResult{}, ctrlproto.ErrNoSession
	}
	// The tool finds its session through the dispatching agent in the context,
	// as it does when the model calls it.
	callCtx, tool, ok := s.agent.ToolForCall(core.ContextWithAgent(ctx, s.agent), statusToolName)
	if !ok {
		return ctrlproto.StatusResult{}, ctrlproto.Errorf(ctrlproto.CodeUnsupported, "this session has no %s tool", statusToolName)
	}
	// 🚨 A read-only caller reaches this verb, and no approval runs here. So
	// the tool must be terva's own status tool, which only reads. A registry
	// that holds another tool under the name would let a caller that may only
	// read run that tool's code.
	if _, own := tool.(*tools.StatusTool); !own {
		return ctrlproto.StatusResult{}, ctrlproto.Errorf(ctrlproto.CodeUnsupported, "this session's %s is not terva's own status tool", statusToolName)
	}
	res, err := tool.Execute(callCtx, json.RawMessage(`{}`), nil)
	if err != nil {
		return ctrlproto.StatusResult{}, ctrlproto.Errorf(ctrlproto.CodeInternal, "%s: %v", statusToolName, err)
	}
	out := ctrlproto.StatusResult{Text: resultText(res)}
	if res.Details != nil {
		raw, merr := json.Marshal(res.Details)
		if merr != nil {
			return ctrlproto.StatusResult{}, ctrlproto.Errorf(ctrlproto.CodeInternal, "%s details: %v", statusToolName, merr)
		}
		out.Details = raw
	}
	return out, nil
}
