package ctrlproto

import "context"

// SandboxController toggles the workspace filesystem sandbox (/jail and
// /unjail) on the daemon host so local TUI and remote `terva attach` run the
// exact same confinement path.
type SandboxController interface {
	// Jail confines tool filesystem access to the workspace roots. When
	// p.Always is set, the daemon also drops any persisted unjail record for
	// its working directory.
	Jail(ctx context.Context, p SandboxJailParams) (SandboxJailResult, error)

	// Unjail lifts the workspace filesystem sandbox. When p.Always is set, the
	// daemon persists the unjail record for its working directory.
	Unjail(ctx context.Context, p SandboxUnjailParams) (SandboxUnjailResult, error)
}

// SandboxJailParams configures a control.jail call.
type SandboxJailParams struct {
	Always bool `json:"always,omitempty"`
}

// SandboxJailResult reports the workspace sandbox state after control.jail.
type SandboxJailResult struct {
	Jailed bool     `json:"jailed"`
	CWD    string   `json:"cwd,omitempty"`
	Roots  []string `json:"roots,omitempty"`
}

// SandboxUnjailParams configures a control.unjail call.
type SandboxUnjailParams struct {
	Always bool `json:"always,omitempty"`
}

// SandboxUnjailResult reports the workspace sandbox state after control.unjail.
type SandboxUnjailResult struct {
	Jailed bool   `json:"jailed"`
	CWD    string `json:"cwd,omitempty"`
}
