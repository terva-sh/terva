// Package agent wires the provider, core, tools, auth, and modes into a CLI.
package config

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"terva.sh/terva/packages/agent/hooks"
	"terva.sh/terva/packages/agent/mcp"
	"terva.sh/terva/packages/auth"
	"terva.sh/terva/packages/envcompat"
	"terva.sh/terva/packages/filelock"
	"terva.sh/terva/packages/privfs"
)

// Config is the persisted user configuration.
type Config struct {
	Provider  string `json:"provider"`
	Model     string `json:"model"`
	Reasoning string `json:"reasoning"`
	// ReasoningSummary persists a human-readable summary of the model's
	// reasoning into the session record, so an unattended run can be reviewed
	// for WHY it acted and not only what it did. "auto" | "concise" |
	// "detailed"; the empty string is OFF.
	//
	// 🪤 A POINTER, and that is load-bearing. Off is encoded as "", so with a
	// plain string a default of "auto" would make off unselectable: the value
	// the operator picks to turn it off is the value that means "unset". nil is
	// "never chose" and takes DefaultReasoningSummary; a non-nil "" is a
	// deliberate off and is honoured. Read it through ReasoningSummaryMode.
	//
	// 🪤 It was once documented as "only the openai-codex path implements it;
	// other providers ignore it". That was never true of persistence. The
	// REQUEST flag is Codex-only, but this setting also gates what survives to
	// disk for every provider that sends thinking unbidden — Anthropic, Gemini,
	// and the chat backends. For Anthropic it decides whether the block is kept
	// at all, because a thinking block is sealed by a signature over its own
	// text and so cannot be blanked, only dropped (dropUnrecordableThinking).
	//
	// It puts the model's reasoning on disk: a summary of a turn spent reading
	// mail can quote that mail. Tool results in the same file already carry
	// comparable content, so this is not a new class of exposure. It defaults
	// ON because the thinking displays are worth little when the text they read
	// is discarded at the end of every turn.
	// See docs/models.md § Persisting reasoning summaries.
	ReasoningSummary *string `json:"reasoning_summary,omitempty"`
	// ShowReasoning displays the model's reasoning summary on its own line
	// while the turn runs, and records NOTHING: the text is blanked before the
	// message is persisted, so the session file is byte-identical to a run with
	// this off. That is the whole reason it is separate from ReasoningSummary
	// above — seeing the work and keeping the work are different decisions with
	// different costs, and only one of them is permanent.
	//
	// Off by default, because switching it on asks the provider for a summary
	// on every request where it was not asked before. Only the openai-codex and
	// google paths produce one today; other providers ignore it.
	ShowReasoning bool     `json:"show_reasoning,omitempty"`
	Temperature   *float32 `json:"temperature,omitempty"`
	// FavoriteModels are "provider/id" keys pinned to the top of the /model
	// picker (and surfaced as a cross-provider ★ Favorites view). Order is
	// not significant; membership is.
	FavoriteModels []string `json:"favorite_models,omitempty"`
	// HiddenModels are ordered visibility rules that keep models out of the
	// pickers — "provider/id" keys, "*" wildcards, and a "!" prefix to un-hide.
	// Unlike FavoriteModels, ORDER IS SIGNIFICANT: last match wins, so a broad
	// "openrouter/*" can be followed by the handful of rescues that survive it.
	// See modelvis.go for the grammar and for why hiding never touches the
	// catalogue itself.
	HiddenModels []string `json:"hidden_models,omitempty"`

	// AutoTitle, when true, has the web workspace generate a short session
	// title from the first exchange via a small one-shot model call, instead
	// of using the first line of the opening message. Off by default (nil/
	// false) so no extra tokens are spent unless asked. AutoTitleModel picks
	// the model for it ("provider/id"); empty means the session's own model.
	AutoTitle      *bool  `json:"auto_title,omitempty"`
	AutoTitleModel string `json:"auto_title_model,omitempty"`

	// Providers holds per-provider operator settings, keyed by terva provider
	// id ("openai-codex"). It TUNES a provider terva already knows, where
	// Endpoints below REGISTERS one that it does not.
	//
	// User layer only. These settings include client identity and credential
	// helper execution, which a cloned repository must not select.
	Providers map[string]ProviderSettings `json:"providers,omitempty"`

	// Endpoints are user-defined backends, each registered as its own provider
	// (the map key is the provider id) with its own /v1/models discovery and
	// row in the /model picker — the way to use several local/remote servers at
	// once instead of the single shared `openai-compatible` /
	// `anthropic-compatible` slots. Each entry's `api` field picks the wire it
	// speaks; absent means OpenAI Chat Completions. User layer only: a
	// project's .terva/config.json must never redirect the agent to an
	// arbitrary endpoint. Keys are NEVER stored here — use APIKeyEnv or
	// auth.json.
	Endpoints map[string]EndpointConfig `json:"endpoints,omitempty"`
	Theme     string                    `json:"theme"`

	// WebOIDC configures single sign-on for `terva web`. Nil (the default)
	// leaves the daemon on its existing auth modes.
	//
	// 🔑 USER LAYER ONLY, for the same reason Endpoints is: a project's
	// .terva/config.json naming an issuer would let repo-controlled bytes
	// choose who terva trusts to log in — the "project-scope launders trust"
	// category error, arriving through the front door.
	WebOIDC *WebOIDCConfig `json:"web_oidc,omitempty"`

	// Language selects the operator's UI language as a BCP-47 tag
	// ("fi", "pt-BR"). Empty or an "en"/"en-*" tag keeps the built-in
	// English. The TERVA_LANG env var takes precedence over this.
	// Translations load from terva's embedded catalog, overlaid by
	// $TERVA_HOME/locales/<lang>.json so an operator can tweak or complete
	// strings and contribute them back. User layer only — a cloned project
	// must never switch the UI language out from under the user.
	Language string `json:"language,omitempty"`

	// PersonaName overrides the agent's persona name — the name it
	// introduces itself by and the name shown in the welcome banner. Empty
	// means the default (DefaultPersonaName, "Mieli"). The TERVA_PERSONA_NAME
	// env var takes precedence over this. Setting it swaps only the identity
	// line; the rest of the system prompt (what terva means, the behaviour
	// guidance) is unchanged. For a fully custom identity, drop a SYSTEM.md
	// in $TERVA_HOME instead. User layer only.
	PersonaName string `json:"persona_name,omitempty"`

	// DefaultPersona names a persona — from $TERVA_HOME/personas/** or the
	// built-in crew — to load as the default identity when no --persona flag and
	// no $TERVA_HOME/persona.md are present. Empty means the built-in Mieli. This
	// is a name pointer, not prose: the persona's charter lives in its .md file,
	// so this does not bloat config.json. When both this and a $TERVA_HOME/
	// persona.md exist, the file wins (with a warning). User layer only.
	DefaultPersona string `json:"default_persona,omitempty"`

	// InlineImagesEnabled controls whether terva draws screenshots inline
	// when the terminal supports an image protocol. nil/missing means
	// auto (enabled when supported); false disables; true forces the
	// detected protocol when available.
	InlineImagesEnabled *bool `json:"inline_images_enabled,omitempty"`

	// Image configures image GENERATION (the generate_image tool) via a
	// registry of backends kept separate from the model catalog. Opt-in:
	// absent means off (no tool). See docs/proposals/archive/image-generation.md.
	Image *ImageConfig `json:"image,omitempty"`

	// NativeOutput configures NATIVE (in-protocol) image output — the model
	// drawing images inline in its own replies via the provider's built-in
	// image tool. Separate from Image (the generate_image tool). Opt-in:
	// absent/disabled means off. See docs/proposals/native-image-output.md.
	NativeOutput *NativeOutputConfig `json:"native_output,omitempty"`

	// AutoCompact selects where automatic transcript compaction may run:
	// "steps" (default; turn boundaries + between a turn's tool-loop
	// steps), "turns" (turn boundaries only — the pre-mid-turn behavior),
	// or "off" (never automatic; context-limit errors surface and the
	// user compacts by hand with /compact). Read live per check, so an
	// edit applies without restarting the session. Unknown values fall
	// back to "steps".
	AutoCompact string `json:"auto_compact,omitempty"`

	// AutoSwarmEnabled lets the main agent spawn background sub-agents
	// for parallel sub-tasks via a built-in swarm_spawn tool. Off by
	// default; nil/missing means disabled. Toggle from /settings.
	AutoSwarmEnabled *bool `json:"auto_swarm_enabled,omitempty"`

	// ExternalWorkersEnabled lets swarm_spawn dispatch a task to a NON-terva
	// coding agent (a "backend", e.g. Claude Code) instead of a native terva
	// sub-agent. Off by default; nil/missing means disabled. A separate gate from
	// AutoSwarmEnabled on purpose: turning on background sub-agents is one
	// decision, letting them be FOREIGN processes — which authenticate
	// themselves and run outside terva's policy — is a second, stronger one.
	// Read live per spawn, so an edit applies without restarting. Reviving a
	// worker already spawned (on resume) is NOT gated by this — disabling it
	// stops new foreign spawns, it does not strand ones already running.
	ExternalWorkersEnabled *bool `json:"external_workers_enabled,omitempty"`

	// TalkootEnabled turns on Talkoot, the persistent team of agents in
	// docs/proposals/talkoot.md. Off by default; nil/missing means disabled.
	// It lives on the user layer only, with no ProjectConfig counterpart,
	// because a roster names postures, drivers, and spend (decision 0022 rule
	// 3), and a cloned repository must not turn that on.
	TalkootEnabled *bool `json:"talkoot_enabled,omitempty"`

	// SessionExportEnabled lets `terva session export` copy transcripts out of
	// $TERVA_HOME unredacted. Off by default; nil/missing means disabled. User
	// layer only, with no ProjectConfig counterpart: an agent with bash could
	// otherwise put a raw transcript in its workspace without naming a
	// transcript path, and a cloned repository must not turn that on.
	// `terva session inspect` reads through session_inspect's redaction and
	// needs no key.
	SessionExportEnabled *bool `json:"session_export_enabled,omitempty"`

	// TalkootChat binds one chat connector's direct room to one talkoot, so a
	// person reaches the team's coordinator from a phone (decision 0029 rule
	// 18). Unset means no bridge. User layer only, with no ProjectConfig
	// counterpart, for the reason TalkootEnabled has none: the key lets a chat
	// account post to a team as a person, and a cloned repository must not
	// choose who that is.
	TalkootChat *TalkootChatConfig `json:"talkoot_chat,omitempty"`

	// TalkootWakes lets a talkoot member set a wake: one follow-up turn for
	// itself, inside work that a person started (decision 0029 rules 4 and
	// 9). Unset means no member can set one. User layer only, with no
	// ProjectConfig counterpart: the key lets a turn start with no new post
	// from a person, and a cloned repository must not turn that on.
	TalkootWakes *TalkootWakesConfig `json:"talkoot_wakes,omitempty"`

	// TalkootRoutines lets a talkoot member ask for a routine: a recurring
	// timer that a person approves from its card (decision 0029 rules 4 and
	// 5). Unset means no member can ask for one. The key also holds the
	// defaults of each kind of routine. User layer only, with no ProjectConfig
	// counterpart: a default is authority that the card does not show, and a
	// cloned repository must not set it.
	TalkootRoutines *TalkootRoutinesConfig `json:"talkoot_routines,omitempty"`

	// SessionWatchers lets a session that a daemon hosts set a watcher: a
	// command on a timer that starts a turn of the session when its output
	// changes (TKT-01M8JK186). Unset means the watch tool is absent. User
	// layer only, with no ProjectConfig counterpart: a watcher starts turns
	// that no person typed, and a cloned repository must not turn that on.
	SessionWatchers *SessionWatchersConfig `json:"session_watchers,omitempty"`

	// AutoSwarmNudge controls whether, when auto-swarm is enabled, the system
	// prompt carries the proactive-delegation guidance (the swarm addendum).
	// Independent of AutoSwarmEnabled: the tool availability is one toggle, the
	// nudge is another. Defaults ON (nil/missing = true) so enabling auto-swarm
	// behaves as before; set false to keep the tool but drop the nudge, letting
	// the model reach for it on its own. Applies to new sessions.
	AutoSwarmNudge *bool `json:"auto_swarm_nudge,omitempty"`

	// SwarmTiers maps a provider id to the concrete model ids used for the
	// swarm_spawn `tier` parameter (weak / medium / strong / cheap). It overrides the
	// built-in family guesses and, crucially, supplies tiers for providers
	// terva can't guess on its own (gateways like opencode-go, litellm,
	// openrouter), so `tier: weak` spawns a cheap sub-agent instead of falling
	// back to the full host model. User layer only — a project's config must
	// not redirect sub-agent model selection. Partial maps are fine: an unset
	// tier falls back to the built-in guess, then to the host model. Configure
	// and validate with `terva models tiers`.
	SwarmTiers map[string]TierConfig `json:"swarm_tiers,omitempty"`

	// SwarmDefaultTier is the tier that a swarm_spawn call resolves when it
	// names no tier, no model and no provider: weak, medium, strong or cheap.
	// Empty keeps the earlier rule, and such a spawn runs on the host model.
	//
	// 🔑 User layer only, for the reason SwarmTiers gives: a cloned repository
	// must not redirect which model a sub-agent runs on. ResolveConfig leaves
	// it out of the project overlay, and a test holds that.
	//
	// It ships absent. A default that moved every installed terva's sub-agents
	// to a weaker model on upgrade would change the quality of delegated work
	// before anyone measured it (docs/proposals/delegation-economy.md).
	SwarmDefaultTier string `json:"swarm_default_tier,omitempty"`

	// SwarmPosture chooses the swarm addendum of a new session: "parallel",
	// the default, keeps AutoSwarmSystemAddendum, and "orchestrator" replaces
	// it with the text that tells a strong host to hand routine work to cheap
	// sub-agents. "delegate" replaces it with a directive to plan first and
	// hand the reading and the edits to sub-agents, and a spawn with no tier
	// and no valid swarm_default_tier then takes cheap. It acts only while auto_swarm_enabled and auto_swarm_nudge
	// are both on. A change applies to new sessions, because the addendum is
	// part of the cached system prompt.
	//
	// 🔑 User layer only: the posture changes how much a session spends
	// through sub-agents, and a cloned repository must not decide that.
	SwarmPosture string `json:"swarm_posture,omitempty"`

	// SwarmStepUp moves a sub-agent that failed to the next rung of its
	// ladder, once, and resumes it on its session and its worktree. It acts
	// on a failed turn and on a report that does not match its schema. Off by
	// default.
	//
	// 🔑 User layer only: a step raises what a session spends, and a cloned
	// repository must not decide that. The step reads the effective config,
	// so a test holds the key out of the project overlay.
	SwarmStepUp bool `json:"swarm_step_up,omitempty"`

	// Escalation configures rung 3 of the stuck-loop hatch (docs/plans/
	// stuck-loop-escalation-rung3.md): the stronger model the harness offers to
	// switch to when a tool loop persists past the detector's nudge. With no
	// Target the feature is inert — the detector still nudges, nothing escalates.
	// User layer only, like SwarmTiers.
	Escalation *EscalationConfig `json:"escalation,omitempty"`

	// Advisor names a stronger model that the host model can consult through
	// the `advisor` tool (docs/proposals/delegation-economy.md, stage 5). With
	// no provider and model the tool is not registered, and nothing changes.
	//
	// 🔑 User layer only. A call sends the conversation to the advisor's
	// provider, and a cloned repository must not choose where a transcript
	// goes. ResolveConfig leaves the block out of the project overlay, and a
	// test holds that.
	Advisor *AdvisorConfig `json:"advisor,omitempty"`

	// StageOutputCaps sets the answer room of each Stage writing tool, in
	// output tokens. User layer only, with no ProjectConfig twin: a cap is
	// spend, and a cloned repository must not raise it. Read it through
	// StageOutputCap, which turns an unset or out-of-range value into 0.
	StageOutputCaps *StageOutputCaps `json:"stage_output_caps,omitempty"`

	// StageSuggestModel pins the model Stage's Suggest drafts with, in every
	// chat whose card pins none. User layer only, like StageOutputCaps: a
	// cloned repository must not choose where drafts spend.
	StageSuggestModel *ModelPin `json:"stage_suggest_model,omitempty"`

	// Raati configures the deliberation primitive: the opt-in
	// raati_convene agent tool and the level-2 seat bindings. User
	// layer only, for the same reason as SwarmTiers.
	Raati RaatiConfig `json:"raati,omitzero"`

	// Classifier configures the screening classifier that answers tool-call
	// approvals which would otherwise prompt (see permission.ClassifierMode and
	// docs/permissions.md). Off unless the operator turns it on.
	//
	// User layer ONLY, and here that is a security property rather than a
	// convention: `approve` mode lets a model permit tool calls on the
	// operator's behalf, so a cloned repository being able to switch it on
	// would be a remote-code-execution foothold dressed as a preference.
	// ResolveConfig is an allowlist — it copies the user config and then
	// overrides only named fields — so this stays user-only by construction
	// as long as nobody adds it there. TestProjectConfigCannotEnableClassifier
	// holds that.
	Classifier ClassifierConfig `json:"classifier,omitzero"`

	// SwarmWorktrees opts swarm sub-agents into per-agent git worktrees
	// instead of sharing the host's working tree. Off by default;
	// nil/missing means disabled. When on, each spawned agent leases an
	// isolated worktree from the built-in worktree engine
	// (packages/agent/worktree). On completion the worktree is reclaimed
	// when it holds nothing, and kept — claim released, not removed — when
	// it holds uncommitted changes or commits that exist nowhere else, so
	// anything unique survives for review/merge. Needs the host cwd to be a
	// git repository; outside one, spawning a sub-agent fails loudly. The
	// --swarm-worktrees flag overrides this for a single run.
	SwarmWorktrees *bool `json:"swarm_worktrees,omitempty"`

	// SwarmRetentionDays is how long a finished swarm agent's record stays in
	// the live tree before the retention sweep archives it. nil/missing means
	// DefaultSwarmRetentionDays. Zero or negative turns the sweep off.
	//
	// The sweep only ever archives, and only an agent in a terminal state. It
	// never removes a record and never touches a running or pending agent,
	// whatever its quiet time. swarm.RetentionFloor is a hard lower bound that
	// this key cannot lower, so a small value cannot reach an agent that
	// finished minutes ago.
	//
	// Days rather than a duration string because the value a person wants here
	// is "about a week" or "about a month", and a unit they cannot mistype is
	// worth more than a precision nobody uses.
	SwarmRetentionDays *int `json:"swarm_retention_days,omitempty"`

	// SwarmStallMinutes is how long every open sub-agent of a batch must send
	// no event before the session reports the batch anyway. nil/missing means
	// DefaultSwarmStallMinutes. Zero or negative turns the report off, and a
	// batch then waits for every entry, as it did before the key existed.
	//
	// The report never stops a sub-agent. Silence cannot tell a wedged tool
	// from a long build, so stopping one stays a person's decision.
	SwarmStallMinutes *int `json:"swarm_stall_minutes,omitempty"`

	// SwarmIdleReapMinutes is how long a sub-agent may wait on its inbox after
	// its task ended before terva stops it. nil/missing, zero or negative
	// leaves it off, which is the default. The stop goes through the inbox
	// shutdown and keeps the record, so a person can resume the agent. An
	// agent in the middle of a task is never stopped, however quiet.
	//
	// User layer only. ProjectConfig does not carry it, because it stops
	// processes and a cloned repository must not decide that.
	SwarmIdleReapMinutes *int `json:"swarm_idle_reap_minutes,omitempty"`

	// GoalChecks names check commands a person can give a goal with
	// `/goal ... --check @name`, such as {"ci": "just ci"}. The goal driver
	// runs the command after each turn, so it decides what runs in a loop.
	//
	// User layer only. ProjectConfig does not carry it, because a cloned
	// repository must not choose a command that a goal runs on every attempt
	// (docs/proposals/goal-driver.md).
	GoalChecks map[string]string `json:"goal_checks,omitempty"`

	// GoalCheckTimeout bounds one run of a goal's check command, as a Go
	// duration such as "10m". Empty means DefaultGoalCheckTimeout. A check
	// reports the current state and returns, so the bound covers a check
	// that does the work itself, not one that waits on CI.
	//
	// User layer only, for the same reason as GoalChecks.
	GoalCheckTimeout string `json:"goal_check_timeout,omitempty"`

	// RecursiveFileSuggest controls the @-mention file picker. nil/missing
	// or true fuzzy-searches the whole project tree below the working
	// directory — the default, matching the web composer's @-stage; false
	// opts back into directory-by-directory browsing. Toggle from
	// /settings.
	RecursiveFileSuggest *bool `json:"recursive_file_suggest,omitempty"`

	// RespectGitignore controls whether the @-mention file picker hides
	// files and directories matched by the project's root .gitignore (in
	// both flat and recursive modes). nil/missing means the default,
	// which is on; false shows ignored entries. Toggle from /settings.
	RespectGitignore *bool `json:"respect_gitignore,omitempty"`

	// StatusLine customizes the TUI status bar's segment layout. Rows is
	// an ordered list of rows, each an ordered list of segment IDs (cwd,
	// git, model, thinking, tokens, cost, context, usage, tags, bridge,
	// ext); unknown IDs are skipped, and nil/empty falls back to the
	// per-mode defaults. User layer only — deliberately absent from
	// ProjectConfig, same rule as Hooks: a cloned repo must never steer
	// what the status bar shows (or, later, run a status-line script).
	StatusLine *StatusLineConfig `json:"status_line,omitempty"`

	// Lore enables the lore keyed-context primitive: authored, file-backed
	// entries injected into the model's context when they are
	// keyword-relevant (the general form of a character-card lorebook).
	// nil/missing means the default, which is on; false disables all lore
	// discovery + injection for this user. The --no-lore flag disables it
	// for a single run. User layer only.
	Lore *bool `json:"lore,omitempty"`

	// Tickets enables the ticket_* tools wherever a .tickets store
	// governs the session cwd, and the ticket guidance addendum with them.
	// nil/missing means the default, which is on; false drops both for this
	// user. The --no-ticket flag does the same for a single run, and a
	// project may also set false (restrict-only; see ProjectConfig.Tickets).
	// The `terva ticket` command is unaffected by all three.
	Tickets *bool `json:"tickets,omitempty"`

	// TicketStores names ticket stores that live outside the workspace, each
	// entry a short name and a filesystem path. The workspace store needs no
	// entry: it is discovered from the session cwd and always available under
	// the name "workspace". ticket_store switches the active store for a
	// session, and the other ticket tools follow the most recent selection.
	//
	// User layer only, and here that is a security property rather than a
	// convention. An entry names a directory outside the jail that the ticket
	// tools may write, so a cloned repository able to set it would choose
	// where an agent writes. ProjectConfig carries no counterpart key and
	// ResolveConfig names no override, so this stays user-only by
	// construction as long as nobody adds it to either.
	// TestTicketStoresIsUserLayerOnly holds that.
	//
	// Empty, the default, leaves the ticket tools exactly as they were: they
	// discover the workspace store and reach nothing else. A write to a store
	// named here stays workspace-mutation, because the act is unchanged and
	// only its destination differs. See docs/permissions.md.
	TicketStores map[string]string `json:"ticket_stores,omitempty"`

	// UserName is what a character card's {{user}} macro resolves to — the name
	// the user would like the character to address them by in chat/play. It is a
	// GLOBAL user-identity preference: it resolves from the user's global config
	// even under project-scoping (see GlobalUserPreferences) and is written there
	// (SetGlobalUserName), so it is set once and reused across projects rather
	// than saved into a repo. The --as flag overrides it for a single run; a
	// trusted project may override it via ProjectConfig.UserName; the ultimate
	// fallback is the literal "User".
	UserName string `json:"user_name,omitempty"`

	// TicketActor is the actor id ticket_init records in a NEW .tickets store's
	// config.yml, so the choice is made once per machine and reused in the next
	// repository. The literal TicketActorNone means the user chose to leave the
	// store's actor list empty; empty/missing means nobody has been asked yet,
	// and ticket_init asks.
	//
	// A user-identity preference like UserName, and global for the same reason:
	// it resolves from and writes to the user's global config even under
	// project-scoping (GlobalUserPrefs, SetGlobalTicketActor). It carries no
	// capability, and the project layer never sets it, because a cloned
	// repository must not choose who its writes are attributed to.
	//
	// The value matters more than it looks. git-ticket falls back to the first
	// actor in config.yml when a command names none, so whoever is seeded here
	// signs every later flag-less write in that store.
	TicketActor string `json:"ticket_actor,omitempty"`

	// LastChangelogShown is the version whose release-notes
	// dialog the user has already seen. When the running binary's
	// version differs, the next interactive run shows the
	// changelog (fetched from the GitHub release page) once and
	// updates this field. Empty means "never shown".
	LastChangelogShown string `json:"last_changelog_shown,omitempty"`

	// ContextFiles are startup context files injected into the system
	// prompt, in order. This is the user-scope default; a project's
	// .terva/config.json overrides it (nearest-wins). Paths may be
	// relative (resolved against the config file's directory) or
	// absolute. See ResolveConfig / readStartupContextFiles.
	ContextFiles []string `json:"context_files,omitempty"`

	// AlwaysOnSkills names the skills whose BODY terva pins into the
	// system prompt at session build, instead of only their description
	// joining the manifest. It is user-scope only: a project's
	// .terva/config.json cannot set it, because a pinned body enters the
	// prompt with no model decision in front of it, and a cloned repo
	// controls the project layer.
	//
	// The pointer carries the meaning, so do not simplify it to []string.
	// nil means the operator has no opinion, and the build layer falls back
	// to skills.DefaultAlwaysOn. An explicit [] means pin nothing, which is
	// how an operator turns the shipped default off. A plain slice cannot
	// tell those apart, and the refactor would silently switch the default
	// back on for everyone who opted out.
	//
	// A pinned body costs roughly 1400 tokens in every request of every
	// session. See docs/proposals/always-on-skills.md.
	AlwaysOnSkills *[]string `json:"always_on_skills,omitempty"`

	// DisableContextExtensions lists extensions whose context
	// contributions (register_context + context cards) the host ignores,
	// even though their tools, commands, and panels keep working.
	// Installing an extension is consent to run it; this opts a noisy or
	// untrusted extension out of injecting into the MODEL's context. A
	// project's .terva/config.json may add to this list (restrict-only,
	// union with the user layer) so a directory can run terva with a
	// different context posture. See docs/permissions.md.
	DisableContextExtensions []string `json:"disable_context_extensions,omitempty"`

	// DisableExtensions lists extensions that must NOT be loaded at all
	// (by manifest name) — they are never spawned, so their tools,
	// commands, panels, and context never appear. Stronger than
	// DisableContextExtensions (which loads the extension but suppresses
	// only its model context). A project's .terva/config.json may add to
	// this list (restrict-only, union with the user layer): a directory
	// can reject an extension entirely (e.g. a repo that doesn't want
	// terva-tasks running), but can never re-enable one the user
	// disabled. See docs/extensions.md.
	DisableExtensions []string `json:"disable_extensions,omitempty"`

	// ExtensionHelloTimeout overrides, in SECONDS, how long terva waits for an
	// extension's first `hello` frame before killing the process group and
	// skipping it for the run. 0 uses extdriver.DefaultHelloTimeout (10s).
	//
	// Raise it when a launcher builds its extension before exec'ing it and that
	// build genuinely needs longer than the default — a cold Rust build, a
	// machine with an empty module cache. The extension cannot ask for the time
	// itself: the thing that would ask is the artifact still being compiled, so
	// the operator has to say it instead. Prebuilding is the better answer
	// wherever it's available; this is the escape hatch for where it isn't.
	//
	// User-level only, deliberately: it describes the machine's toolchain
	// speed, not a repository, and a project must not be able to make terva sit
	// longer on its own extensions. See docs/extensions.md.
	ExtensionHelloTimeout int `json:"extension_hello_timeout,omitempty"`

	// LazyTools enables lazy tool visibility (retro H2·b): only the core group
	// of built-in coding tools plus LazyToolActive groups are advertised to the
	// model; every other extension/MCP group starts hidden (still callable and
	// still permission-gated) and is offered through a one-line capability note,
	// so the model brings a group in with activate_tools only when it needs it —
	// trimming the tool schemas that otherwise fill context every turn.
	//
	// nil/missing means the default, which is ON since 2026-08-01; false opts
	// out. A user-level preference (not project-overridable).
	//
	// It shipped off by default because flipping it was unsafe: hiding engaged
	// even where activate_tools was not registered, so a chat/play/--no-tools
	// session could hide extension and world tools with no reveal path. That is
	// fixed — lazyVisibilityEngages keys the hiding on the reveal path's own
	// registration — so the default is now the one the feature was built for.
	//
	// A session with nothing beyond the core group is unaffected: there is
	// nothing to hide, and lazy mode is a no-op. Read it through LazyToolsOn(),
	// never directly, so the default lives in exactly one place.
	// See docs/proposals/lazy-tool-visibility.md.
	LazyTools *bool `json:"lazy_tools,omitempty"`

	// WebStage mounts the Stage immersive chat/play surface at /stage/ (and
	// advertises it in the hello) when `terva web` starts — the config-file twin
	// of the --web-stage flag, so a deployment enables Stage without a launch
	// flag. Off by default (Stage is opt-in until it stabilizes); the flag OR this
	// knob turns it on. Read once at web-server start, so a Settings toggle takes
	// effect on the next launch (the /stage/ route is mounted at startup).
	WebStage bool `json:"web_stage,omitempty"`

	// NextStepSuggestions offers a suggested next line in the composer after the
	// agent replies and the user has been quiet for a moment
	// (docs/proposals/idle-suggestions.md). Off by default, and the default is
	// the point rather than caution: it spends one extra completion per reply
	// the user is idle after, so a user who never asked for it never pays for
	// it.
	//
	// It governs the AUTOMATIC offer only. /nextstep asks for one whether this
	// is on or off, which follows from what the default is for: the reason to
	// keep this off is that terva should not spend money unbidden, and a typed
	// command is not unbidden.
	//
	// Client-side — the trigger, the composer and the offer are all in the
	// frontend — so it is a plain config bool rather than an engine feature,
	// which would imply it reshapes the agent loop.
	NextStepSuggestions bool `json:"next_step_suggestions,omitempty"`

	// LazyToolActive lists capability groups to advertise from the start when
	// LazyTools is on (beyond the always-on core group), by extension name or
	// "mcp:<server>". Everything else stays hidden until the model activates it.
	LazyToolActive []string `json:"lazy_tool_active,omitempty"`

	// EngineFeatures holds per-feature overrides for the runtime-toggleable
	// loop behaviors build.EngineFeatures declares, keyed by feature id —
	// e.g. {"activation_continuation": false}. An absent id means the
	// feature's default (activation_continuation defaults ON). Managed by the
	// settings surface; hand-editable here for headless runs.
	EngineFeatures map[string]bool `json:"engine_features,omitempty"`

	// Extensions holds per-extension configuration values, keyed by
	// extension name and then by the config field keys the extension
	// declares in its manifest `config` schema. The /extensions config
	// dialog writes here; the resolved values (manifest defaults overlaid
	// with these) are delivered to the extension over the wire. User layer
	// ONLY — a project's .terva/config.json may disable an extension but
	// never SET its values (a value is an escalation, not a restriction).
	// Secret values are stored PLAINTEXT here (user-scoped); the UI masks
	// them, the host never logs them. See extdialog.go / docs/extensions.md.
	Extensions map[string]map[string]json.RawMessage `json:"extensions,omitempty"`

	// DisableCorePackOffer suppresses the one-time first-run prompt that
	// offers to install the built-in core extension pack when no
	// extensions are present. For fleet/automation provisioning that sets
	// extensions up out of band; the prompt is also self-limiting (it
	// asks at most once and never on a non-TTY). User layer only. See
	// docs/plans/archive/extension-packs.md.
	DisableCorePackOffer bool `json:"disable_core_pack_offer,omitempty"`

	// PackRegistries names extension-pack registries that the pack fetcher
	// may reach even when they resolve to a private address. Naming a
	// registry here IS the trust decision. `terva ext pack install <url>`
	// still supplies the path beneath it, the same shape as an MCP server
	// whose config names a host and whose transport then requests paths
	// under it. Only the host of each entry is used, because the host is
	// the part of a URL that decides what the guard may dial.
	//
	// User layer only, and here that is a security property rather than a
	// convention: an entry exempts its host from the egress guard's address
	// policy, so a cloned repository able to set it would hand a project the
	// private network. ProjectConfig carries no counterpart key and
	// ResolveConfig names no override, so this stays user-only by
	// construction as long as nobody adds it to either.
	// TestPackRegistriesIsUserLayerOnly holds that.
	//
	// Empty, the default, leaves the pack fetcher exactly as it was: every
	// loopback, private, link-local and metadata target refused. See
	// docs/extensions.md.
	PackRegistries []string `json:"pack_registries,omitempty"`

	// Approval is the default approval mode (plan / ask / auto-edit /
	// yolo) when no --approval / --no-yolo flag is given. Empty means
	// yolo, the historical default. See docs/permissions.md.
	Approval string `json:"approval,omitempty"`

	// Permissions are ordered tool-permission rules, first match
	// wins, evaluated after any project rules. The user layer is
	// trusted: allow, deny, and ask are all valid decisions here.
	Permissions []PermissionRuleConfig `json:"permissions,omitempty"`

	// Hooks configures pre/post tool-use hook programs. User config
	// only — a project must never be able to run code on session
	// start (see packages/agent/hooks and docs/hooks.md).
	Hooks *hooks.Config `json:"hooks,omitempty"`

	// MCP configures Model Context Protocol servers (stdio). The user
	// layer is trusted, so its servers always start. A project's
	// .terva/config.json MAY also declare MCP servers, but ONLY when the
	// workspace is trusted (Workspace Trust Phase 6): a project-scoped MCP
	// server is a subprocess spawn, so an UNtrusted cloned repo's servers
	// are never started. When trusted, the project's servers merge with
	// the user's — the user wins on a name collision; a trusted project
	// may only ADD servers, never replace a user-defined one (see
	// MergeMCPConfigs and docs/plans/workspace-trust.md). See docs/mcp.md.
	MCP *mcp.Config `json:"mcp,omitempty"`

	// DisableMCP lists MCP server names that must NOT be started, by the
	// name they carry under mcp.servers. It is the enable/disable surface
	// the /mcp dialog writes to: there is no per-server manifest, so
	// "enabled" simply means "absent from this list". A project's
	// .terva/config.json may add to this list (restrict-only, union with
	// the user layer) — honored even when the workspace is untrusted,
	// since refusing to spawn a server is always safe. See mcpdialog.go.
	DisableMCP []string `json:"disable_mcp,omitempty"`

	// Secrets configures encryption of secret material at rest. Written by
	// `terva secret init`; user layer only. See config/secrets.go and
	// docs/proposals/secrets-at-rest.md.
	Secrets *SecretsConfig `json:"secrets,omitempty"`
}

// ProviderSettings are the operator's settings for one provider (the provider
// id is the map key in Config.Providers).
type ProviderSettings struct {
	// AWSCLICredentials lets Bedrock resolve AWS_PROFILE through the AWS CLI.
	// It is off by default. The CLI may execute the profile's credential_process.
	AWSCLICredentials bool `json:"aws_cli_credentials,omitempty"`

	// ClientIdentity selects the name terva presents on this provider's wire.
	// Empty is the default and means terva identifies itself. "native" means
	// terva presents that provider's own first-party CLI identity instead.
	//
	// Only openai-codex implements this today. There "native" sends
	// `originator: codex_cli_rs` with a user-agent carrying a probed Codex CLI
	// version, in place of terva's own two values.
	//
	// Know two things before switching it on. It is impersonation: a third
	// party is told that a different client is calling. And it has NO measured
	// benefit. terva's own header decomposition scored originator and
	// user-agent at 1/4 each against a 0/4 baseline, while the session-id
	// header terva already sends carried the whole effect. The setting exists
	// because an operator asked to be able to try it against a cache cliff
	// that costs real money, and not because it is known to work.
	//
	// A keyword and not a literal header value, so this cannot become a
	// free-form header injection point. An unrecognized word keeps the
	// default.
	ClientIdentity string `json:"client_identity,omitempty"`

	// ActivationContinuation scopes the engine feature of the same name to this
	// provider. Empty is the default and inherits the global
	// `engine_features.activation_continuation`. "on" and "off" override it for
	// sessions running on this provider.
	//
	// What it buys, stated exactly: activating a tool group invalidates the
	// prompt prefix from the tools rung down, so the next dispatch re-prefills
	// at full price. Continuation makes that dispatch happen immediately,
	// because the gate fires at the model's natural stop. Turning it off defers
	// the re-prefill to the user's next message, and a user who redirects
	// instead of continuing never pays it on that prefix.
	//
	// That is a bounded saving of at most one dispatch per activation. It is
	// NOT a remedy for the sustained cache collapse, and it must not be sold as
	// one. The corpus sweep on TKT-01M29HFZEX (n=56) found activate_tools is a
	// marker and not the cause: 31 of 49 cliff opens have no activation to
	// account for them.
	//
	// A keyword and not a bool, so an unset provider is distinguishable from one
	// set to false. An unrecognized word inherits the global.
	ActivationContinuation string `json:"activation_continuation,omitempty"`
}

// TalkootChatConfig is the talkoot_chat key: which talkoot a chat connector's
// direct room serves, and who the owner is in that team's room.
type TalkootChatConfig struct {
	// Talkoot is the team's id, the directory name under $TERVA_HOME/talkoot.
	Talkoot string `json:"talkoot"`
	// Connector names a configured chat connector, as `terva bot setup
	// --connector` knows it. Empty means the default connector.
	Connector string `json:"connector,omitempty"`
	// Person is the name the owner's posts carry in the room, the same name
	// the Talkoot app asks for.
	Person string `json:"person"`
	// Brief holds the times of day at which the bridge sends the updates it
	// held, such as "07:30". With none, they go out when the owner next
	// writes.
	Brief []string `json:"brief,omitempty"`
	// Quiet is the range in which the bridge holds everything except a
	// question and a reply, such as "22:00-07:00".
	Quiet string `json:"quiet,omitempty"`
	// Grants lets the person approve a routine or a roster proposal from
	// the chat (decision 0029 rules 20 and 21). It is off by default, and
	// only this user-layer key turns it on. Even then, the host counts an
	// approval only from a device that the connector verified.
	Grants bool `json:"grants,omitempty"`
}

// TalkootWakesConfig is the talkoot_wakes key: the two caps on the wakes that
// a talkoot member sets for itself.
type TalkootWakesConfig struct {
	// PerMember is how many wakes one member may have open at a time. Wakes
	// are off below 1.
	PerMember int `json:"per_member"`
	// MaxDelay is the longest delay a wake may have, as a Go duration such
	// as "90m" or "24h". Empty means 24h.
	MaxDelay string `json:"max_delay,omitempty"`
}

// SessionWatchersConfig is the session_watchers key: how many watchers one
// session may hold, and the most turns and spend one watcher may start in a
// day. A watcher may ask for lower caps, and never for higher ones.
type SessionWatchersConfig struct {
	// PerSession is how many watchers one session may hold, the paused ones
	// included. Watchers are off below 1.
	PerSession int `json:"per_session"`
	// TurnsPerDay caps the turns that one watcher starts in a day. Zero
	// means the default of 6.
	TurnsPerDay int `json:"turns_per_day,omitempty"`
	// SpendUSDPerDay caps what the turns of one watcher spend in a day.
	// Zero means the default of 1 dollar.
	SpendUSDPerDay float64 `json:"spend_usd_per_day,omitempty"`
}

// TalkootRoutinesConfig is the talkoot_routines key.
type TalkootRoutinesConfig struct {
	// Max is how many routines one talkoot may hold, the paused ones
	// included. Routines are off below 1.
	Max int `json:"max"`
	// Kinds holds the defaults of each kind of routine: watcher, brief and
	// task. A kind or a field that is left out takes the built-in default.
	Kinds map[string]TalkootRoutineKindConfig `json:"kinds,omitempty"`
	// QuestionWait is how long a question or an approval waits for a person
	// in a chain that a routine began, as a Go duration such as "90m" or
	// "8h". Empty means 4h. After it the chain ends (decision 0029 rule 12).
	QuestionWait string `json:"question_wait,omitempty"`
	// MergeCommands are patterns for a command that merges, beside the ones
	// that terva knows. A chain that no person began is refused a command
	// that one of them matches (decision 0029 rule 15). Each is an RE2
	// pattern, tried against the whole line and against each command in it.
	MergeCommands []string `json:"merge_commands,omitempty"`
	// ProtectedBranches are branches that such a chain may not push to,
	// beside main, master, trunk and each remote's default branch. A name
	// may hold the wildcards of a shell, as in "release/*".
	ProtectedBranches []string `json:"protected_branches,omitempty"`
	// ReviewCommands are patterns for a command that asks for a model
	// review. Each one that a chain of a routine runs counts against the
	// routine's reviews for one day (decision 0029 rule 17). Each is an RE2
	// pattern, tried against each command of a line. With none, nothing
	// counts, and a routine's limit on reviews binds nothing.
	ReviewCommands []string `json:"review_commands,omitempty"`
}

// TalkootRoutineKindConfig holds the defaults of one kind of routine. A nil
// field takes the built-in default.
type TalkootRoutineKindConfig struct {
	EndAfterRuns   *int     `json:"end_after_runs,omitempty"`
	EndAfterDays   *int     `json:"end_after_days,omitempty"`
	SpendUSDPerDay *float64 `json:"spend_usd_per_day,omitempty"`
	ReviewsPerDay  *int     `json:"reviews_per_day,omitempty"`
	FollowUps      *int     `json:"follow_ups,omitempty"`
	CatchUp        *bool    `json:"catch_up,omitempty"`
}

// EndpointConfig defines one user-supplied backend. The provider id is the map
// key in Config.Endpoints. The API key is NEVER stored here: leave it unset for
// keyless local servers, set APIKeyEnv to read it from the environment, or
// store it in auth.json under the endpoint name.
type EndpointConfig struct {
	BaseURL       string `json:"baseUrl"`                 // required, e.g. http://box:8000/v1
	APIKeyEnv     string `json:"apiKeyEnv,omitempty"`     // env var holding the key (optional)
	ContextWindow int    `json:"contextWindow,omitempty"` // default ctx for models lacking a hint
	// ModelDiscovery selects read-only native metadata: "lmstudio" or "llamacpp".
	// Empty selects the generic model list. This does not change the inference wire.
	ModelDiscovery string `json:"modelDiscovery,omitempty"`

	// API names the wire this endpoint speaks: "openai" (Chat Completions) or
	// "anthropic" (Messages). Empty means "openai".
	//
	// The default is load-bearing, not laziness. Every endpoint written before
	// this field existed speaks Chat Completions, and they are the operator's
	// own config file — so the absent value has to keep meaning exactly what it
	// meant when they wrote it. A required field here would have broken every
	// existing endpoint on upgrade.
	API string `json:"api,omitempty"`

	// The Anthropic wire settings, all ignored unless API is "anthropic".
	//
	// Each is here because a real class of Messages-compatible server fails
	// every turn without it, with an error that names none of them: a gateway
	// pinned to a different anthropic-version, one that needs a beta opted into,
	// one that wants the key as a Bearer token rather than x-api-key, and one
	// that validates the request body strictly and rejects cache_control.
	AnthropicVersion string `json:"anthropicVersion,omitempty"`
	AnthropicBeta    string `json:"anthropicBeta,omitempty"`
	AuthStyle        string `json:"authStyle,omitempty"` // "" | "x-api-key" | "bearer"
	DisableCaching   bool   `json:"disableCaching,omitempty"`
}

// EndpointAPIAnthropic is the EndpointConfig.API value selecting the Anthropic
// Messages wire. Anything else — including the empty string every pre-existing
// endpoint carries — is the OpenAI Chat Completions wire.
const EndpointAPIAnthropic = "anthropic"

// IsAnthropic reports whether this endpoint speaks the Anthropic Messages API.
//
// The ONE place the discriminator is read. Registration, discovery, the login
// probe, and resolve all ask this rather than comparing the string themselves —
// four sites that would each have had to decide for themselves what an empty
// value, or "Anthropic", or "anthropic-messages" means.
func (e EndpointConfig) IsAnthropic() bool {
	return strings.EqualFold(strings.TrimSpace(e.API), EndpointAPIAnthropic)
}

// TierConfig pins the weak/medium/strong swarm sub-agent models for one
// provider (the provider id is the map key in Config.SwarmTiers). Any rung
// may be empty, in which case that tier falls back to terva's built-in
// family guess for the provider, then to the host model. The ids should be
// real models in that provider's catalog; `terva models tiers` validates
// them and shows what each tier currently resolves to.
type TierConfig struct {
	Weak   TierRung `json:"weak,omitzero"`
	Medium TierRung `json:"medium,omitzero"`
	Strong TierRung `json:"strong,omitzero"`
	// Cheap is the COST tier, and it sits outside the weak→strong ordering
	// above rather than below it. Those three say how capable a sub-agent
	// should be, which on a recent model series is mostly a question of how
	// hard the largest model thinks — so none of them answers "keep this
	// cheap". A `cheap` spawn is never capped to the host's strength either:
	// the cap stops a weak host reaching for a STRONGER child, and reaching
	// for a cheaper one is not that.
	Cheap TierRung `json:"cheap,omitzero"`
}

// Rungs returns the ladder keyed by rung name.
//
// The struct above has a field per rung rather than a map, for a stable JSON
// schema and per-field docs — so something has to turn a rung's NAME back into
// its field, and this is the one place that does. Readers that spelled the
// mapping out themselves are how `cheap` overrides were silently dropped:
// build.SwarmTierMap listed weak/medium/strong inline, so a user who pinned
// only a cheap rung had it discarded before it ever reached the resolver, with
// the built-in cheap pick still resolving underneath and making the output look
// correct. That is not a display bug, and a hardcoded list cannot be trusted
// not to repeat it — TestTierConfigCoversEveryLadderRung holds this map to the
// ladder tools actually defines.
func (t TierConfig) Rungs() map[string]TierRung {
	return map[string]TierRung{
		"weak":   t.Weak,
		"medium": t.Medium,
		"strong": t.Strong,
		"cheap":  t.Cheap,
	}
}

// TierRung is one rung of a ladder: which model, and how hard it thinks.
//
// Two wire shapes, because most rungs only ever wanted the first:
//
//	"weak": "gpt-5-nano"
//	"weak": { "model": "k3", "reasoning": "off" }
//
// The object form exists for the providers that ship one good model and no
// cheap sibling — DeepSeek and Kimi in the built-in table, and most gateways.
// "K3 with thinking off" and "K3 at high" really are different amounts of
// compute for different money, and before this a ladder could not say so: a
// rung was a model id, and three rungs on one id resolved to three identical
// children.
//
// Reasoning is a level string (off | minimum | low | medium | high | maximum),
// the same vocabulary as --reasoning, which is where it ends up. Empty leaves
// the effort to the child, exactly as before.
//
// Provider puts the rung on another provider, such as a DeepSeek model on a
// Kimi ladder. Empty means the host provider. A rung on another provider sends
// the task and the files to a second vendor, which is one more reason the
// ladder is read from the user layer alone.
type TierRung struct {
	Provider  string `json:"provider,omitempty"`
	Model     string `json:"model,omitempty"`
	Reasoning string `json:"reasoning,omitempty"`
}

// DefaultReasoningSummary is the mode a config that has never carried the key
// resolves to. It is ON: the thinking displays (the TUI block, ctrl+r, the web
// disclosure, the copy picker's think parts) all read persisted text, and with
// recording off they have nothing to show once the turn ends.
const DefaultReasoningSummary = "auto"

// ReasoningSummaryMode resolves the setting to the mode that should apply.
//
// nil means the operator never chose, and takes the default. A non-nil "" is a
// deliberate off and is honoured. The distinction cannot be made from the field
// alone, which is why it is a pointer -- see the field's own note.
func (c Config) ReasoningSummaryMode() string {
	if c.ReasoningSummary == nil {
		return DefaultReasoningSummary
	}
	return *c.ReasoningSummary
}

// UnmarshalJSON accepts the bare-string form and the object form. The bare
// string has been the only shape since tiers shipped, so it stays the shape a
// config that never asked for efforts keeps.
func (r *TierRung) UnmarshalJSON(b []byte) error {
	s := strings.TrimSpace(string(b))
	if s == "" || s == "null" {
		return nil
	}
	if s[0] == '"' {
		return json.Unmarshal(b, &r.Model)
	}
	// A distinct type, so unmarshalling the object form does not recurse
	// back into this method.
	var obj struct {
		Provider  string `json:"provider"`
		Model     string `json:"model"`
		Reasoning string `json:"reasoning"`
	}
	if err := json.Unmarshal(b, &obj); err != nil {
		return fmt.Errorf("swarm tier rung: want a model id or {\"provider\": …, \"model\": …, \"reasoning\": …}, got %s", s)
	}
	r.Provider, r.Model, r.Reasoning = obj.Provider, obj.Model, obj.Reasoning
	return nil
}

// MarshalJSON writes back the shape that was meant: a bare string when the
// rung is only a model, so round-tripping a config that never mentioned
// reasoning does not rewrite every tier into an object.
func (r TierRung) MarshalJSON() ([]byte, error) {
	if r.Reasoning == "" && r.Provider == "" {
		return json.Marshal(r.Model)
	}
	return json.Marshal(struct {
		Provider  string `json:"provider,omitempty"`
		Model     string `json:"model,omitempty"`
		Reasoning string `json:"reasoning,omitempty"`
	}{r.Provider, r.Model, r.Reasoning})
}

// IsZero lets `omitzero` drop an unset rung instead of writing "".
func (r TierRung) IsZero() bool { return r.Provider == "" && r.Model == "" && r.Reasoning == "" }

// EscalationConfig names the stronger model rung 3 switches to. Provider and
// Model are both required for escalation to do anything — a partial target is
// treated as no target (inert). The provider must be one the user holds a
// credential for; that is checked at switch time, and a missing credential
// surfaces as a non-fatal escalation failure, not a broken turn.
//
// Auto escalates WITHOUT asking. Off by default because escalating a local model
// to a remote one egresses the transcript, and that should be a decision, not a
// surprise; with it off, a persistent loop prompts first. Like the target, it is
// honored from the USER layer only (a project config can never force silent
// egress) — see sessionEscalator.Target and ResolveConfig's overlay allowlist.
type EscalationConfig struct {
	Provider string `json:"provider,omitempty"`
	Model    string `json:"model,omitempty"`
	Auto     bool   `json:"auto,omitempty"`
}

// AdvisorConfig names the advisor model and bounds its use. Provider and Model
// are both required: a block with one of them is a mistake, the tool is not
// registered, and config.Advisor reports the problem.
//
// MaxUses is the most calls in one user turn, and MaxTokens is the cap on one
// answer. Zero takes the default of each. The two bound what the person agreed
// to when they named the advisor, which is why a call needs no confirm prompt:
// at most MaxUses requests for each message they send, each with an answer of
// at most MaxTokens.
type AdvisorConfig struct {
	Provider  string `json:"provider,omitempty"`
	Model     string `json:"model,omitempty"`
	Reasoning string `json:"reasoning,omitempty"`
	MaxUses   int    `json:"max_uses,omitempty"`
	MaxTokens int    `json:"max_tokens,omitempty"`
}

// ModelPin names one model by provider and id. An empty Provider lets the
// catalog resolve the id.
type ModelPin struct {
	Provider string `json:"provider,omitempty"`
	Model    string `json:"model,omitempty"`
}

// StageOutputCaps is the user-layer block of Stage writing-tool caps. Each
// field is the answer room for one tool. Zero keeps the tool's built-in value.
// A tool that thinks first gets its reasoning budget on top of this number, so
// the number always means room for the answer.
type StageOutputCaps struct {
	Suggest int `json:"suggest,omitempty"`
	// SuggestUser is the room for a Suggest draft of the player's own line.
	// Zero inherits Suggest.
	SuggestUser int `json:"suggest_user,omitempty"`
	Voice       int `json:"voice,omitempty"`
	NextScene   int `json:"next_scene,omitempty"`
	Realize     int `json:"realize,omitempty"`
	Doctor      int `json:"doctor,omitempty"`
}

// ClassifierConfig is the user-layer screening-classifier block.
//
// The classifier is a third axis alongside the approval mode and the sandbox:
// the mode decides whether a call runs, the sandbox bounds what it may touch,
// and this decides only WHO ANSWERS the prompt the mode raised — a person, or
// a model standing in for one. It is never a security boundary; it screens an
// honestly mistaken agent, not a compromised one.
type ClassifierConfig struct {
	// Mode is "off" (default), "screen", or "approve".
	//
	// "screen" lets the classifier refuse a call but never permit one — an
	// approve verdict is discarded and the prompt happens anyway, so it can
	// only subtract authority. "approve" additionally lets it answer yes on
	// the operator's behalf, which is why it is displayed with the same
	// warning treatment yolo gets.
	Mode string `json:"mode,omitempty"`

	// Provider and Model override which model screens. Both empty is the
	// intended shape: the classifier then resolves the WEAK rung of the
	// swarm_tiers ladder for the session's provider, so it runs cheap
	// without anyone configuring anything. An expensive default would be
	// silent and permanent — this runs on gated calls for the whole session
	// — so the cheap rung is the default and the host model must be asked
	// for. See `terva models tiers` for what resolves.
	Provider string `json:"provider,omitempty"`
	Model    string `json:"model,omitempty"`

	// HostModel permits falling back to the full host model when no weak
	// rung resolves (the gateways — opencode-go, OpenRouter, LiteLLM — have
	// no built-in family table). Off by default: without it an unresolvable
	// rung abstains and says so, which leaves screening off and tells you,
	// rather than quietly billing host price on every gated call.
	HostModel bool `json:"host_model,omitempty"`

	// TimeoutMS bounds one screening call. 0 uses the built-in default.
	// A timeout is an abstention, so the prompt simply reaches the human.
	TimeoutMS int `json:"timeout_ms,omitempty"`
}

// RaatiConfig is the user-layer raati block (docs/proposals/
// raati-deliberation.md). User layer ONLY, like SwarmTiers — a cloned
// project's config must be able to neither enable deliberation spend
// nor redirect which models sit on the panel.
type RaatiConfig struct {
	// ConveneTool offers the raati_convene tool to interactive agents.
	// Off by default: one convening spends roughly six sub-agent model
	// turns at the chosen level's bindings.
	ConveneTool bool `json:"convene_tool,omitempty"`
	// SpareHost seats auto-resolved panels away from the convening
	// session's provider when the config offers an alternative (a full
	// swarm_tiers ladder or raati.level2 seat on another provider).
	// Panel traffic on the session's own account competes for that
	// account's provider-side prompt cache: five same-account panel
	// units measured alongside one session evicted its 200K cached
	// prefix, and the session re-read it at full price. Best-effort —
	// with no alternative configured, the panel seats as before.
	SpareHost bool `json:"spare_host,omitempty"`
	// Level2 seats rigor level 2 (käräjät): one exact provider+model
	// binding per seat — three entries for the default panel. Cross-
	// provider entries are the point: real error decorrelation needs
	// different weights, not different hats. How the pool maps onto
	// seats is SeatOrder's business.
	Level2 []RaatiBindingConfig `json:"level2,omitempty"`
	// AutoPanel seats level 2 from the strong model of each provider the
	// operator is logged into, when Level2 says nothing — so a panel
	// exists without anyone hand-writing three bindings.
	//
	// OFF by default, and the toggle is the point rather than an
	// afterthought. Every other raati default is a shape (how many
	// rounds, which vote rule); this one SPENDS, on providers chosen
	// for terva by terva, at each one's most expensive model, six
	// sub-agent turns at a time. A default that reaches into a
	// credential the operator added for something else entirely has to
	// be asked for out loud. Until it is, the auto panel does not
	// resolve, is not offered, and level 2 stays unavailable exactly as
	// it is today.
	AutoPanel bool `json:"auto_panel,omitempty"`
	// AutoPanelProviders restricts and orders the draw: only these
	// providers, in this order. Empty means every logged-in provider in
	// the registry's order (what `terva models tiers` lists). This is
	// the knob for "use these three, not whichever three came first" —
	// terva does not rank your providers by quality and will not start.
	AutoPanelProviders []string `json:"auto_panel_providers,omitempty"`
	// SeatOrder maps the binding pool onto panel seats:
	//   "convene" (default) — shuffled once per convening; seats keep
	//     their binding across both rounds, so per-unit prompt cache
	//     still works, and no model owns a prior across deliberations.
	//   "fixed" — pool order (or SeatMap): stable panel character,
	//     comparable across runs, but each model's idiosyncrasies fuse
	//     with its seat's prior.
	//   "turn" — reshuffled per voting round: the seat persists, the
	//     weights behind it rotate mid-deliberation. Strongest defense
	//     against fixed model↔prior bias, at a real cost: the final
	//     round respawns every seat cold (no prompt-cache reuse across
	//     rounds, question + evidence re-read per seat per round).
	SeatOrder string `json:"seat_order,omitempty"`
	// SeatMap, for seat_order "fixed" only, remaps pool indices onto
	// seats by position: seat i draws the pool entry SeatMap[i]. Must
	// be a permutation of 0..seats-1 (e.g. [2,0,1]).
	SeatMap []int `json:"seat_map,omitempty"`
	// Profiles are named convening bundles selected BY NAME at convene
	// time (tool arg / web form): the caller picks which profile, only
	// this config says what a profile means. That split is the point —
	// an agent whose plan is being judged must never seat its own
	// judges, so seat composition stays user-authored while the choice
	// of purpose ("code-review" vs "ethics" vs "triage") stays with
	// the caller. Description is the selection signal: the convene
	// tool enumerates it verbatim so profiles can be chosen by what
	// they are for.
	//
	// terva ships built-ins (triage, counsel, code-review, ethics —
	// raati.BuiltinProfiles); an entry here with the same name
	// replaces the built-in wholesale.
	Profiles map[string]RaatiProfileConfig `json:"profiles,omitempty"`
	// BuiltinProfiles, when explicitly false, hides the shipped
	// profile set entirely. Unset means on.
	BuiltinProfiles *bool `json:"builtin_profiles,omitempty"`
}

// RaatiBindingConfig is one seat's exact pin in RaatiConfig.Level2.
type RaatiBindingConfig struct {
	Provider string `json:"provider"`
	Model    string `json:"model"`
}

// RaatiProfileConfig is one named convening bundle in
// RaatiConfig.Profiles. Every field is a DEFAULT: a value the convene
// call itself supplies wins over the profile — except seat composition
// (Seats), which no call may supply. Fields are validated when the
// profile is used, not when the config loads, so a typo errors the
// convening with a message instead of silently vanishing the profile.
type RaatiProfileConfig struct {
	// Description says what the profile is for; shown wherever
	// profiles are picked (the tool description, the convene form).
	Description string `json:"description,omitempty"`
	// Level is the rigor the profile convenes at: 0-2, "auto" (the
	// highest level this config supports at convene time), or
	// "auto:N" (auto, capped at N — collapse a profile to one
	// provider's ladder even when cross-provider seats exist). Unset
	// leaves the level to the call. An explicit 0 pins the cheap
	// correlated panel on purpose.
	Level *RaatiProfileLevel `json:"level,omitempty"`
	// Seats pins the panel explicitly (implies level 2), one binding
	// per seat like Level2 — a per-profile pool that wins over
	// raati.level2 when this profile convenes.
	Seats []RaatiBindingConfig `json:"seats,omitempty"`
	// SeatOrder / SeatMap override the top-level pool→seat policy for
	// this profile (same values as RaatiConfig.SeatOrder / SeatMap).
	SeatOrder string `json:"seat_order,omitempty"`
	SeatMap   []int  `json:"seat_map,omitempty"`
	// Class is the default decision class (advisory | gate | veto).
	Class string `json:"class,omitempty"`
	// SingleRound / Inquire / Converge default the deliberation shape:
	// blind-only ballots, the inquiry gap ("record" or "convener"),
	// and the flip-gated third round.
	SingleRound *bool  `json:"single_round,omitempty"`
	Inquire     string `json:"inquire,omitempty"`
	Converge    *bool  `json:"converge,omitempty"`
}

// RaatiProfileLevel is RaatiProfileConfig.Level's wire shape: a bare
// number (0-2), the string "auto", or "auto:N" for auto with a
// ceiling. Kept as parsed parts so the profile machinery never
// re-tokenizes the string.
type RaatiProfileLevel struct {
	Value   *int // set for a numeric level
	Auto    bool
	Ceiling int // meaningful when Auto; a bare "auto" means 2
}

func (l *RaatiProfileLevel) UnmarshalJSON(b []byte) error {
	s := strings.TrimSpace(string(b))
	if s == "" || s == "null" {
		return nil
	}
	if s[0] != '"' {
		var n int
		if err := json.Unmarshal(b, &n); err != nil {
			return fmt.Errorf("raati profile level: want 0-2, \"auto\", or \"auto:N\", got %s", s)
		}
		l.Value = &n
		return nil
	}
	var raw string
	if err := json.Unmarshal(b, &raw); err != nil {
		return err
	}
	switch {
	case raw == "auto":
		l.Auto, l.Ceiling = true, 2
		return nil
	case strings.HasPrefix(raw, "auto:"):
		n, err := strconv.Atoi(strings.TrimPrefix(raw, "auto:"))
		if err != nil || n < 0 || n > 2 {
			return fmt.Errorf("raati profile level: \"auto:N\" wants N in 0-2, got %q", raw)
		}
		l.Auto, l.Ceiling = true, n
		return nil
	}
	// Numeric strings pass through for config-editor friendliness.
	if n, err := strconv.Atoi(raw); err == nil {
		l.Value = &n
		return nil
	}
	return fmt.Errorf("raati profile level: want 0-2, \"auto\", or \"auto:N\", got %q", raw)
}

func (l RaatiProfileLevel) MarshalJSON() ([]byte, error) {
	switch {
	case l.Auto && l.Ceiling != 2:
		return json.Marshal(fmt.Sprintf("auto:%d", l.Ceiling))
	case l.Auto:
		return json.Marshal("auto")
	case l.Value != nil:
		return json.Marshal(*l.Value)
	}
	return []byte("null"), nil
}

// StatusLineConfig is the JSON shape of the status-bar layout override
// (Config.StatusLine). A struct rather than a bare [][]string so
// additions like Scripts extend it without a breaking config migration.
type StatusLineConfig struct {
	// Rows lists the status rows top to bottom, each an ordered list
	// of segment IDs. See the SegmentID constants in packages/tui.
	Rows [][]string `json:"rows,omitempty"`

	// MaxWidth caps the bar's content width in columns. On a terminal
	// wider than the cap the rows lay out inside min(cols, MaxWidth)
	// instead of running to the far edge. nil means the built-in
	// default (DefaultStatusLineMaxWidth, uncapped); an explicit 0 (or
	// any value <= 0) also means uncapped.
	MaxWidth *int `json:"max_width,omitempty"`

	// ReserveBusyRow keeps the busy line's row present (blank) while
	// idle, trading one row of chat height for zero vertical motion at
	// turn boundaries. Default off: the busy row is transient.
	ReserveBusyRow bool `json:"reserve_busy_row,omitempty"`

	// Scripts defines user-supplied status segments: each named script
	// runs on a coalesced trigger (turn end, /cd, once a minute),
	// receives a JSON session snapshot on stdin, and its first stdout
	// line renders as a segment wherever Rows names it (or appended to
	// the last default row when Rows is unset). Names colliding with a
	// built-in segment lose to the built-in.
	//
	// TRUST: this is code execution from config, the same class as
	// Hooks, and it leans on the same guarantee — config.json is only
	// ever read from $TERVA_HOME, and a project-scoped home refuses to
	// activate until the workspace is trusted (EnableProjectScope). Do
	// not add scripts to ProjectConfig, and do not weaken the scoped-
	// home trust gate without revisiting this field.
	Scripts map[string]StatusLineScript `json:"scripts,omitempty"`
}

// StatusLineScript is one user-defined status segment command.
type StatusLineScript struct {
	// Command is run through the platform shell (sh -c / cmd /C).
	Command string `json:"command"`
	// TimeoutMS bounds one run; 0 means the 2000ms default. Clamped
	// to [100, 10000] — the status bar must never own a long-running
	// child.
	TimeoutMS int `json:"timeout_ms,omitempty"`
}

// LazyToolsOn reports whether lazy tool visibility is enabled: the default
// (ON) unless the user explicitly wrote false.
//
// It exists so the default lives in ONE place. The sibling default-on knobs
// (Lore, InlineImagesEnabled, …) are each re-derived inline as
// `c.X == nil || *c.X` at four or more call sites, which is a default that can
// drift from itself the first time someone writes the expression slightly
// differently — the class docs/practices/06-operating-and-evidence.md calls out.
// A new reader of LazyTools should call this rather than add a fifth spelling.
func (c Config) LazyToolsOn() bool { return c.LazyTools == nil || *c.LazyTools }

// DefaultStatusLineMaxWidth is the status bar's content-width cap when
// status_line.max_width is unset. 0 means uncapped: the rows lay out
// to the terminal width, so the bar's edges line up with the composer
// and the chat, which both render at full cols.
//
// The v3 proposal shipped a 140 cap on 2026-09-04 and this reverses
// that default on 2026-09-06. The renders that decided it: at 330
// columns the capped and uncapped rows carry identical text, and only
// the flex gap between the spacer groups grows. Width buys exactly one
// thing, the meterCells tier, and that tier tops out at 140 either
// way. So the cap traded a 140-cell block orphaned in a wide field for
// no extra information. The cap itself stays, because a user who
// prefers the block writes max_width and gets it.
// See docs/proposals/tui-status-line-v3.md.
const DefaultStatusLineMaxWidth = 0

// StatusLineMaxWidth resolves status_line.max_width: the default when
// unset, 0 (uncapped) when the user wrote 0 or a negative value. The
// default lives here and nowhere else, per the LazyToolsOn rule.
// Both arms return 0 today, and the split stays because the default is
// a decision that can move again while an explicit 0 cannot.
func (c Config) StatusLineMaxWidth() int {
	if c.StatusLine == nil || c.StatusLine.MaxWidth == nil {
		return DefaultStatusLineMaxWidth
	}
	if v := *c.StatusLine.MaxWidth; v > 0 {
		return v
	}
	return 0
}

// StatusLineReserveBusyRow reports whether the status bar keeps a
// blank busy row while idle (nil-safe on the optional StatusLine
// block).
func (c Config) StatusLineReserveBusyRow() bool {
	return c.StatusLine != nil && c.StatusLine.ReserveBusyRow
}

// StatusLineRows returns the configured status-bar row layout, or nil
// when unset (nil-safe on the optional StatusLine block).
func (c Config) StatusLineRows() [][]string {
	if c.StatusLine == nil {
		return nil
	}
	return c.StatusLine.Rows
}

// StatusLineScripts returns the configured status-bar scripts, or nil
// when unset (nil-safe on the optional StatusLine block).
func (c Config) StatusLineScripts() map[string]StatusLineScript {
	if c.StatusLine == nil {
		return nil
	}
	return c.StatusLine.Scripts
}

// PermissionRuleConfig is the JSON shape of one permission rule. It
// compiles into a permission.PermissionRule at load time (compilePermissionRules);
// invalid rules are dropped with a warning rather than failing startup.
type PermissionRuleConfig struct {
	// Tool is an exact tool name, or a prefix glob ending in '*'
	// (e.g. "mcp_*").
	Tool string `json:"tool"`
	// Args is an optional RE2 regexp matched against each top-level
	// string argument value and the raw args JSON (so "^git (status|diff)"
	// matches bash commands without JSON escaping).
	Args string `json:"args,omitempty"`
	// Decision is allow, deny, or ask.
	Decision string `json:"decision"`
	// Reason is shown to the model when a deny rule refuses a call.
	Reason string `json:"reason,omitempty"`
}

// ProjectConfig is the subset of configuration a project (.terva/config.json)
// is permitted to set. It is intentionally NOT the full Config: the type is
// the guard, so a cloned repo can only influence what this struct exposes —
// it cannot redirect base_url, swap providers, change the user's theme, etc.
// Widen this deliberately (see docs/plans/archive/startup-context-files.md).
type ProjectConfig struct {
	// ProjectScoped, when true, marks this directory a self-contained agent:
	// terva redirects all DATA (sessions, ext-data, logs, config, extensions,
	// personas) to a project-local home (.terva/home) and does NOT load global
	// system extensions — only the project's own (still trust-gated). Login and
	// the trust store stay global (inherited). It is read BEFORE trust is
	// resolved (the redirect itself is harmless — extensions remain trust-gated)
	// and is overridable per run with --project / --no-project. A nil pointer
	// means "unset" (no opinion); only an explicit true enables it.
	ProjectScoped *bool `json:"project_scoped,omitempty"`

	// ContextFiles are startup context files to inject, in order. The
	// project layer is UNTRUSTED for path targets: a cloned repo's
	// .terva/config.json could otherwise point at ~/.ssh/id_ed25519 and
	// exfiltrate it into the system prompt. So entries here must be
	// project-relative and stay within the project root (the directory
	// containing .terva/). Absolute paths and root-escapes (../) are
	// rejected at load time (see containedContextFiles); the surviving
	// entries are resolved to absolute against the project root and only
	// absolute paths are retained. The trusted user layer (Config) has no
	// such restriction.
	ContextFiles []string `json:"context_files,omitempty"`

	// Permissions are project-scoped permission rules. The project
	// layer is UNTRUSTED, so it may only *restrict*: deny and ask are
	// honored, allow is rejected at load time — a cloned repo must
	// never be able to grant itself tool access the user didn't
	// (the self-approval ban; see docs/permissions.md). Project rules
	// are evaluated before user rules.
	Permissions []PermissionRuleConfig `json:"permissions,omitempty"`

	// DisableContextExtensions opts extensions out of contributing
	// model context for this project. Restrict-only and union'd with the
	// user layer: a project can only ADD to the disabled set, never
	// re-enable an extension the user disabled — consistent with the
	// untrusted project layer's "restrict, never escalate" rule.
	DisableContextExtensions []string `json:"disable_context_extensions,omitempty"`

	// DisableExtensions refuses to load specific extensions entirely for
	// this project. Restrict-only and union'd with the user layer (adds,
	// never re-enables) — a cloned repo can keep an extension from
	// running here but can never make one run the user didn't install.
	DisableExtensions []string `json:"disable_extensions,omitempty"`

	// AdoptExtensions re-admits specific GLOBAL extensions into a
	// project-scoped agent (where upstream extensions are otherwise off). Each
	// name is loaded from the user's own global install — no copy, shared
	// binary, project-local data — and ONLY when the project is trusted, so it
	// can never run code the user didn't already install globally (a subset of
	// upstream, never wider). A name not installed globally is gracefully
	// absent. Inert outside project-scoped mode (upstream already loads). Manage
	// with `terva project ext adopt/drop/list`.
	AdoptExtensions []string `json:"adopt_extensions,omitempty"`

	// DisableMCP refuses to start specific MCP servers for this project.
	// Restrict-only and union'd with the user layer (adds, never
	// re-enables). UNLIKE the MCP field below it carries no trust gate:
	// "don't spawn this server" is always safe to honor, so an untrusted
	// repo can still disable a user-defined server for this directory.
	DisableMCP []string `json:"disable_mcp,omitempty"`

	// Tickets, on the project layer, may only turn the ticket_* tools OFF
	// for this directory. Restrict-only in the DisableMCP shape and for the
	// same reason: false in either layer wins, and a project can never set
	// true to re-enable tools the user disabled. It carries no trust gate,
	// because "do not register these tools here" is always safe to honor —
	// a repository that keeps its ledger by hand can say so, and the agent
	// still reaches the store through `terva ticket`.
	Tickets *bool `json:"tickets,omitempty"`

	// Hooks lets a TRUSTED project define pre/post tool-use hook programs
	// (Workspace Trust Phase 6). These run arbitrary commands, so they are
	// honored ONLY when the workspace is trusted — an untrusted cloned
	// repo's hooks are never loaded (the engine sees only the user's). When
	// trusted, the project's hooks are appended to the user's: BOTH fire,
	// user hooks first (a union, never a replacement). See buildHookEngine
	// and docs/plans/workspace-trust.md.
	Hooks *hooks.Config `json:"hooks,omitempty"`

	// MCP lets a TRUSTED project declare Model Context Protocol servers
	// (stdio) (Workspace Trust Phase 6). Starting a server is a subprocess
	// spawn, so the project's servers are honored ONLY when the workspace
	// is trusted — an untrusted cloned repo's servers are never started.
	// When trusted, the project's servers merge with the user's: the user
	// wins on a name collision, so a trusted project may only ADD servers
	// (MergeMCPConfigs). See setupMCP and docs/plans/workspace-trust.md.
	MCP *mcp.Config `json:"mcp,omitempty"`

	// Provider and Model set this project's default provider/model. UNLIKE
	// the restrict-only fields above, these change runtime behaviour (which
	// model runs, possibly using the user's credentials and budget), so —
	// like Hooks and MCP — they are honored ONLY when the workspace is
	// trusted; an untrusted/cloned repo's values are ignored. Resolve order:
	// --provider/--model flag > project (trusted) > user config default.
	Provider string `json:"provider,omitempty"`
	Model    string `json:"model,omitempty"`

	// UserName lets a trusted project override what a character card's {{user}}
	// macro resolves to. Like Provider/Model it's honored ONLY when the
	// workspace is trusted; otherwise the user's global preference stands. It's
	// benign (a name in the prompt, no capability), trust-gated for consistency.
	// Resolve order: --as flag > project (trusted) > global user_name > "User".
	UserName string `json:"user_name,omitempty"`
}

// Project-local config lives in the same per-project directory terva
// already uses for skills and extensions. Both spellings are read
// (".terva" preferred — envcompat.ProjectDirNames); nothing writes
// these directories, users author them.

// TervaHome returns the user data dir: $TERVA_HOME / $TERVA_HOME or the
// OS default, with rename-aware fallback (envcompat.Home is the one
// resolver — docs/plans/archive/rename-terva.md, phase 1).
//
// All terva state (config.json, auth.json, sessions/, logs/) lives under
// this directory.
func TervaHome() string {
	return envcompat.Home()
}

// ConfigPath returns the path to config.json.
func ConfigPath() string { return filepath.Join(TervaHome(), "config.json") }

// UserModelsPath returns the path to the user's models.json — the highest-
// precedence model layer, holding per-model overrides (context window, max
// tokens, temperature, base URL).
//
// It lives here rather than in packages/agent because the WORKSPACE has to write
// it too, and the workspace cannot import its own parent. One helper, so the two
// callers cannot drift onto different files.
func UserModelsPath() string { return filepath.Join(TervaHome(), "models.json") }

// DefaultPersonaName is the agent's out-of-the-box persona name. "Mieli" is
// Finnish for "mind" — the mind housed inside terva (Finnish for pine tar, the
// preservative that sealed boats and kept them seaworthy): a mind in a
// preserved vessel. Override per install with the TERVA_PERSONA_NAME env var
// or the persona_name field in config.json.
const DefaultPersonaName = "Mieli"

// PersonaName resolves the agent's persona name: the TERVA_PERSONA_NAME env
// var wins, then the persona_name config field, then DefaultPersonaName.
func PersonaName() string {
	if v := strings.TrimSpace(envcompat.Get("PERSONA_NAME")); v != "" {
		return v
	}
	if cfg, err := LoadConfig(); err == nil {
		if v := strings.TrimSpace(cfg.PersonaName); v != "" {
			return v
		}
	}
	return DefaultPersonaName
}

// Language resolves the operator's UI language as a BCP-47 tag: the
// TERVA_LANG env var wins, then the language config field, then "en"
// (English, the built-in source language). Mirrors PersonaName's
// env-then-config resolution.
func Language() string {
	if v := strings.TrimSpace(envcompat.Get("LANG")); v != "" {
		return v
	}
	if cfg, err := LoadConfig(); err == nil {
		if v := strings.TrimSpace(cfg.Language); v != "" {
			return v
		}
	}
	return "en"
}

// PinnedGlobalHome, when non-empty, is the user's global data home that
// credentials (auth.json) and the trust store (trusted.json) resolve against
// even after project-scoped mode has redirected TERVA_HOME to a project-local
// data dir. Set once at startup by EnableProjectScope; empty in normal
// operation, so CredentialHome() == TervaHome() and nothing changes.
var PinnedGlobalHome string

// globalHome is the user's real global data home regardless of project-scoping:
// the pinned global home when a project-scoped run has redirected TERVA_HOME
// into a repo, else the normal home. It's the single source of truth for "where
// does the user's OWN home live". Two DISTINCT concepts resolve against it —
// CredentialHome (auth + trust, kept global for security) and the global
// user-preference reader (benign identity prefs, kept global for convenience);
// they share this path but must not share policy.
func globalHome() string {
	if PinnedGlobalHome != "" {
		return PinnedGlobalHome
	}
	return TervaHome()
}

// CredentialHome is the home that auth + trust resolve against: the pinned
// global home when project-scoped mode is active, else the normal data home.
// Keeping credentials and trust verdicts global is what lets a project-scoped
// agent inherit your login instead of re-authenticating per project, and keeps
// the trust store out of the project (a repo still can't trust itself).
func CredentialHome() string { return globalHome() }

// AuthPath returns the path to auth.json (the global home, even when
// project-scoped — see CredentialHome).
func AuthPath() string { return filepath.Join(CredentialHome(), "auth.json") }

// KimiCLIFallbackDisabledPath returns a sentinel that disables falling
// back to the official Kimi Code CLI token after `terva /logout kimi`.
func KimiCLIFallbackDisabledPath() string {
	return filepath.Join(TervaHome(), "kimi-cli-fallback-disabled")
}

// LogsPath returns the directory holding log files.
func LogsPath() string { return filepath.Join(TervaHome(), "logs") }

// LoadConfig reads the config file for the active home, returning defaults if
// missing. In project-scoped mode this is the redirected project home.
func LoadConfig() (Config, error) { return loadConfigAt(TervaHome()) }

// loadConfigAt reads home/config.json, returning defaults if missing.
func loadConfigAt(home string) (Config, error) {
	var c Config
	b, err := os.ReadFile(filepath.Join(home, "config.json"))
	if errors.Is(err, os.ErrNotExist) {
		return c, nil
	}
	if err != nil {
		return c, err
	}
	if err := json.Unmarshal(b, &c); err != nil {
		return c, fmt.Errorf("parse config: %w", err)
	}
	return c, nil
}

// SaveConfig writes the whole config file for the active home, creating parent
// dirs. It REPLACES the document — it is not a setter.
//
// Anything that reads the config, changes a field and writes it back must use
// MutateConfig instead. The load-then-save pair is a lost update with extra
// steps: the window between the two is exactly where another writer's change
// goes missing, and the atomic rename that keeps a reader from ever seeing a
// torn file is precisely what stops anyone noticing. Ten production setters did
// it the wrong way, including two in this package; the pairing is now enforced
// by TestNoProductionCodeReadsAndWritesTheConfigWithoutMutateConfig.
func SaveConfig(c Config) error { return saveConfigAt(TervaHome(), c) }

// configMu serializes read-modify-write config mutations inside this process.
// It orders nothing between processes, which is what configLockPath is for.
var configMu sync.Mutex

// configLockPath is the cross-process lock guarding one home's config.json. It
// sits beside the file rather than inside it — a lock is not configuration, and
// a crash must not leave the document it guards holding a stale claim.
func configLockPath(home string) string { return filepath.Join(home, "config.json.lock") }

// MutateConfig applies fn to the active home's config and saves it, atomically
// against every other writer. The single safe path for changing a config field
// at runtime.
func MutateConfig(fn func(*Config)) error { return MutateConfigAt(TervaHome(), fn) }

// MutateConfigAt is MutateConfig against a NAMED home, for the handful of
// settings that deliberately write the user's global config even when this run
// is project-scoped (see GlobalUserPrefs).
//
// Locked both ways it can be contended, the same shape and the same order as
// packages/auth's Store.Mutate on the same home: configMu orders writers inside
// this process — the web daemon has N sessions and the TUI has panes — and the
// file lock orders them across processes, which a mutex cannot. Several terva
// instances share one $TERVA_HOME, and config.json is the shared whole-file
// document carrying provider, model, permissions, favorites and plaintext
// extension secrets.
//
// The load happens INSIDE both locks. Anything read before acquiring them
// describes the file as it was before the writer we just queued behind.
func MutateConfigAt(home string, fn func(*Config)) error {
	configMu.Lock()
	defer configMu.Unlock()
	// A home that cannot host a lockfile (read-only mount, exotic filesystem)
	// must not become a home where changing a setting fails. Degrade to the
	// in-process mutex, which is what this had before the lock existed.
	lk, err := filelock.Acquire(configLockPath(home))
	if err != nil {
		lk = nil
	}
	defer lk.Release()
	c, err := loadConfigAt(home)
	if err != nil {
		return err
	}
	fn(&c)
	return saveConfigAt(home, c)
}

// saveConfigAt writes home/config.json atomically with private (0600)
// permissions. config.json stores extension secrets in plaintext, so it must
// not be world/group-readable; privfs.WriteFile also creates home 0700.
func saveConfigAt(home string, c Config) error {
	b, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	return privfs.WriteFile(filepath.Join(home, "config.json"), b)
}

// GlobalUserPrefs is the small, explicit allowlist of user-identity preferences
// that resolve from the user's GLOBAL config even when terva is project-scoped
// (TERVA_HOME redirected into a repo). These are benign, human-scoped defaults
// that should follow the user across projects — NOT credentials or trust
// verdicts (those go through CredentialHome, for security) and NOT the project's
// own data. Only fields named here cross the project-scope boundary, so a scoped
// run can never inherit arbitrary global config (provider, model, theme, …).
// Add a field ONLY when it is a user-identity preference with no capability or
// trust weight.
type GlobalUserPrefs struct {
	UserName    string // what a character card's {{user}} macro resolves to
	TicketActor string // the actor id ticket_init seeds a new .tickets store with
}

// GlobalUserPreferences reads the allowlisted preferences from the user's global
// config (the pinned global home under project-scoping, else the normal home).
// A missing or unreadable config yields the zero value.
func GlobalUserPreferences() GlobalUserPrefs {
	c, err := loadConfigAt(globalHome())
	if err != nil {
		return GlobalUserPrefs{}
	}
	return GlobalUserPrefs{
		UserName:    strings.TrimSpace(c.UserName),
		TicketActor: strings.TrimSpace(c.TicketActor),
	}
}

// SetGlobalUserName persists the user's preferred name to the GLOBAL config
// (surviving project-scoping), preserving every other global field. This is
// where the interactive "what should the character call you?" answer is saved,
// so it is set once and reused across projects rather than written into a repo.
func SetGlobalUserName(name string) error {
	return MutateConfigAt(globalHome(), func(c *Config) {
		c.UserName = strings.TrimSpace(name)
	})
}

// TicketActorNone is what TicketActor holds when the user chose to leave a new
// store's actor list empty. It is a real answer and not a missing one, so
// ticket_init stops asking after it is stored.
const TicketActorNone = "none"

// SetGlobalTicketActor persists the answer to "who should this store record
// your writes as?" to the GLOBAL config, so the next repository on this machine
// reuses it instead of asking again. Mirrors SetGlobalUserName, including the
// project-scope survival: the choice belongs to the person, not to the repo
// they happen to be in.
func SetGlobalTicketActor(actor string) error {
	return MutateConfigAt(globalHome(), func(c *Config) {
		c.TicketActor = strings.TrimSpace(actor)
	})
}

// ToggleStringMember returns list with key present (on) or absent (off), with
// any duplicates collapsed. Used for membership lists like FavoriteModels.
func ToggleStringMember(list []string, key string, on bool) []string {
	out := make([]string, 0, len(list)+1)
	for _, s := range list {
		if s != key {
			out = append(out, s)
		}
	}
	if on {
		out = append(out, key)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// absolutizeContextFiles resolves each non-absolute entry against baseDir and
// cleans the result, so the returned slice holds absolute paths only. Empty
// entries are dropped. Returns nil for an empty input so callers can treat
// "nil" as "this layer set nothing".
func absolutizeContextFiles(baseDir string, files []string) []string {
	if len(files) == 0 {
		return nil
	}
	out := make([]string, 0, len(files))
	for _, f := range files {
		if f == "" {
			continue
		}
		if !filepath.IsAbs(f) {
			f = filepath.Join(baseDir, f)
		}
		out = append(out, filepath.Clean(f))
	}
	return out
}

// containedContextFiles is the project-layer (UNTRUSTED) counterpart to
// absolutizeContextFiles. A project's .terva/config.json may come from a cloned
// repo, so its context_files paths must not be allowed to point outside the
// project root — otherwise a malicious repo could ship
// {"context_files":["/home/user/.ssh/id_ed25519"]} (or "../../etc/passwd")
// and exfiltrate arbitrary local files into the system prompt on launch.
//
// root is the project root (the directory containing .terva/). For each entry we:
//   - drop empties;
//   - reject absolute paths (they escape the repo-relative contract);
//   - resolve the relative path against root and reject anything that, after
//     filepath.Clean, escapes root via .. — including symlinked components that
//     resolve outside root, which is cheap to check with filepath.EvalSymlinks.
//
// Rejected entries are skipped with a clear stderr warning naming the offending
// path; launch is NOT aborted (degrade gracefully, matching how a malformed
// project config is already tolerated in ResolveConfig). Surviving entries are
// returned as absolute, cleaned paths. Returns nil for empty input.
func containedContextFiles(root string, files []string) []string {
	if len(files) == 0 {
		return nil
	}
	out := make([]string, 0, len(files))
	for _, f := range files {
		if f == "" {
			continue
		}
		if filepath.IsAbs(f) {
			fmt.Fprintf(os.Stderr, "terva: ignoring project-config context file %q: absolute paths are not allowed; project-config context files must stay within the project\n", f)
			continue
		}
		abs := filepath.Clean(filepath.Join(root, f))
		if !withinRoot(root, abs) {
			fmt.Fprintf(os.Stderr, "terva: ignoring project-config context file %q: resolves outside the project root %q; project-config context files must stay within the project\n", f, root)
			continue
		}
		out = append(out, abs)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// withinRoot reports whether abs (already absolute + cleaned) is the same as,
// or nested under, root. It guards against ../ escapes lexically and against
// symlinked components that resolve outside root by also checking the
// real (symlink-evaluated) path when the target — or its nearest existing
// ancestor — can be resolved. A path that doesn't yet exist still passes the
// lexical check; the loader (readStartupContextFiles) reports a clean
// not-found error later.
func withinRoot(root, abs string) bool {
	if !lexicallyWithin(root, abs) {
		return false
	}
	// Evaluate symlinks on the deepest existing ancestor of abs (abs itself
	// may not exist yet) and on root, then re-check containment so a symlink
	// pointing out of the tree can't sneak through.
	realRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return true // can't resolve root; rely on the lexical check
	}
	probe := abs
	for {
		if real, err := filepath.EvalSymlinks(probe); err == nil {
			return lexicallyWithin(realRoot, real)
		}
		parent := filepath.Dir(probe)
		if parent == probe {
			return true // reached the filesystem root without resolving; trust lexical
		}
		probe = parent
	}
}

// lexicallyWithin reports whether abs is root or a descendant of root, purely
// by path arithmetic (no filesystem access).
func lexicallyWithin(root, abs string) bool {
	rel, err := filepath.Rel(root, abs)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// ProjectRestrictions names, by JSON field, the project config settings that
// can only narrow what terva does: deny and ask rules, the extension, MCP, and
// context-extension disable lists, a false tickets switch, and project_scoped,
// which keeps an agent's data inside the project. When a project config exists
// but cannot be parsed, none of them is in force. That fails open, so the
// warning every host shows for it (permissions.BuildPolicy) names each one.
//
// Keep it in step with ProjectConfig: a test checks that every name is one of
// its JSON fields.
var ProjectRestrictions = []string{
	"permissions",
	"disable_extensions",
	"disable_mcp",
	"disable_context_extensions",
	"tickets",
	"project_scoped",
}

// LoadProjectConfig walks from cwd toward the filesystem root and returns the
// FIRST .terva/config.json found (nearest-wins, stop on first) — so a repo with
// its own config uses it alone, and a repo without one inherits the nearest
// ancestor's. This differs deliberately from readAgentsContext, which cascades
// (collects an AGENTS.md at every level): config fields are scalars where
// merging up the tree is confusing, whereas AGENTS.md is additive prose.
//
// ContextFiles in the returned config are resolved to absolute paths against
// the project root (the directory that contains .terva/). Because that config
// may come from a cloned repo, ContextFiles entries are containment-checked:
// absolute paths and root-escapes are dropped with a stderr warning (see
// containedContextFiles), so the project layer can never read files outside
// its own tree. Returns (nil, nil) when no project config exists anywhere up
// the tree.
func LoadProjectConfig(cwd string) (*ProjectConfig, error) {
	if cwd == "" {
		return nil, nil
	}
	dir, err := filepath.Abs(cwd)
	if err != nil {
		return nil, err
	}
	for {
		// Both project-dir spellings are checked at each level,
		// new-name first, before moving up — a directory's own
		// .terva beats its own .terva beats any ancestor's.
		for _, dirName := range envcompat.ProjectDirNames() {
			path := filepath.Join(dir, dirName, "config.json")
			b, err := os.ReadFile(path)
			if err == nil {
				var pc ProjectConfig
				if err := json.Unmarshal(b, &pc); err != nil {
					return nil, fmt.Errorf("parse %s: %w", path, err)
				}
				// Paths are repo-relative AND untrusted: resolve against dir
				// (the project root that contains the config dir), not against
				// the config dir itself, and reject absolute paths /
				// root-escapes so a cloned repo cannot exfiltrate files
				// outside its own tree.
				pc.ContextFiles = containedContextFiles(dir, pc.ContextFiles)
				return &pc, nil
			}
			if !errors.Is(err, os.ErrNotExist) {
				// Exists but unreadable (perms, etc.) — surface it; it's an
				// explicit, authored file the user expects to take effect.
				return nil, fmt.Errorf("read %s: %w", path, err)
			}
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break // hit the filesystem root
		}
		dir = parent
	}
	return nil, nil
}

// EffectiveConfig is the read-time view of configuration. Reads consult the
// project layer (nearest .terva/config.json) overlaid on the user layer
// ($TERVA_HOME/config.json); the embedded Config is that merged view.
//
// Writes must target the User layer only — never the merged view — so a
// project value can never be persisted into the user's config.json. v1
// overlays only ContextFiles, so every other embedded field equals User.
type EffectiveConfig struct {
	Config        // merged read view (ContextFiles resolved to absolute)
	User   Config // pristine, writable user layer
}

// ResolveConfig builds the EffectiveConfig for cwd: the user config overlaid
// with the allowlisted fields from the nearest .terva/config.json. ContextFiles
// resolve nearest-wins (the project's list if it set one, else the user's) and
// are held as absolute paths.
//
// trustProject gates the project's context_files: a project's context_files
// inject prose into the system prompt, so an untrusted workspace's list is
// dropped and only the user layer injects (Workspace Trust, plan row 6). The
// restrict-only project fields (disable_extensions / disable_context_extensions)
// are NOT gated — they can only TIGHTEN, so honoring an untrusted repo's "don't
// run this extension" is always safe.
//
// A malformed project config is surfaced on stderr and then ignored, so a
// broken .terva/config.json can never strand the user with no way to launch.
func ResolveConfig(cwd string, trustProject bool) EffectiveConfig {
	user, _ := LoadConfig()
	eff := EffectiveConfig{Config: user, User: user}
	pc, err := LoadProjectConfig(cwd)
	if err != nil {
		fmt.Fprintf(os.Stderr, "terva: ignoring project config: %v\n", err)
	}
	if pc != nil && pc.ContextFiles != nil && trustProject {
		eff.Config.ContextFiles = pc.ContextFiles // already absolute
	} else {
		eff.Config.ContextFiles = absolutizeContextFiles(TervaHome(), user.ContextFiles)
	}
	// Disabled-context list is restrict-only: union the user and project
	// layers so a project can only add extensions to opt out of model
	// context, never re-enable one the user disabled.
	if pc != nil && len(pc.DisableContextExtensions) > 0 {
		eff.Config.DisableContextExtensions = unionStrings(user.DisableContextExtensions, pc.DisableContextExtensions)
	}
	// Same restrict-only union for the load-disable list: a project can
	// refuse to load an extension, never re-enable one the user disabled.
	if pc != nil && len(pc.DisableExtensions) > 0 {
		eff.Config.DisableExtensions = unionStrings(user.DisableExtensions, pc.DisableExtensions)
	}
	// And for the MCP disable list — restrict-only, NOT trust-gated: a
	// project may refuse to start a server (its own or a user's) here, but
	// can never make one start that the user disabled.
	if pc != nil && len(pc.DisableMCP) > 0 {
		eff.Config.DisableMCP = unionStrings(user.DisableMCP, pc.DisableMCP)
	}
	// The ticket tools are restrict-only across the layers, in that same
	// shape: an explicit false on either layer wins, and a project's true is
	// inert (it cannot re-enable what the user turned off). Not trust-gated,
	// for the DisableMCP reason — dropping ten tools only ever narrows the
	// surface, and `terva ticket` still reaches the store either way.
	if pc != nil && pc.Tickets != nil && !*pc.Tickets {
		off := false
		eff.Config.Tickets = &off
	}
	// Project default provider/model: trusted-only, because they change which
	// model (and credentials/budget) a launch uses — same gate as Hooks/MCP.
	// Layered onto the read view only; eff.User (the writable layer) is
	// untouched, so config repairs and saves stay on the user config.
	if pc != nil && trustProject {
		if pc.Provider != "" {
			eff.Config.Provider = pc.Provider
		}
		if pc.Model != "" {
			eff.Config.Model = pc.Model
		}
	}
	// user_name is a global user-identity preference: it resolves from the
	// user's GLOBAL config even under project-scoping (the limited global-prefs
	// reader), so a card's {{user}} stays stable across projects. A TRUSTED
	// project may override it, like Provider/Model. eff.User stays untouched
	// (writes go to the global home via SetGlobalUserName, not this layer).
	eff.Config.UserName = GlobalUserPreferences().UserName
	if pc != nil && trustProject && strings.TrimSpace(pc.UserName) != "" {
		eff.Config.UserName = strings.TrimSpace(pc.UserName)
	}
	return eff
}

// ProjectHooksOnDisk reports the project's hook config REGARDLESS of trust —
// "are there project hooks at all", not "do they apply".
//
// Only a host that can flip trust while running has any business asking. It
// uses the answer to decide whether to keep a hook engine standing by for a
// repo whose hooks are currently withheld; trusting one must not require a
// restart just because there was nothing to build an engine from at launch.
// Never use it to decide whether to RUN a hook — TrustedProjectHooks is the
// only honest answer to that.
func ProjectHooksOnDisk(cwd string) *hooks.Config {
	pc, err := LoadProjectConfig(cwd)
	if err != nil || pc == nil {
		return nil
	}
	return pc.Hooks
}

// TrustedProjectHooks returns the nearest project config's hooks ONLY when
// the workspace is trusted; otherwise nil. Project hooks run arbitrary
// commands, so an untrusted (default) cloned repo must never reach the hook
// engine — this is the trust gate the historical "user-config only" ban was a
// proxy for (Workspace Trust Phase 6). A malformed project config degrades to
// nil with a stderr note rather than aborting launch, matching ResolveConfig.
func TrustedProjectHooks(cwd string, trustProject bool) *hooks.Config {
	if !trustProject {
		return nil
	}
	pc, err := LoadProjectConfig(cwd)
	if err != nil {
		fmt.Fprintf(os.Stderr, "terva: ignoring project config hooks: %v\n", err)
		return nil
	}
	if pc == nil {
		return nil
	}
	return pc.Hooks
}

// MergeHookConfigs unions user and project hooks (append, never replace): both
// sets fire, user hooks first within each phase. Returns nil when both are
// empty so callers can treat nil as "no hooks". The project argument is
// expected to be nil unless the workspace is trusted (TrustedProjectHooks).
func MergeHookConfigs(user, project *hooks.Config) *hooks.Config {
	if user == nil && project == nil {
		return nil
	}
	merged := &hooks.Config{}
	if user != nil {
		merged.PreToolUse = append(merged.PreToolUse, user.PreToolUse...)
		merged.PostToolUse = append(merged.PostToolUse, user.PostToolUse...)
	}
	if project != nil {
		merged.PreToolUse = append(merged.PreToolUse, project.PreToolUse...)
		merged.PostToolUse = append(merged.PostToolUse, project.PostToolUse...)
	}
	if len(merged.PreToolUse) == 0 && len(merged.PostToolUse) == 0 {
		return nil
	}
	return merged
}

// TrustedProjectMCP returns the nearest project config's MCP servers ONLY when
// the workspace is trusted; otherwise nil. Starting an MCP server is a
// subprocess spawn, so an untrusted (default) cloned repo's servers must never
// start (Workspace Trust Phase 6). A malformed project config degrades to nil
// with a stderr note rather than aborting launch.
func TrustedProjectMCP(cwd string, trustProject bool) *mcp.Config {
	if !trustProject {
		return nil
	}
	pc, err := LoadProjectConfig(cwd)
	if err != nil {
		fmt.Fprintf(os.Stderr, "terva: ignoring project config mcp: %v\n", err)
		return nil
	}
	if pc == nil {
		return nil
	}
	return pc.MCP
}

// MergeMCPConfigs merges user and project MCP server sets, USER WINS on a name
// collision: a trusted project may ADD servers but never replace one the user
// defined, so a repo can't shadow a user's server name with its own subprocess.
// Returns nil when neither set has servers. The project argument is expected to
// be nil unless the workspace is trusted (TrustedProjectMCP).
func MergeMCPConfigs(user, project *mcp.Config) *mcp.Config {
	if (user == nil || len(user.Servers) == 0) && (project == nil || len(project.Servers) == 0) {
		return nil
	}
	merged := &mcp.Config{Servers: map[string]mcp.ServerConfig{}}
	// Project first so user entries overwrite on collision (user wins).
	if project != nil {
		for name, sc := range project.Servers {
			merged.Servers[name] = sc
		}
	}
	if user != nil {
		for name, sc := range user.Servers {
			merged.Servers[name] = sc
		}
	}
	if len(merged.Servers) == 0 {
		return nil
	}
	return merged
}

// unionStrings returns the de-duplicated union of a and b, preserving
// a's order then b's new entries.
func unionStrings(a, b []string) []string {
	seen := make(map[string]bool, len(a)+len(b))
	out := make([]string, 0, len(a)+len(b))
	for _, s := range append(append([]string{}, a...), b...) {
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	return out
}

// AuthStoreFor returns the auth.Store backed by AuthPath().
//
// One Store per path, shared. A Store serializes its writers with a mutex it
// OWNS, so minting a fresh one per call — which this used to do — handed every
// caller a private lock and ordered nothing between them: two goroutines
// refreshing two providers' tokens each read the file, each changed their own
// field, and each wrote the whole document back over the other's work.
//
// Keyed by path because TERVA_HOME is redirectable (project scoping, tests):
// two paths are two files and must not share a lock, and a test that points
// TERVA_HOME somewhere new must not inherit the previous home's Store.
var (
	authStoresMu sync.Mutex
	authStores   = map[string]*auth.Store{}
)

func AuthStoreFor() *auth.Store {
	path := AuthPath()
	authStoresMu.Lock()
	defer authStoresMu.Unlock()
	if s, ok := authStores[path]; ok {
		return s
	}
	// The codec makes loads decrypt and saves encrypt once a secrets key
	// exists (terva secret init); with no key configured it is inert and the
	// store reads/writes plaintext exactly as before. See config/secrets.go.
	s := auth.NewStoreWithCodec(path, SecretsCodec())
	authStores[path] = s
	return s
}

func KimiCLIFallbackDisabled() bool {
	_, err := os.Stat(KimiCLIFallbackDisabledPath())
	return err == nil
}

func SetKimiCLIFallbackDisabled(disabled bool) error {
	path := KimiCLIFallbackDisabledPath()
	if !disabled {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	if err := privfs.MkdirAll(filepath.Dir(path)); err != nil {
		return err
	}
	return privfs.WriteFile(path, []byte("disabled\n"))
}

func LoadKimiCodeCLIToken() *auth.OAuthToken {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil
	}
	b, err := os.ReadFile(filepath.Join(home, ".kimi", "credentials", "kimi-code.json"))
	if err != nil {
		return nil
	}
	var raw struct {
		AccessToken  string  `json:"access_token"`
		RefreshToken string  `json:"refresh_token"`
		TokenType    string  `json:"token_type"`
		ExpiresAt    float64 `json:"expires_at"`
		Scope        string  `json:"scope"`
		ExpiresIn    float64 `json:"expires_in"`
	}
	if err := json.Unmarshal(b, &raw); err != nil || raw.AccessToken == "" {
		return nil
	}
	sec := int64(raw.ExpiresAt)
	nsec := int64((raw.ExpiresAt - float64(sec)) * 1e9)
	return &auth.OAuthToken{
		AccessToken:  raw.AccessToken,
		RefreshToken: raw.RefreshToken,
		TokenType:    raw.TokenType,
		Scope:        raw.Scope,
		ClientID:     auth.KimiOAuth.ClientID,
		Expiry:       time.Unix(sec, nsec),
	}
}

// LoadOAuthToken reads the current OAuth token from auth.json for the
// given provider. Returns nil if no token is stored.
func LoadOAuthToken(providerName string) *auth.OAuthToken {
	c, err := AuthStoreFor().Load()
	if err != nil {
		return nil
	}
	switch providerName {
	case "anthropic":
		if c.Anthropic.OAuth != nil {
			return c.Anthropic.OAuth
		}
	case "openai":
		if c.OpenAI.OAuth != nil {
			return c.OpenAI.OAuth
		}
	case "kimi":
		if c.Kimi.OAuth != nil {
			return c.Kimi.OAuth
		}
		if KimiCLIFallbackDisabled() {
			return nil
		}
		return LoadKimiCodeCLIToken()
	case "github-copilot":
		if c.GithubCopilot.OAuth != nil {
			return c.GithubCopilot.OAuth
		}
	}
	return nil
}

// OAuthProviderFor maps a stored-credential name to the flow that minted it.
// Providers with no OAuth route return false rather than an error, so a caller
// sweeping every stored credential can skip them without special-casing.
func OAuthProviderFor(providerName string) (auth.OAuthProvider, bool) {
	switch providerName {
	case "anthropic":
		return auth.AnthropicOAuth, true
	case "openai":
		return auth.OpenAIOAuth, true
	case "kimi":
		return auth.KimiOAuth, true
	}
	return auth.OAuthProvider{}, false
}

// RefreshIfExpired returns a usable OAuth token for the given provider,
// refreshing it when it has entered its refresh window — which is well BEFORE
// expiry (auth.OAuthToken.StaleFor), so a refresh normally happens with hours
// of the old token still valid. That margin is what a failed attempt has left
// to retry in.
//
// The refresh runs under the auth file lock and re-reads the stored token after
// acquiring it, so several instances hitting this at once cost one refresh call
// between them rather than one each. See auth.Store.RefreshOAuth for why that
// is a correctness property and not just courtesy.
//
// A failure returns the error. It does NOT return the stale token as usable:
// an access token past its expiry authenticates nothing, so handing it back
// only moves the failure to the provider, several layers away from the login
// that lapsed. Inside the refresh window but not yet expired, the current token
// still works and comes back with the error attached.
func RefreshIfExpired(providerName string, tok *auth.OAuthToken) (*auth.OAuthToken, error) {
	if tok == nil {
		return &auth.OAuthToken{}, fmt.Errorf("nil token")
	}
	if !tok.NeedsRefresh() {
		return tok, nil
	}
	if tok.RefreshToken == "" {
		return tok, fmt.Errorf("%s oauth token expired and no refresh_token available — run /login again", providerName)
	}
	op, ok := OAuthProviderFor(providerName)
	if !ok {
		return tok, fmt.Errorf("unknown provider %q", providerName)
	}

	next, err := AuthStoreFor().RefreshOAuth(providerName, func(cur *auth.OAuthToken) (*auth.OAuthToken, error) {
		if cur.RefreshToken == "" {
			return nil, fmt.Errorf("no refresh_token available — run /login again")
		}
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		minted, err := op.Refresh(ctx, cur.RefreshToken)
		if err != nil {
			return nil, err
		}
		// Preserve the refresh token if the server omitted it (Anthropic often
		// does). A server that DID send one has rotated it, and the old one is
		// spent — which is exactly why this must not be racing another instance.
		if minted.RefreshToken == "" {
			minted.RefreshToken = cur.RefreshToken
		}
		// Carry over account id (openai) / id_token across refreshes.
		if minted.AccountID == "" {
			minted.AccountID = cur.AccountID
		}
		if minted.IDToken == "" {
			minted.IDToken = cur.IDToken
		}
		return minted, nil
	})
	if err != nil {
		return next, fmt.Errorf("refresh %s: %w", providerName, err)
	}
	return next, nil
}
