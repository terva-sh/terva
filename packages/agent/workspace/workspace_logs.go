package workspace

import (
	"context"

	"terva.sh/terva/packages/agent/build"
	"terva.sh/terva/packages/agent/ctrlproto"
	"terva.sh/terva/packages/i18n"
)

var _ ctrlproto.LogTailController = (*Workspace)(nil)

// ReadLogTail returns the tail of an extension ("ext") or MCP server ("mcp")
// stderr log file on the daemon host.
func (w *Workspace) ReadLogTail(_ context.Context, p ctrlproto.LogsTailParams) (ctrlproto.LogsTailResult, error) {
	if p.Kind != "ext" && p.Kind != "mcp" {
		return ctrlproto.LogsTailResult{}, ctrlproto.Errorf(ctrlproto.CodeBadRequest, "%s", i18n.T("unknown log kind %q", p.Kind))
	}
	if p.Name == "" {
		return ctrlproto.LogsTailResult{}, ctrlproto.Errorf(ctrlproto.CodeBadRequest, "%s", i18n.T("logs.tail: missing name"))
	}
	return ctrlproto.LogsTailResult{Lines: build.ReadLogTail(p.Kind, p.Name)}, nil
}
