package ctrlproto

import "context"

// LogTailController reads the tail of a daemon-side extension or MCP stderr
// log file so the in-TUI log viewer works identically over `terva attach`.
type LogTailController interface {
	// ReadLogTail returns the tail lines of the requested log ("ext" or "mcp").
	ReadLogTail(ctx context.Context, p LogsTailParams) (LogsTailResult, error)
}

// LogsTailParams selects an extension ("ext") or MCP server ("mcp") log file.
type LogsTailParams struct {
	Kind string `json:"kind"`
	Name string `json:"name"`
}

// LogsTailResult returns the log tail lines read by the daemon.
type LogsTailResult struct {
	Lines []string `json:"lines,omitempty"`
}
