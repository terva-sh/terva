package workspace

import (
	"terva.sh/terva/packages/agent/permissions"
	"terva.sh/terva/packages/core"
)

// workspaceBuiltinTools lists every built-in core.Tool defined directly inside
// package workspace (rather than packages/agent/tools) so their PermissionMeta
// registers once with packages/agent/permissions.
var workspaceBuiltinTools = []core.Tool{
	&goalTool{},
	&worldNoteTool{},
	&worldRevealTool{},
}

func init() {
	permissions.RegisterTools(workspaceBuiltinTools...)
}
