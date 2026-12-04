package ctrlproto

import "context"

// SkillsController exposes a session's discovered skill catalog and reload
// operations over ctrlproto so /skills, /skill <name>, /reload-skills, and
// skill tab-completions work identically locally and over `terva attach`.
type SkillsController interface {
	// ListSkills returns the session's current in-memory skill catalog without
	// rescanning disk.
	ListSkills(ctx context.Context, sess string) (SkillsListResult, error)

	// ReloadSkills rescans disk and swaps the session's live skill tool catalog
	// without rebuilding the system prompt (cache-safe).
	ReloadSkills(ctx context.Context, sess string) (SkillsReloadResult, error)

	// ReloadSkillsPrompt rescans disk, swaps the live catalog, and rebuilds the
	// system prompt when the model-visible skill manifest changed.
	ReloadSkillsPrompt(ctx context.Context, sess string) (SkillsReloadPromptResult, error)
}

// SkillEntry is the lossless wire representation of a discovered skill. On a
// winning entry, Shadowed holds the lower-tier skills it beat in ladder order.
type SkillEntry struct {
	Name                   string       `json:"name"`
	Namespace              string       `json:"namespace,omitempty"`
	Description            string       `json:"description,omitempty"`
	Body                   string       `json:"body,omitempty"`
	Path                   string       `json:"path,omitempty"`
	Source                 string       `json:"source,omitempty"`
	Project                bool         `json:"project,omitempty"`
	Pinned                 bool         `json:"pinned,omitempty"`
	Builtin                bool         `json:"builtin,omitempty"`
	DisableModelInvocation bool         `json:"disable_model_invocation,omitempty"`
	ArgumentHint           string       `json:"argument_hint,omitempty"`
	Shadowed               []SkillEntry `json:"shadowed,omitempty"`
}

// SkillsListResult carries the session's active skill catalog.
type SkillsListResult struct {
	Skills []SkillEntry `json:"skills,omitempty"`
}

// SkillsReloadResult carries the session's reloaded skill catalog.
type SkillsReloadResult struct {
	Skills []SkillEntry `json:"skills,omitempty"`
}

// SkillsReloadPromptResult reports the outcome of /reload-skills.
type SkillsReloadPromptResult struct {
	Available     int      `json:"available"`
	Added         []string `json:"added,omitempty"`
	Removed       []string `json:"removed,omitempty"`
	PromptRebuilt bool     `json:"prompt_rebuilt,omitempty"`
}
