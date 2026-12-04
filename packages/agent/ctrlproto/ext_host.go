package ctrlproto

import "context"

// ExtensionsHostController exposes interactive extension-command invocation and
// live extension reload over ctrlproto so the TUI no longer needs a local
// ExtensionHost pointer.
type ExtensionsHostController interface {
	// InvokeExtensionCommand runs a named extension slash command on sess and
	// returns its structured response (open_panel, prompt, insert, display, or
	// noop). When Action is "open_panel", the daemon also mounts the panel on
	// its "ext:<owner>:<id>" surface so key/close events route over the wire.
	InvokeExtensionCommand(ctx context.Context, sess string, p ExtInvokeParams) (ExtInvokeResult, error)

	// ReloadExtensions stops and respawns sess's extensions and returns reload
	// counts and startup errors.
	ReloadExtensions(ctx context.Context, sess string) (ExtReloadResult, error)
}

// ExtInvokeParams identifies an extension slash command and its raw argument
// tail.
type ExtInvokeParams struct {
	Name string `json:"name"`
	Args string `json:"args,omitempty"`
}

// ExtPanelSpec describes a panel returned by an extension command.
type ExtPanelSpec struct {
	ID     string   `json:"id"`
	Title  string   `json:"title,omitempty"`
	Lines  []string `json:"lines,omitempty"`
	Footer string   `json:"footer,omitempty"`
}

// ExtInvokeResult mirrors extproto.CommandResponseFromExt for wire clients.
type ExtInvokeResult struct {
	Action    string        `json:"action,omitempty"`
	Owner     string        `json:"owner,omitempty"`
	Display   string        `json:"display,omitempty"`
	Insert    string        `json:"insert,omitempty"`
	Prompt    string        `json:"prompt,omitempty"`
	Error     string        `json:"error,omitempty"`
	OpenPanel *ExtPanelSpec `json:"open_panel,omitempty"`
}

// ExtReloadResult summarizes an extension reload on a session.
type ExtReloadResult struct {
	Stopped int      `json:"stopped"`
	Loaded  int      `json:"loaded"`
	Ready   int      `json:"ready"`
	Errors  []string `json:"errors,omitempty"`
}
