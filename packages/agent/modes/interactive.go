package modes

import (
	"context"
	"fmt"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"terva.sh/terva/packages/agent/ctrlproto"
	"terva.sh/terva/packages/agent/modes/dialogs"
	"terva.sh/terva/packages/agent/modes/widgets"
	"terva.sh/terva/packages/agent/skills"
	"terva.sh/terva/packages/agent/swarm"
	"terva.sh/terva/packages/agent/tools"
	"terva.sh/terva/packages/auth"
	"terva.sh/terva/packages/i18n"
	"terva.sh/terva/packages/provider"
	"terva.sh/terva/packages/relaunch"
	"terva.sh/terva/packages/session"
	"terva.sh/terva/packages/tui"
)

// ProviderOffer names a provider+model pair the daemon holds a working
// credential for. The zero value means there is nothing to offer.
//
// A named type rather than an inline struct because it crosses a package
// boundary: the host builds one and this package renders it, and two
// separately-declared anonymous structs stay assignable only while their fields
// remain letter-identical.
type ProviderOffer struct{ Provider, Model string }

// InteractiveConfig configures the interactive loop.
type InteractiveConfig struct {
	Terminal   tui.Terminal
	Theme      tui.Theme
	Model      string
	Provider   string
	AuthMethod string // "apikey" | "oauth" — used to tag cost as (sub) in status bar
	Reasoning  string
	CWD        string

	// InlineImagesEnabled overrides terminal image rendering. nil means
	// auto-detect and render when supported; false disables; true uses
	// the detected protocol when available.
	InlineImagesEnabled *bool

	// AutoSwarmEnabled mirrors the persisted config flag at startup so
	// the /settings dialog can render the current state without
	// re-reading config.json on every open.
	AutoSwarmEnabled *bool

	// RecursiveFileSuggest mirrors the persisted recursive_file_suggest
	// flag at startup. nil or true (the default — matching the web
	// composer) fuzzy-searches the whole project tree; false opts back
	// into one-directory-at-a-time browsing.
	RecursiveFileSuggest *bool

	// RespectGitignore mirrors the persisted respect_gitignore flag at
	// startup. nil means the default (on); when false the @-mention
	// picker shows files matched by the project's root .gitignore.
	RespectGitignore *bool

	// RemoteFiles, when set, lists workspace files from the daemon (the
	// files.list verb) for the @-mention picker instead of reading local
	// disk — the attach entry point wires it when the server hello
	// advertises the files-list feature. Runs on a background goroutine.
	RemoteFiles widgets.RemoteLister

	// StatusLineRows mirrors the persisted status_line.rows layout: the
	// user's segment-ID rows for the status bar. nil means the per-mode
	// defaults. User-config only (never project-supplied).
	StatusLineRows [][]string

	// StatusLineMaxWidth is the resolved status_line.max_width cap in
	// columns: the bar lays out inside min(cols, cap). 0 means
	// uncapped. The default resolves in packages/agent/config
	// (StatusLineMaxWidth), not here.
	StatusLineMaxWidth int

	// StatusLineReserveBusyRow mirrors status_line.reserve_busy_row:
	// keep the busy line's row blank while idle instead of dropping it.
	StatusLineReserveBusyRow bool

	// StatusScripts are the user's status_line.scripts, keyed by
	// (lowercased) segment name. Code execution from config: the cli
	// only populates this from the trusted user layer — same rule as
	// Hooks.
	StatusScripts map[string]StatusScript

	// ThemeName mirrors the persisted config theme value. Empty means auto.
	ThemeName string

	// PersonaName is the agent's persona name shown in the welcome banner
	// (e.g. "Mieli"). PersonaPhonetic is its pronunciation hint, shown after
	// the name once the transient version suffix drops (e.g. "MYEH-lee");
	// empty for a custom persona whose pronunciation we can't guess. Both are
	// plumbed in from the cli so this package doesn't import agent (cycle).
	PersonaName     string
	PersonaPhonetic string
	// PersonaEmoji and PersonaAccent (a #RRGGBB) are the persona's display
	// metadata; when set they lead and tint the welcome banner. Empty falls
	// back to the theme's defaults, so a non-persona session is unchanged.
	PersonaEmoji  string
	PersonaAccent string
	// Experience is the meta-mode ("", "chat", "play"). When non-empty the TUI
	// suppresses coding chrome (the cwd path + jail/approval tags in the status
	// bar) and uses non-coding spinner/greeting flavor.
	Experience string
	// ExtensionThemes returns themes bundled with loaded extensions.
	ExtensionThemes func() []tui.ThemeOption

	SettingsStore SettingsStore

	// Ready reports whether the bound session can accept prompts at
	// startup. The TUI keeps its own copy from here on: /login sets it,
	// /logout of the current provider clears it, a session switch sets it.
	//
	// The host declares it rather than the TUI inferring it. A session id
	// resolving is not the signal — a credential-less boot has one before
	// /login, and a replay carrier binds a CarrierSession that can never
	// prompt at all. cli_ctrlproto sets it from whether a credential resolved.
	Ready bool

	// Carrier routes the TUI's control operations through the in-process
	// ctrlproto WorkspaceService (docs/proposals/archive/tui-on-ctrlproto.md).
	// CarrierSession is the resolved session id the TUI operates on. Every
	// shipping entry point sets it (cli_ctrlproto.go, replay_mode.go). The
	// nil-Carrier branches that drove Agent directly are GONE: without a Carrier
	// the control surfaces degrade (no approval picker, "unavailable"), they
	// never reach for a local gate or a *core.Agent. Do not add such a fallback
	// back — see the no-new-seam rule in carrier.go.
	Carrier        Carrier
	CarrierSession string
	// CarrierTasks enables /swarm (the tasks surface). The entry point gates it
	// on HasBaseWorkspaceTools — withheld from immersive/no-tools sessions so
	// the dashboard can't re-inject the coding skin there.
	CarrierTasks bool
	// CarrierRemote marks the carrier as a network client of another process
	// (terva attach) rather than the in-process workspace. Remote-only
	// adaptations key on it explicitly — e.g. adopting the settings surface's
	// reasoning value for the status bar, which in-process would stomp a
	// --reasoning flag override the surface can't see.
	CarrierRemote bool
	// CarrierLogin finalizes a successful in-TUI login. It refreshes the workspace's
	// credential/defaults, then ensures a current session: creating the first
	// one on a credential-less boot (current == ""), or rebuilding the live
	// session's provider client on a re-login. Returns the session the TUI
	// should be bound to. Only an in-process carrier host sets it — its
	// presence is also what marks the carrier as login-capable (a remote or
	// replay carrier leaves it nil: the daemon owns credentials there).
	CarrierLogin func(current string) (ctrlproto.SessionInfo, error)

	// CarrierUseProvider binds a session to an explicit provider+model instead
	// of logging in — the "continue on X/Y for this session" row, offered when
	// the provider config PINS has no usable credential but another one does.
	//
	// Session-scoped by contract: the implementation creates the session with
	// that pair and must not write it to config.json. Nil on a carrier with no
	// such offer (remote/replay), which simply never shows the row.
	CarrierUseProvider func(providerID, model string) (ctrlproto.SessionInfo, error)

	// ProviderSwitchOffer is the pair to put behind that row, zero when boot
	// found nothing usable to offer. Rendered only while the TUI has no
	// session, since the offer is about getting the first one open.
	ProviderSwitchOffer ProviderOffer

	InitialInput string

	// OpenSessionsOnBoot opens the /sessions picker over the freshly booted
	// session (--resume, terva attach --resume) — the same auto-open mechanic
	// as the credential-less login dialog. Esc falls through to the session
	// the boot already bound, i.e. exactly what the command would have done
	// without the flag: a fresh session for terva, the daemon's current
	// binding for attach. On a credential-less boot the login dialog opens
	// first and the picker follows the first successful login.
	OpenSessionsOnBoot bool

	// GenerateSessionTitle runs on-demand title generation for the session at
	// path and returns the persisted title — the picker's `g` binding. Blocks
	// on a model call; the TUI invokes it off the main loop. Left nil when the
	// host can't serve it (a pre-generate-title daemon on attach), and the
	// binding reports that instead of firing a method that can't land.
	GenerateSessionTitle func(path string) (string, error)

	// There is no AuthManager here any more, and nothing may put one back.
	//
	// The TUI used to hold the credential state machine and drive it directly —
	// which meant it also had to know that openai-compatible needs four fields,
	// that bedrock is not a form, and how to clear the openai/openai-codex split.
	// The web panel could not import any of that, so it knew the same things
	// separately, and the two had already drifted. /login now goes through the
	// carrier's ctrlproto.AuthController, exactly as the panel's does. A feature
	// that needs the manager adds a verb; it does not reach back through here.

	// CarrierLocal says this TUI is running on the SAME MACHINE as the workspace
	// it drives — true for the in-process carrier, false for `terva attach`.
	//
	// It decides whether a login may use the loopback flows: an OAuth callback
	// server binds a port on the DAEMON, so it is reachable exactly when the
	// browser is here too. Getting it wrong costs nothing worse than a browser
	// that opens on the wrong machine and a paste-back form that still works.
	CarrierLocal bool

	// LoggedInProviders returns the list of provider names that
	// currently have credentials. Used by /model to filter the
	// picker to only show reachable models.
	LoggedInProviders func() []string

	// FavoriteModels returns the user's favorited model keys ("provider/id"),
	// pinned and starred at the top of the /model picker. Nil-safe.
	FavoriteModels func() []string

	// SetFavoriteModel persists a favorite toggle for a "provider/id" key.
	SetFavoriteModel func(key string, on bool) error

	// HiddenModels returns the "provider/id" keys the user's visibility rules
	// keep out of the /model picker. Already expanded from the stored patterns
	// against the live catalogue, so this is flat membership like
	// FavoriteModels above. Nil-safe.
	HiddenModels func() []string

	// SetModelHidden persists a hide toggle for a "provider/id" key.
	SetModelHidden func(key string, on bool) error

	// ModelTiers reads one provider's swarm tier ladder — what each rung
	// RESOLVES to, not merely what config holds. Nil when the carrier cannot
	// serve it, in which case the /model dialog simply has no tier stage.
	ModelTiers func(provider string) (ctrlproto.ModelTiersView, error)
	// SetModelTier pins one rung. An empty model keeps the rung's built-in
	// pick and changes only the thinking level.
	SetModelTier func(provider, rung, model, reasoning string) error
	// ResetModelTier drops one rung's pin.
	ResetModelTier func(provider, rung string) error

	// TervaHome is the root directory for sessions/, used by /sessions
	// and the update-check cache.
	TervaHome string

	// AuthStore reads stored credentials for the login dialog's status
	// column. Injected rather than derived from TervaHome: credentials live
	// in the CREDENTIAL home (global even when project-scoping redirects
	// TervaHome), and the shared store is the one carrying the at-rest
	// decryption codec — a store built here by path would read an encrypted
	// auth.json as unparseable and report every provider logged out. Nil
	// leaves the status column empty, which is what a test harness with no
	// credential home wants.
	AuthStore *auth.Store

	// Version is the binary's current version (from main.version).
	// Used only for display; the update check itself is done outside
	// this package to avoid an import cycle.
	Version string

	// BootNotice, when set, renders as a one-shot note above the editor on
	// the session's first frames — e.g. "restarted — was vX, now vY" after
	// a self-restart resume. Cleared on the next prompt, like ext notes.
	BootNotice string

	// LoginNotice, when set, replaces the generic "not logged in" status line
	// on a credential-less boot with the host's actual reason.
	//
	// The generic line is a lie in the case that matters most. A LAPSED
	// subscription still has a credential on disk, so the login dialog shows a
	// ✓ beside that very provider — "not logged in" next to a checkmark, with
	// nothing saying which of the seven rows is the stale one. The host knows
	// (it holds the credential error); this carries the sentence it already has.
	LoginNotice string

	// UpdateInfoChan is an optional channel that delivers the result
	// of the github-release update check. Interactive reads at most
	// one value, drops it if the check reported nothing, and otherwise
	// surfaces a yellow "update available" banner at the top of the
	// chat. Nil channel = no banner, no startup cost.
	UpdateInfoChan <-chan UpdateInfo

	// Sandbox is the shared sandbox pointer. Toggled by /jail and /unjail.
	Sandbox *tools.Sandbox

	// LoadSession swaps the current session for the one at path. The
	// callback returns the new agent message slice so the TUI can invalidate.
	LoadSession func(path string) error

	// RenameSessionFile persists a session rename from the /sessions picker.
	// Optional: when nil the picker writes the title straight to the session
	// file (session.RenameSession). The ctrlproto entry point routes it through
	// the service so a live session's title stays in sync everywhere.
	RenameSessionFile func(path, title string) error

	// ListSessions supplies the /sessions picker's rows. Optional: when nil
	// the picker scans the session store itself (session.DescribeSessions). The
	// ctrlproto entry point routes it through the service's session group,
	// which overlays live state the file's meta line can lag behind.
	ListSessions func() []session.SessionSummary

	// The session lifecycle verbs behind the /sessions picker. Nil means this
	// frontend does not serve them — a replay carrier has no directory to move
	// anything in — and the picker then does not offer the keys at all rather
	// than offering keys that report "unavailable" after the fact.
	//
	// ArchiveSession and DeleteSession take a session FILE path (what the picker
	// rows carry); RestoreArchivedSession takes an archived session's id, which
	// is the only handle an archived transcript has.
	ArchiveSession         func(path string) error
	DeleteSession          func(path string) error
	ListArchivedSessions   func() []session.ArchivedSession
	RestoreArchivedSession func(id string) error

	// NewSession closes the current session and starts a fresh one in
	// the same cwd: the agent keeps its provider/model/tools but its
	// transcript and running cost are reset, and a new session file is
	// opened (the old one stays on disk). providerName/model are the
	// live values so the new session's metadata is accurate. Returns an
	// error if no agent is running or the session can't be created.
	//
	// Optional: when nil, /new reports a clear error instead of no-oping.
	NewSession func(providerName, model string) error

	// (ChangeCWD switched the running session's working directory, rebuilding
	// the agent against the new cwd. Only the direct driver ever supplied it;
	// a carrier session is PINNED to its directory — sessions, trust,
	// extensions and the permission policy all resolve from it — so the hidden
	// /cd now says so unconditionally, which is what it already did.)

	// Trusted is the Workspace Trust verdict for the launch cwd. When
	// false the workspace is RESTRICTED: its project extensions, skills,
	// and context files were not loaded. Interactive surfaces a one-line
	// reminder at launch (only when GatedContentPresent) telling the user
	// they can run /trust. See docs/plans/workspace-trust.md.
	Trusted bool

	// GatedContentPresent reports whether the cwd actually ships project
	// content that trust would unlock (a .terva/extensions|skills etc).
	// The untrusted reminder fires only when this is true, so a plain
	// repo never sees a trust nag.
	GatedContentPresent bool

	// JailNotice is the launch-time message about the sandbox, or "" when
	// there is nothing to say. Non-empty when a SAVED rule took the jail down
	// for this directory — a decision the user made once and would otherwise
	// only learn about from the absence of a "jailed" badge, which is no
	// signal at all. Set by the host from permissions.JailNoticeFor.
	JailNotice string

	// TrustWorkspace persists trust for the current cwd (parent=true also
	// trusts descendants), then ideally re-applies project content for
	// the session. Wired by the cli to TrustPath + an agent rebuild. nil
	// disables the /trust command (embedders/tests without the wiring).
	TrustWorkspace func(parent bool) error

	// UntrustWorkspace removes the current cwd from the trust store. nil
	// disables /untrust.
	UntrustWorkspace func() error

	// TrustAppliesLive reports that TrustWorkspace/UntrustWorkspace do the whole
	// job themselves — reload the extensions, rebuild the tools, re-render the
	// system prompt — so nothing further is needed for the change to take hold.
	//
	// It exists because /trust used to lie. The host hook was assumed to only
	// PERSIST, with the live half done here by re-cd-ing through a ChangeCWD
	// hook; a host without one therefore got "restart terva to load its project
	// extensions/skills/context". The ctrlproto hosts (the classic TUI and
	// terva attach) never had that hook and never needed it — their Trust verb
	// re-applies across every open session, daemon-side — so the message told
	// people to restart for something that had already happened, which is how a
	// working feature comes to be remembered as broken. (Being the only hosts
	// left, they took ChangeCWD's last caller with them; it is gone now.)
	TrustAppliesLive bool

	// CurrentSessionPath returns the path of the live session file
	// on disk (the one every AppendMessage writes to). Used by
	// /session export so the exporter ships the exact bytes on
	// disk. Returns an empty string when --no-session is set or
	// no session is open.
	CurrentSessionPath func() string

	// FlushSession writes any in-memory agent messages to the
	// session file that haven't been persisted yet. Called by
	// /session export right before reading the file so the
	// exported bytes reflect the full current conversation, not
	// just the rows the agent happened to write synchronously.
	// The default WriteNewTranscript-at-exit strategy means most
	// of a running session lives only in memory until the tui
	// closes; without a flush hook, /session export writes a
	// file that only has the meta row.
	FlushSession func()

	// UserModelsPath is the absolute path to $TERVA_HOME/models.json, the
	// user-override catalog layer. The /model editor (Ctrl+E) reads and
	// writes it here; empty disables editing. Plumbed in from the cli so
	// this package doesn't import agent (cycle).
	UserModelsPath string

	// PromoteModelDefault persists the model as a default in the given scope
	// ("project" -> .terva/config.json, honored only in a trusted workspace;
	// "global" -> the user config.json). It also updates the session meta.
	// Wired to Ctrl+D in the /model picker and to the post-login flow.
	PromoteModelDefault func(providerName, model, scope string) error

	// (RefreshCompatModels and RefreshModels used to live here. They had exactly
	// one caller between them — the login-success handler — and moved into
	// agent.ApplyLoginSuccess with the rest of what a login means, so the daemon
	// gets them for free rather than having to remember them. ApplyLoginStart /
	// ApplyLogin / ApplyLogout followed them there, and OnAssistant /
	// OnToolResult went with the direct driver that used to call them — the
	// carrier's event stream carries both.)

	// Extensions, if non-nil, lets users invoke extension-registered
	// slash commands (plus status segments, /context injection, panels,
	// /reload-ext). Commands declared by extensions are looked up AFTER the
	// built-in catalog so a built-in name always wins. The carrier path passes
	// a session-resolving adapter (see ExtensionHost).
	Extensions ExtensionHost

	// (The /extensions, per-extension-config and /mcp dialogs used to take
	// eleven host callbacks here — ListExtensions, SetExtension*, ApplyExtension*,
	// ListMCP, SetMCP*, ApplyMCPChange. They were the direct driver's half of
	// those dialogs, and outlived it: every one was nil under every frontend,
	// so each dialog's `case i.cfg.Carrier != nil` arm was the only reachable
	// one. The dialogs now read the extensions/mcp surfaces unconditionally.)

	// ReadLogTail returns the tail of a log file for the in-TUI log viewer
	// (the 'l' key in /extensions and /mcp). kind is "ext" or "mcp". nil
	// disables the viewer.
	ReadLogTail func(kind, name string) []string

	// (Swarm held the in-process *swarm.Swarm the direct driver ran agents on.
	// /swarm and the dashboard now drive the daemon's tasks surface — see
	// CarrierTasks — so the local engine had no caller left. The foreign-backend
	// gate the local spawn path duplicated lives on daemon-side, in
	// Workspace.AllowSpawn.)

	// SkillSnapshot, if non-nil, returns the current list of
	// discovered SKILL.md files. Re-invoked each time /skills opens
	// so the picker reflects edits made during the session.
	SkillSnapshot func() []*skills.Skill

	// ReloadSkills re-discovers skills and refreshes the live `skill`
	// tool's catalog so a SKILL.md added or edited mid-session becomes
	// loadable by name. It returns the visible set for the picker.
	//
	// Cache-safe by design: it swaps only the tool's internal list — it
	// does NOT rebuild the system prompt or change the tool registry, so
	// the prompt cache survives a reload. The trade: the model's
	// system-prompt manifest of skill names goes stale until the next
	// session, but any skill is still loadable by name (e.g. via /skill).
	ReloadSkills func() []*skills.Skill

	// ReloadSkillsAndPrompt backs /reload-skills. Like ReloadSkills it
	// re-discovers and swaps the live catalog, but it ALSO rebuilds the
	// system prompt when the manifest the model reads actually changed — so
	// a skill written this session becomes not merely loadable but VISIBLE,
	// which is what makes the model reach for it unprompted.
	//
	// Separate from ReloadSkills because the two make opposite trades. The
	// picker must never cost a prompt cache just for being opened; an
	// explicit /reload-skills may, and says so. The rebuild is conditional,
	// so the usual authoring beat — editing a body — still costs nothing.
	ReloadSkillsAndPrompt func() SkillReload

	// (LoreList, LoreFired, LoreDropped and LoreFiredReset used to live here —
	// the direct driver's half of /lore. /lore now reads the lore surface for
	// the authored entries; the fired/dropped sections the last three fed were
	// dark from the moment that driver went away. See lore_view.go for where
	// the per-turn trace actually lives on the wire.)

	// SkillCompletions, if non-nil, returns the skill names + descriptions
	// offered as `/skill <name>` argument completions. It must be CHEAP — it
	// is called every render — so it reads the live in-memory skill catalog
	// (which reloads keep current), not a disk rescan.
	SkillCompletions func() []SkillCompletion

	// ChangelogChan, if non-nil, delivers release-notes for the
	// current binary version once at startup. Interactive opens a
	// dismissible overlay when the channel produces a non-empty
	// body. Receiver fires at most once.
	ChangelogChan <-chan ChangelogPayload

	// OnChangelogDismiss, if non-nil, is called once the user
	// closes the changelog overlay. The cli wires this to a
	// MarkChangelogShown call so the same version doesn't show
	// again on the next launch.
	OnChangelogDismiss func()
}

// ChangelogPayload mirrors agent.ChangelogInfo without the import
// cycle. The cli builds one from the http response, the tui opens
// the overlay when one arrives.
type ChangelogPayload struct {
	Version string
	Body    string
	URL     string
}

// SettingsStore persists user-toggleable settings surfaced by /settings.
type SettingsStore interface {
	SetInlineImages(enabled bool) error
	SetRecursiveFileSuggest(enabled bool) error
	SetRespectGitignore(enabled bool) error
	SetTheme(name string) error
	// SetStatusLineRows persists the status-bar segment layout; nil
	// clears it back to the built-in per-mode defaults (preserving any
	// configured status scripts).
	SetStatusLineRows(rows [][]string) error
}

type Interactive struct {
	cfg  InteractiveConfig
	view *tui.View
	ed   *tui.Editor
	// rend's internal frame/viewport state is not thread-safe. It is
	// main-loop-only state, like ed and the dialogs: every rend call
	// after Run's startup happens on the Run goroutine (SIGWINCH is
	// marshalled there via the resize channel; off-main goroutines go
	// through runOnMain).
	rend *tui.Renderer

	// lastProgressBusy is the busy state last announced to the terminal as an
	// OSC 9;4 progress indicator. Main-loop-only like rend, and read/written
	// only by emitProgress, which redraw drives.
	lastProgressBusy bool

	// Terminal teardown state: restoreRaw leaves raw mode (from EnterRaw);
	// teardownOnce makes teardownTerminal safe to reach from both Run's exit
	// defer and the self-restart pre-exec hook; shuttingDown stops new
	// frames once teardown has begun (redraw checks it).
	restoreRaw   func() error
	teardownOnce sync.Once
	shuttingDown atomic.Bool
	// handoff, when set, lends stdin to a guest full-screen application
	// (the /ticket command hands the terminal to git-ticket's own UI).
	// The input goroutine reads it on every byte, so it is atomic rather
	// than mu-guarded: mu is held across redraws, and the reader must
	// never wait on a repaint to find out where a keystroke goes.
	// interactive_handoff.go explains why one reader forwards bytes
	// instead of the guest reading the terminal itself.
	handoff atomic.Pointer[handoffRoute]
	// restartFailQuit is closed by resumeAfterFailedRestart only when a failed
	// self-restart leaves the terminal unrecoverable (raw mode won't re-enter);
	// the main loop selects on it to exit cleanly. Buffered/closed once.
	restartFailQuit chan struct{}

	mu sync.Mutex
	// turns owns the turn lifecycle: the agent pointer, the busy
	// flag, the active turn's cancel, the unified prompt queue, the
	// streaming typewriter, and the pacer — behind its own leaf lock
	// so submit-or-queue and turn-end transitions are atomic. See
	// turn_engine.go for the lock discipline (i.mu → engine.mu is
	// the one allowed nesting; never the reverse).
	turns     *turnEngine
	toolCalls map[string]*tui.ToolCallView
	toolOrder []string
	// reasoning is the model's live thinking summary for the turn in flight,
	// accumulated from reasoning_delta. It is deliberately NOT part of the
	// transcript: it renders on its own row above the status bar while the
	// turn runs and is dropped when the turn ends, so nothing about it reaches
	// scrollback, the session file, or a resumed session.
	reasoning    string
	statusErr    string
	statusOK     string
	liveBlock    []string // live streaming/tool progress rendered outside scrollback
	helpBlock    []string // rendered above the chat when /help was typed
	cumUsage     provider.Usage
	lastCtxInput int // input_tokens of the most recent turn — approximates current context size
	dirty        chan struct{}
	// resize coalesces SIGWINCH callbacks onto the main loop. The
	// signal handler runs on its own goroutine; letting it call
	// redraw() directly raced the main loop's unlocked editor and
	// renderer state (caught by the -race harness), so it only pokes
	// this buffered-1 channel and the main loop does the real work.
	resize chan struct{}
	// actions marshals work onto the main Run() goroutine. Off-main
	// goroutines (spawned extension command invocations, the auth-code
	// submit goroutine, host hooks) enqueue a closure here instead of
	// touching main-loop-only state directly — tui.Editor and the
	// dialogs have no internal locking and are otherwise only mutated
	// from the key loop. The main select loop drains and runs each
	// func on the main goroutine. Buffered so a burst of enqueues from
	// a background goroutine doesn't block it; runOnMain falls back to
	// running inline only when the channel is full (best-effort).
	actions          chan func()
	scrollOffset     int // rows from the bottom; 0 = pinned to latest
	prevScrollOffset int // last value redraw snapped against; tracks intent

	// prevChatLen and prevChatCols track the chat buffer's size at the
	// last redraw so that when content grows below the user's viewport
	// while they're scrolled up reading history, we can bump
	// scrollOffset by exactly the growth and keep the visible content
	// pinned. Without this, every streamed line shifts the visible
	// window down through the buffer (because scrollOffset is measured
	// from the bottom) and the user's reading position drifts upward
	// and off the top.
	prevChatLen     int
	prevChatCols    int
	prevChatRows    int
	prevOverlayOpen bool

	// chatCache stores the built transcript/status-note rows for idle
	// frames. Editor typing changes only the bottom input region, so
	// reusing this cache avoids copying/walking/reassembling a long
	// session on every keypress.
	chatCache      []string
	chatCacheKey   chatCacheKey
	chatCacheValid bool

	// runCtx is the top-level context passed to Run(). Follow-up turns
	// drained from the queue are started against this context so they
	// survive past the ctx of the key event that enqueued them.
	runCtx context.Context

	// pendingPostCompactNote is a status_ok message to surface after
	// a successful auto-compact pass triggered by a 413 or by the
	// pre-turn fraction guard. Cleared by runCompact once shown.
	pendingPostCompactNote string

	// updateInfo is the result of the async update check. Zero value
	// while the check hasn't completed or nothing is available.
	updateInfo UpdateInfo

	dialog            *dialogs.LoginDialog
	modelDialog       *dialogs.ModelDialog
	modelEditDialog   *dialogs.ModelEditDialog
	extensionsDialog  *dialogs.ExtensionsDialog
	memoryDialog      *dialogs.MemoryDialog
	extConfigDialog   *dialogs.ExtConfigDialog
	mcpDialog         *dialogs.MCPDialog
	logDialog         *dialogs.LogDialog
	contextDialog     *dialogs.ContextDialog
	usageDialog       *dialogs.UsageDialog
	resetsDialog      *dialogs.ResetsDialog
	rescueDialog      *dialogs.RescueDialog
	sessionDialog     *dialogs.SessionDialog
	swarmDialog       *dialogs.SwarmDialog
	jumpDialog        *dialogs.JumpDialog
	copyDialog        *dialogs.CopyDialog
	btwDialog         *dialogs.BtwDialog
	skillsDialog      *dialogs.SkillsDialog
	reasoningDialog   *dialogs.ReasoningDialog
	changelogDialog   *dialogs.ChangelogDialog
	permissionsDialog *dialogs.PermissionsDialog
	confirmDialog     *dialogs.ConfirmDialog
	questionDialog    *dialogs.QuestionDialog
	logoutDialog      *dialogs.LogoutDialog
	connectDialog     *dialogs.ConnectDialog
	settingsDialog    *dialogs.SettingsDialog
	sessionOpsDialog  *dialogs.SessionOpsDialog
	sessionTreeDialog *dialogs.SessionTreeDialog
	extPanel          *dialogs.ExtPanelDialog
	tasksDialog       *dialogs.TasksDialog
	worktreeDialog    *dialogs.WorktreeDialog
	workflowDialog    *dialogs.WorkflowDialog
	sharedDialog      *dialogs.SharedDialog

	// overlays is the priority-ordered modal registry: key routing,
	// rendering, cursor ownership, and tick animation for every
	// dialog above all derive from this one slice. See
	// overlay_registry.go.
	overlays []overlayEntry

	// keymap is the global key-binding table (chords that work
	// outside dialogs and popups). See keymap.go.
	keymap []globalBinding

	suggest     *slashSuggester
	fileSuggest *widgets.FileSuggester
	spin        *widgets.Spinner

	// parkedTurn is the 1-based turn number the viewport is currently
	// scrolled to by /jump. 0 = not parked, showing the tail as usual.
	// Rendered as a muted footer at the bottom of the chat so users
	// don't forget they're looking at history.
	parkedTurn  int
	parkedTotal int

	// inputHistoryIndex is -1 when not browsing history. When the
	// editor is empty, Left/Right can walk previous user prompts for
	// quick manual testing without stealing normal cursor movement in
	// non-empty input.
	inputHistoryIndex int

	// inputLog records everything submitted from this keyboard, in
	// order: prompts, `!shell` escapes, and `/slash` commands alike.
	// The transcript can only supply the prompts — a `!` escape and a
	// slash command never become messages — so recall used to skip
	// them entirely and a command could not be re-run without retyping
	// it. inputHistory() splices this over the transcript-derived tail
	// to put commands back inline with the prompts they sat between.
	// Guarded by mu: appended from the main loop, cleared by
	// SwitchCarrierSession on the session-load goroutine.
	inputLog []inputLogEntry

	// lastCtrlC is when the user last pressed ctrl+c. The first press
	// clears the editor / cancels a turn / shows a hint; a second press
	// within ctrlCExitWindow exits. Mirrors the python-repl convention.
	lastCtrlC time.Time

	// welcomeStart is when the interactive run began. The welcome
	// banner shows the binary version for welcomeVersionDuration
	// after this point and reverts to plain text after.
	welcomeStart time.Time

	// costBaseAt / costBase anchor the status bar's burn rate: the
	// instant this run's cost-meter epoch began and the cumulative
	// cost already accrued at that instant. A resumed session preloads
	// its whole history's cost into cumUsage, which must not count
	// toward the live $/hr. Guarded by i.mu (snapshotted per frame);
	// reset on /new and on session load.
	costBaseAt time.Time
	costBase   float64

	// lastStatusMinute throttles the idle minute-boundary repaint that
	// keeps the status bar's minute-granular text (↻ countdowns, burn
	// rate) fresh. Main-goroutine only.
	lastStatusMinute time.Time

	// gitInfo is the async prober's latest snapshot of the working
	// directory's repository state (status-bar git segment). Guarded
	// by i.mu. gitPoke requests an out-of-band probe (turn end, /cd);
	// buffered-1 so pokes coalesce like the resize channel.
	gitInfo tui.GitInfo
	gitPoke chan struct{}

	// editsAdded/editsRemoved tally lines the agent's edit/write tools
	// changed this session (status-bar edits segment). Guarded by
	// i.mu; reset on the same epochs as the burn rate.
	editsAdded   int
	editsRemoved int

	// scriptSegs holds each status script's latest output (guarded by
	// i.mu); scriptFailing tracks failure streaks so a broken script
	// notes once, not per run. scriptPoke coalesces runner triggers;
	// scriptExec is the exec seam (nil = real shell execution).
	scriptSegs    map[string]string
	scriptFailing map[string]bool
	scriptPoke    chan struct{}
	scriptExec    scriptExec

	// personaAccentRGB is cfg.PersonaAccent parsed once at
	// construction; nil when the persona has no accent color.
	personaAccentRGB *tui.TerminalColor
	// welcomeGreeting is the rotating tagline (Theme.Greeting), picked
	// once at startup so it stays stable across re-renders.
	welcomeGreeting string

	// extNotes are one-shot styled lines pushed by extensions via
	// Notify / Display. They live above the editor (just below the
	// transcript) until cleared by /clear or another reset.
	extNotes []string

	// notesByKey records, per ReplaceNote key, the exact rendered lines that
	// key currently owns in extNotes — the bookkeeping that lets a note which
	// tracks a CHANGING fact (the swarm's live worktree leases) rewrite itself
	// instead of stacking one superseded claim per change.
	//
	// Cleared with extNotes by resetNotes, never on its own: an entry that
	// outlives its line makes the next rewrite append a duplicate.
	notesByKey map[string][]string

	// stallNudges counts stuck-loop nudges in the current run so the "loop
	// detected" note coalesces into ONE line that counts up, instead of stacking
	// a note per nudge (a wedged run fires many). Tied to the note's presence in
	// extNotes: it resets implicitly when those clear on the next prompt.
	stallNudges int

	// stallRefusals is the same counter for the rung the detector ACTS on — calls
	// answered without being dispatched. Counted apart from the nudges above
	// because "nudged 9×" and "refused to run it 3×" describe different things
	// terva did, and collapsing them into one line would hide the second.
	stallRefusals int

	// shellBlock holds the rendered terminal-log lines of the most
	// recent !command shell escape. It lives below the transcript
	// (under extNotes) until the user sends their next prompt or runs
	// Idle next-step suggestion (docs/proposals/idle-suggestions.md stage 3).
	// nextStepEnabled is the gate; nothing sets it yet, so the trigger is inert
	// until the setting lands in stage 4 — no commit on this branch spends a
	// completion the user did not ask for. nextStepArmedAt is the reply that is
	// waiting out its silence (zero = nothing armed, which is also how a spent
	// arm is recorded, giving once-per-reply). nextStepTurnBad marks a turn that
	// ended cancelled or failed, so its close does not arm one.
	nextStepEnabled  bool
	nextStepArmedAt  time.Time
	nextStepTurnBad  bool
	nextStepInFlight bool
	// lastInputAt is the last keystroke of any kind, which is what the idle
	// window is measured from.
	lastInputAt time.Time

	// The persisted composer draft (interactive_draft.go). composerDraft is a
	// MIRROR of the editor, refreshed on the main loop, because the paths that
	// save on the way out (session switch, exit) run off it and the editor has
	// no mutex. composerDraftSource tags it user/suggestion. composerDraftAt is
	// when the mirror last changed, which is what the debounce measures.
	// composerDraftSaved is the value the daemon already holds, so an unchanged
	// composer costs no writes. Guarded by mu.
	composerDraft            string
	composerDraftSource      string
	composerDraftAt          time.Time
	composerDraftSaved       string
	composerDraftSavedSource string
	composerDraftInFlight    bool

	// /clear. shellRunning is true while a !command is executing; it
	// shares the turn engine's busy slot so esc cancels it and no turn or
	// other shell escape can start while one is in flight.
	shellBlock   []string
	shellRunning bool

	// sessionLoading is true while a /sessions selection is being read
	// on a background goroutine. Keeping this off the input goroutine
	// lets ctrl+c/exit remain responsive for very large JSONL sessions.
	sessionLoading bool

	// pendingRescuePrompt / pendingRescueImages stash the prompt and
	// images that should be re-run after the user picks a model in
	// the rescue dialog. Cleared once applyRescueSelection consumes
	// them (or when the dialog is dismissed via esc).
	pendingRescuePrompt string
	pendingRescueImages []provider.ImageBlock

	// clipboardImages holds images pasted via ctrl+v / the /paste command
	// this turn, each tied to a visible "[clipboard image #N]" marker in the
	// editor. On submit, preparePromptWithClipboardImages attaches the ones
	// whose marker survived and drops the rest; cleared after every submit.
	// UI-goroutine only (key/slash handlers and submit), so no mutex.
	clipboardImages []clipboardImageAttachment

	// readClipboardImage reads the system clipboard's image, and nil means
	// tui.ReadClipboardImagePNG. The seam exists so a test can drive the
	// paste handlers without a real clipboard: under WSL the real reader
	// spawns PowerShell, which no test may depend on.
	readClipboardImage func() ([]byte, bool, error)

	// clipImageSeq numbers the "[clipboard image #N]" markers. A plain
	// len(clipboardImages)+1 would restart at #1 whenever the pending list
	// empties — which it does when a draft is stashed — and two attachments
	// carrying the same marker text can't be told apart at submit time (the
	// first match strips every occurrence; the second image silently drops).
	// The counter resets only when no attachment anywhere (pending or
	// stashed) still holds a marker. UI-goroutine only, like the list.
	clipImageSeq int

	// stash is the parked draft (ctrl+s): the full editor state plus the
	// clipboard images that were pending when it was set aside. Nil when
	// nothing is parked. stashHintArmed is the discoverability nudge: set
	// once the user has typed a bit of a reply WHILE a turn is in flight —
	// the situation the stash exists for — and it survives the turn's end,
	// which is exactly when the agent's question lands and the user needs
	// the hint. Both are main-loop-only state, like ed.
	stash          *draftStash
	stashHintArmed bool

	// withdrawDraft is the editor state the in-flight prompt was dispatched
	// from, held so a withdrawal can put it back (withdraw_restore.go).
	// Main-loop-only, like ed and stash.
	withdrawDraft *withdrawableDraft

	// carrierPerm / carrierAsk track the ctrlproto path's pending
	// permission/ask round-trips by wire id, so an EventPermissionResolved /
	// EventAskResolved (another client answered; the turn cancelled) can
	// dismiss the matching dialog entry instead of leaving it up to
	// double-answer. Guarded by mu; carrier mode only.
	carrierPerm map[string]*dialogs.ConfirmRequest
	carrierAsk  map[string]*dialogs.QuestionRequest

	// carrierPumpCancel cancels the pump's CURRENT subscription (not the
	// whole pump): SwitchCarrierSession re-points cfg.CarrierSession and then
	// fires this, and the supervisor loop re-subscribes to the new session.
	// Guarded by mu; carrier mode only.
	carrierPumpCancel context.CancelFunc

	// carrierLastPrompt/Images track the running turn's user prompt for the
	// rescue picker (the wire "error" event carries no prompt). Set at
	// dispatch; the prompt also refreshes from user_message events so turns
	// this client didn't dispatch (daemon queue restarts) stay rescuable —
	// images only survive for locally-dispatched turns (raw bytes don't ride
	// the event wire). Guarded by mu; carrier mode only.
	carrierLastPrompt string
	carrierLastImages []provider.ImageBlock

	// carrierApprovalMode caches the daemon-side gate's approval mode for the
	// status-bar badge (fetching a surface per frame would be absurd).
	// Refreshed on snapshot (every (re)subscribe) and on the daemon's
	// surface_updated("settings") broadcast. Guarded by mu.
	carrierApprovalMode string

	// carrierClassifierMode caches the daemon-side gate's screening mode for
	// the status-bar badge, fed from the same settings surface as the approval
	// mode above. It is read-only on that surface — the classifier is set in
	// user config, never over the wire — so this only ever mirrors. Guarded by mu.
	carrierClassifierMode string

	// carrierAdvisor caches the route of the session's advisor model for the
	// status-bar badge, as "provider model", from the same settings surface.
	// Empty while the session holds no advisor tool. Guarded by mu.
	carrierAdvisor string
	// carrierTierProviders mirrors the tier_providers item of the daemon's
	// settings surface, and is empty while no rung names another provider.
	// Guarded by mu.
	carrierTierProviders string
	// carrierSwarmPosture mirrors the session's swarm posture from the
	// daemon's settings surface while it is orchestrator, and is empty
	// otherwise. Guarded by mu.
	carrierSwarmPosture string

	// shellResultContext caches the daemon's shell_result_context engine feature
	// (default OFF), refreshed alongside the approval mode above. Read before a
	// "!" escape's output is sent, so output the daemon would discard never goes
	// on the wire at all — with `terva serve` that daemon can be on another host,
	// and `!cat ~/.aws/credentials` reaching it before being dropped there is the
	// whole thing this feature is careful about. Guarded by mu.
	shellResultContext bool

	// The bound session's wire-reported metadata the status bar reads every
	// frame: the transcript path (sess segment — cached here so an attached
	// client doesn't RPC per repaint), the model's context window (ctx gauge
	// denominator — the daemon's catalog is authoritative; a version-skewed
	// attach client's local lookup may disagree), and the subscription flag
	// (the "(sub)" cost tag). Captured wherever a full SessionInfo lands:
	// every binding snapshot, session_updated events, and
	// SwitchCarrierSession's resume. Guarded by mu.
	carrierSessPath     string
	carrierCtxWindow    int
	carrierSubscription bool
	// carrierReasoning is THIS session's thinking override as the wire last
	// reported it, or "" when the session simply follows the global setting.
	//
	// It is a cache because the status bar repaints on every frame and the
	// authoritative read (sessionReasoning) is a ResumeSession round trip. The
	// bar showed i.cfg.Reasoning — the GLOBAL — until this existed, so /thinking
	// changed the level the turn ran at and the bar went on reporting the old
	// one, for exactly the sessions someone had gone out of their way to change.
	carrierReasoning string

	// carrierJailed mirrors the daemon's workspace sandbox lock for the
	// status bar's jailed badge — an attached TUI holds no Sandbox object.
	// Seeded from the server hello at attach and on every reconnect
	// (SetCarrierJailed). Guarded by mu.
	carrierJailed bool

	// carrierPanelSurface is the surface id of the daemon-backed extension
	// panel currently mirrored in the overlay ("" when the overlay is empty or
	// shows a command-result panel, which has no surface). Lets the
	// surfaces_changed close check tell the two apart. Guarded by mu.
	carrierPanelSurface string

	// carrierTaskRows caches the tasks surface for the /swarm dashboard,
	// which re-reads its snapshot every frame while open. The cache serves
	// those reads; a fetch happens only when carrierTasksStale is set — on
	// the daemon's surface_updated("tasks") broadcast (≤1 per poll tick,
	// change-driven) and when the dashboard opens. Guarded by mu.
	carrierTaskRows      []swarm.AgentSnapshot
	carrierTasksStale    bool
	carrierTasksFetching bool // one async fill in flight; render never blocks

	// carrierTaskBoard caches the per-session task-board surface (the built-in
	// task_* list) that backs the /tasks panel and the status-bar glance, both of
	// which re-read every frame. Push-filled by the pump (refreshCarrierTaskBoard)
	// on the daemon's surface_updated("taskboard") broadcast (once per turn end)
	// and on a snapshot resync, so the render path never blocks on a fetch.
	// Guarded by mu. Distinct from carrierTaskRows, the workspace swarm dashboard.
	// Cached as ctrlproto items; taskBoardRows maps them to tasks.Task for the
	// shared renderers.
	carrierTaskBoard []ctrlproto.TaskBoardItem
	// carrierGoal caches the bound session's goal for the status chip and
	// /goal status. The goal event and each goal verb's result fill it, and a
	// snapshot refreshes it (refreshCarrierGoal). goalReported is the start
	// time of each goal whose end report was written or is not owed, by
	// UnixNano, so one goal reports once whatever order its views arrive
	// in. Guarded by mu.
	carrierGoal  *ctrlproto.GoalView
	goalReported map[int64]bool
	// goalSeenOpen is the start time of the last goal this client saw
	// running or paused. A refresh that finds that goal ended leaves its
	// report to the end event. Guarded by mu.
	goalSeenOpen time.Time
	// carrierTaskBoardSession is the session id carrierTaskBoard was filled for.
	// The board fetch is async (refreshCarrierTaskBoard runs off the pump), so a
	// switch can land while a fetch is in flight; keying the cache lets a commit
	// verify it still matches the live session before landing, and lets reads
	// ignore a board left over from a previous binding. Guarded by mu.
	carrierTaskBoardSession string
	// carrierMemory caches the durable-memory surface for the status glance,
	// filled by the pump (refreshCarrierMemory) and read every frame. Same
	// push-fill contract as the task board: the render path never fetches.
	// Nil means memory is off in this session, or nothing has been fetched yet —
	// both render as no glance, which is the honest answer for each.
	carrierMemory        *ctrlproto.MemoryView
	carrierMemorySession string

	// carrierWorktrees caches the "worktrees" surface (the built-in worktree
	// engine's list + collect view) backing /worktree and the status glance.
	// No push event exists for worktree changes: filled on session bind, on
	// /worktree open, and on the panel's r key (worktree_view.go). Guarded by
	// mu; keyed by session like the task board above.
	carrierWorktrees        *ctrlproto.WorktreeView
	carrierWorktreesSession string

	// sharedPreviews caches the image bytes fetched for a shared-file card,
	// keyed by share id, plus the ids already asked for (fetched) so a card that
	// is on screen every frame produces exactly one request per share.
	//
	// fetched is separate from the byte map on purpose: it also remembers the
	// asks that FAILED or came back too large, which is what stops a card the
	// daemon cannot serve from re-requesting on every repaint forever.
	//
	// Keyed by session like the caches above, and dropped on a session switch:
	// a share id is only meaningful inside the conversation that produced it.
	sharedPreviews        map[string][]byte
	sharedPreviewsFetched map[string]bool
	sharedPreviewsSession string

	// sharedPaths caches where each share on screen lives on this machine,
	// keyed by share id, for the path row of a transcript card. It comes from
	// the same shared.list answer the /shared panel reads, asked for when a
	// card appears rather than when the panel opens.
	//
	// sharedPathsAsked is the claim, as sharedPreviewsFetched is for the
	// bytes: it also remembers an id the listing did not return (a swept
	// file), which stops a card from re-listing the store on every repaint.
	//
	// Filled on a local carrier only, and keyed by session like the rest.
	sharedPaths        map[string]string
	sharedPathsAsked   map[string]bool
	sharedPathsSession string

	// sharedCardRev counts every change to what the cards draw from the two
	// caches above: a preview's bytes landing, a path landing, a session
	// switch dropping both. Guarded by mu.
	//
	// 🔑 It exists for the idle chat cache (chatCacheKey). That cache is keyed
	// on the transcript revision, and this data arrives through the carrier
	// after the card is drawn without moving it. Without the count, a share on
	// a resumed session keeps the card it was first painted with.
	sharedCardRev uint64

	// sharedFiles caches the shared.list answer backing the /shared panel.
	// Filled on open and on the panel's r key: no push event exists for a
	// share landing, so the panel's freshness is the same as /worktree's.
	// Keyed by session for the reason every cache above is.
	sharedFiles        []ctrlproto.SharedFileEntry
	sharedFilesSession string

	// workflowRuns / workflowView cache the /workflows panel's two fetches.
	// Workspace-scoped, not session-scoped (a run belongs to the host, not to a
	// conversation), so unlike the worktree cache above there is no session key
	// to invalidate against.
	workflowRuns []ctrlproto.WorkflowRunInfo
	workflowView *ctrlproto.WorkflowRunView

	// carrierMessages is the pump-owned transcript on the carrier path —
	// the wire twin of the crutch agent's Messages(), and what buildChat
	// renders in carrier mode. Snapshots replace it wholesale (they ride
	// every subscribe and the daemon re-broadcasts one after compact,
	// auto-compact, and clear); user_message/assistant_message events
	// append; tool_result events fold into a trailing RoleTool message,
	// mirroring core.Agent's per-step batching in executeTools.
	// carrierMessagesRev bumps on every mutation and keys the chat render
	// cache where the legacy path uses agent.Revision(). Guarded by mu.
	carrierMessages    []provider.Message
	carrierMessagesRev int

	// Compaction scrollback (docs/proposals/scrollback-history.md). A compaction
	// replaces the transcript with a summary plus a short tail, which — before this
	// — simply deleted the conversation from the screen. The turns are still in the
	// session file, so conversation.reveal pages them back.
	//
	// revealed holds them, DISPLAY-ONLY, prepended to carrierMessages at the render
	// site. Kept out of carrierMessages on purpose: that field is the wire twin of
	// what the model sees, and nothing that is not in the model's context belongs in
	// it. It also means a snapshot — which lands at the end of EVERY turn and
	// replaces carrierMessages wholesale — cannot silently throw the user's history
	// away.
	//
	// revealAnchor is the summary text of the live divider the reveals hang off, so
	// a snapshot can tell "same checkpoint, keep them" from "auto-compact ran, these
	// are stale" (the summary is written by the checkpoint that produced it).
	//
	// revealNext is the ordinal to ask for next; revealClear is set when a /clear
	// sits behind it, which STOPS the automatic walk — crossing one is a deliberate
	// act (/reveal), not something scrolling does for you. Guarded by mu.
	revealed     []provider.Message
	revealAnchor string
	revealNext   int
	revealClear  bool
	revealDone   bool
	revealBusy   bool

	// The first-paint tail cap, in three steps, because the transcript now
	// arrives from the pump instead of off a crutch agent at construction:
	//
	//   armed    — on every session bind (construction, SwitchCarrierSession)
	//   resolved — when the bind's first snapshot replaces the transcript,
	//              setCarrierTranscript decides the limit from its length
	//   applied  — by buildChat, on the main goroutine, because i.view is
	//              the renderer's and must not be written from the pump
	//
	// carrierTailPending is -1 when there is nothing to apply. Guarded by mu.
	carrierTailArmed   bool
	carrierTailPending int

	// carrierSeedArmed is the same one-shot, for the cost/context meters that
	// the binding's first snapshot hydrates from SessionInfo. Guarded by mu.
	carrierSeedArmed bool

	// carrierUsage mirrors the provider's subscription picture (plan and
	// rate-limit windows, credits) from the usage.snapshot verb — the wire twin
	// of the crutch agent's Usage(). Refreshed once per turn, once per binding,
	// mid-turn on (throttled) usage events, and when /usage opens. The status
	// bar reads it every frame. Guarded by mu.
	carrierUsage ctrlproto.UsageInfo

	// carrierUsageFetched is when a mirror refresh was last kicked off, for
	// the mid-turn throttle: a tool-heavy turn emits a usage event per
	// provider call, and each refresh is a carrier round-trip. Guarded by mu.
	carrierUsageFetched time.Time

	// carrierChat mirrors the daemon's chat pane (the bridge state + the
	// registered services). The status bar reads it every frame; /connect
	// renders its picker from it. Seeded once per binding (carrierChatArmed)
	// and refreshed on surface_updated("chat"), so a bridge connected from
	// another client — or one that outlived a previous TUI — shows up here.
	// The TUI owns no bridge: the workspace does. Guarded by mu.
	carrierChat      ctrlproto.ChatView
	carrierChatArmed bool

	// carrierGhostArmed is the one-shot that retracts a standing idle offer when
	// a FRESH BINDING's first snapshot lands. The offer was computed against the
	// conversation being left, and on a composer sitting in front of a different
	// one it would still read as current.
	//
	// It is armed per binding rather than fired on every snapshot because a
	// snapshot also arrives whenever the transcript is replaced under every
	// client (compact, auto-compact, clear) — the same conversation, where the
	// offer deliberately stands. Guarded by mu.
	carrierGhostArmed bool

	// carrierDraftArmed is the same one-shot for the other direction: a FRESH
	// BINDING's first snapshot fetches that session's saved draft and puts it
	// back. Armed per binding for the same reason the retract is — a compact or
	// a clear also sends a snapshot, and re-fetching the draft there would fight
	// whatever the user has typed since. Guarded by mu.
	carrierDraftArmed bool

	// carrierResumeArmed is the same one-shot for the resume hint: a FRESH
	// BINDING's first snapshot says so when the transcript it just loaded is
	// waiting on the model rather than on the user (see core.ResumeStateOf), and
	// names /continue.
	//
	// Armed per binding for the reason the two above are, and for one more. A
	// snapshot also arrives at the END of every turn, where the transcript is
	// briefly whatever the turn left behind. Firing on each of those would put the
	// hint on screen after an ordinary reply, which is both wrong and the fastest
	// way to teach people to ignore it. Guarded by mu.
	carrierResumeArmed bool

	// carrierQueued mirrors the session's pending message queue — the wire
	// twin of the crutch agent's PendingQueuedMessages(). The daemon owns
	// the queue and broadcasts it on every mutation (queue_updated), plus on
	// every snapshot, so this is a complete mirror rather than a guess.
	// Guarded by mu.
	carrierQueued []string
	// carrierQueuedSources names the writer of each queued entry by position,
	// and is nil when a person typed them all (ctrlproto Event.QueuedSources).
	// Guarded by mu.
	carrierQueuedSources []string

	// carrierReady gates prompting: true when the bound session can accept a
	// turn. It replaced "is the crutch agent installed?", which was never
	// about the agent — the TUI nilled it on /logout and re-grabbed it on
	// /login, purely to open and close this gate. Guarded by mu.
	carrierReady bool

	// bootSessionsPending is the one-shot arming of OpenSessionsOnBoot: set
	// from cfg at construction, cleared by whichever site opens the boot
	// picker first — Run on a ready boot, or the first successful in-TUI
	// login on a credential-less one (the login dialog keeps overlay
	// priority until dismissed). Main-loop-only state, like the dialogs.
	bootSessionsPending bool

	// loginFlow is the handle of the login attempt the dialog is currently showing.
	// The daemon holds the pkce verifier against it and refuses a submit from a
	// superseded flow, so the frontend has to carry it. Main-loop-only state, like
	// the dialogs.
	loginFlow string

	// titleGenBusy serializes the picker's `g` (on-demand title generation):
	// one model call at a time, a second press while one runs is refused.
	// Main-loop-only state (set on key handling, cleared via runOnMain).
	titleGenBusy bool

	// replayState is the latest transport state of a replay session (position,
	// total, playing, speed), stashed from EventReplayState broadcasts and read
	// by the transport keys and the status-bar scrubber. Zero until the first
	// replay_state arrives (the carrier autoplays on subscribe). Guarded by mu.
	replayState ctrlproto.ReplayState
}

// welcomeVersionDuration is how long the welcome banner shows the
// version suffix before reverting to the plain headline. 1.5s is
// enough to read at a glance and keeps the splash short.
const welcomeVersionDuration = 1500 * time.Millisecond

// initialResumeTailLimit caps how many messages from a freshly-resumed
// transcript we render on the first paint. The full transcript is
// still in memory; older messages are rendered (and their cached
// lines kept for the lifetime of the View) as soon as the user
// scrolls past the rendered tail. Picked to comfortably fill the
// largest realistic terminal viewport while keeping first paint
// snappy on multi-thousand-message sessions where markdown / syntax
// highlighting dominates the redraw cost.
const initialResumeTailLimit = 80

// resumeTailExpandStep is how many additional messages the tail
// limit grows by each time the user scrolls past the currently
// rendered top. Pre-rendering this many messages on a single tick
// keeps scroll-up smooth without falling back to a one-by-one
// reveal that would feel jerky.
const resumeTailExpandStep = 80

// NewInteractive constructs an Interactive from cfg.
func NewInteractive(cfg InteractiveConfig) *Interactive {
	renderer := tui.NewRenderer(cfg.Terminal)
	renderer.SetTheme(cfg.Theme)
	i := &Interactive{
		cfg: cfg,
		view: &tui.View{
			Theme:      cfg.Theme,
			ImageProto: effectiveImageProtocol(cfg.InlineImagesEnabled),
		},
		// Prompt is the standard half-block accent bar used by chat
		// speaker labels too, so the input gutter matches the rest
		// of the UI.
		ed:                tui.NewEditor(cfg.Theme.AccentBar(cfg.Theme.Accent)),
		rend:              renderer,
		toolCalls:         map[string]*tui.ToolCallView{},
		turns:             newTurnEngine(),
		dirty:             make(chan struct{}, 8),
		resize:            make(chan struct{}, 1),
		gitPoke:           make(chan struct{}, 1),
		scriptPoke:        make(chan struct{}, 1),
		scriptSegs:        map[string]string{},
		scriptFailing:     map[string]bool{},
		actions:           make(chan func(), 64),
		dialog:            dialogs.NewLoginDialog(),
		modelDialog:       dialogs.NewModelDialog(),
		modelEditDialog:   dialogs.NewModelEditDialog(),
		extensionsDialog:  dialogs.NewExtensionsDialog(),
		memoryDialog:      dialogs.NewMemoryDialog(),
		extConfigDialog:   dialogs.NewExtConfigDialog(),
		mcpDialog:         dialogs.NewMCPDialog(),
		logDialog:         dialogs.NewLogDialog(),
		contextDialog:     dialogs.NewContextDialog(),
		usageDialog:       dialogs.NewUsageDialog(),
		resetsDialog:      dialogs.NewResetsDialog(),
		rescueDialog:      dialogs.NewRescueDialog(),
		sessionDialog:     dialogs.NewSessionDialog(),
		swarmDialog:       dialogs.NewSwarmDialog(),
		jumpDialog:        dialogs.NewJumpDialog(),
		copyDialog:        dialogs.NewCopyDialog(),
		btwDialog:         dialogs.NewBtwDialog(),
		skillsDialog:      dialogs.NewSkillsDialog(),
		reasoningDialog:   dialogs.NewReasoningDialog(),
		changelogDialog:   dialogs.NewChangelogDialog(),
		permissionsDialog: dialogs.NewPermissionsDialog(),
		confirmDialog:     dialogs.NewConfirmDialog(),
		questionDialog:    dialogs.NewQuestionDialog(),
		logoutDialog:      dialogs.NewLogoutDialog(),
		connectDialog:     dialogs.NewConnectDialog(),
		settingsDialog:    dialogs.NewSettingsDialog(),
		sessionOpsDialog:  dialogs.NewSessionOpsDialog(),
		sessionTreeDialog: dialogs.NewSessionTreeDialog(),
		extPanel:          dialogs.NewExtPanelDialog(),
		tasksDialog:       dialogs.NewTasksDialog(),
		worktreeDialog:    dialogs.NewWorktreeDialog(),
		workflowDialog:    dialogs.NewWorkflowDialog(),
		sharedDialog:      dialogs.NewSharedDialog(),
		suggest:           newSlashSuggester(),
		fileSuggest:       widgets.NewFileSuggester(),
		spin:              widgets.NewSpinner(cfg.Theme),
		inputHistoryIndex: -1,
		carrierPerm:       map[string]*dialogs.ConfirmRequest{},
		carrierAsk:        map[string]*dialogs.QuestionRequest{},
	}
	// The offer the idle trigger writes into the composer is drawn where the
	// user's own text goes, so it is dimmed to read as an offer rather than as
	// something already typed. A method value on the theme, like Prompt above,
	// so applyTheme can rebind both together.
	i.ed.GhostStyle = cfg.Theme.GhostText
	i.overlays = i.buildOverlays()
	i.keymap = i.buildGlobalKeymap()
	if cfg.PersonaAccent != "" {
		if rgb, ok := tui.ParseHexColor(cfg.PersonaAccent); ok {
			i.personaAccentRGB = &rgb
		}
	}
	// Immersive experiences default to minimal tool display: the
	// conversation is the product there, and boxed tool mechanics read
	// as stage machinery. ctrl+t cycles back to boxes (or to hidden),
	// and ctrl+o still force-expands everything.
	if cfg.Experience != "" {
		i.view.ToolDisplay = tui.ToolDisplayMinimal
	}
	i.fileSuggest.SetRecursive(cfg.RecursiveFileSuggest == nil || *cfg.RecursiveFileSuggest)
	i.fileSuggest.SetRespectGitignore(cfg.RespectGitignore == nil || *cfg.RespectGitignore)
	if cfg.RemoteFiles != nil {
		// @-file completion lists the daemon's tree over the wire; the fill
		// lands off the render path and invalidate pops the popup in.
		i.fileSuggest.SetRemoteLister(cfg.RemoteFiles, i.invalidate)
	}
	// Arm the initial binding: its first snapshot decides the first-paint
	// tail cap and seeds the cost/context meters. Neither the transcript nor
	// the meters are known yet — both arrive from the pump.
	i.carrierTailPending = -1
	i.armCarrierBind()
	i.carrierReady = cfg.Ready
	i.bootSessionsPending = cfg.OpenSessionsOnBoot
	return i
}

// teardownTerminal returns the terminal to the shell's state: stop new
// frames, erase the live status/input band (while the renderer's
// cursor/viewport state still matches what's on screen — the chat transcript
// stays in scrollback), reset the modes the session enabled (scroll region,
// kitty images, enhanced keyboard, bracketed paste, cursor), and leave raw
// mode. Once-only: it runs on Run's exit defer AND from the self-restart
// pre-exec hook — syscall.Exec skips defers, so a restart must tear down
// eagerly or the next image inherits a raw, half-painted terminal.
//
// Order matters here, and one of these sequences moves the cursor.
// TeardownLog's whole job is to leave the cursor parked on the fresh line
// below the transcript, because that is where the returning shell prints its
// prompt. DECSTBM (\x1b[r) homes the cursor to (1,1) as a documented side
// effect of setting the scrolling region — so emitting it afterwards drops the
// shell prompt at the TOP of the screen, on top of the conversation, with the
// rest of the frame still painted below it. Save and restore around it: the
// scroll region still gets reset (a stray region from rendered tool output
// would wreck the shell), but the parking survives.
func (i *Interactive) teardownTerminal() {
	i.teardownOnce.Do(func() {
		i.shuttingDown.Store(true)
		if i.rend != nil {
			i.rend.TeardownLog()
		}
		// ProgressIdle unconditionally, not only when a turn was in flight: the
		// progress indicator is terminal state that outlives the process, so a
		// terva killed mid-turn would otherwise leave a busy bar on the tab
		// forever. Clearing one that was never set is a no-op, and the helper
		// returns "" when the feature is off.
		_, _ = i.cfg.Terminal.Write([]byte(tui.SeqSaveCursor + tui.SeqResetScrollRegion + tui.SeqRestoreCursor + tui.SeqDeleteKittyImages + tui.SeqEnhancedKeyboardOff + tui.SeqBracketedPasteOff + tui.SeqShowCursor + tui.ProgressIdle()))
		if i.restoreRaw != nil {
			_ = i.restoreRaw()
		}
	})
}

// armTerminalModes enables the input/display modes the TUI runs under
// (bracketed paste, enhanced keyboard, a clean scroll region, no leftover kitty
// images). Emitted once on startup and again when recovering the terminal after
// a failed self-restart — the exact inverse of the *Off sequences teardown
// writes. It deliberately does NOT clear the screen or scrollback, so recovery
// keeps the chat transcript intact.
//
// The scroll-region reset here homes the cursor (see teardownTerminal), which
// is harmless only because both callers position the cursor themselves right
// afterwards: startup follows with a clear plus an explicit MoveTo, and the
// recovery path repaints in full. A caller that arms modes and then expects
// the cursor to have stayed put would be the exit bug over again.
func (i *Interactive) armTerminalModes() {
	_, _ = i.cfg.Terminal.Write([]byte(tui.SeqBracketedPasteOn + tui.SeqEnhancedKeyboardOn + tui.SeqResetScrollRegion + tui.SeqDeleteKittyImages))
}

// resumeAfterFailedRestart reverses the pre-exec teardown when a deferred
// self-restart exec fails and relaunch keeps this process serving (see
// relaunch.OnFailure). Without it the pre-exec hook has already set
// shuttingDown, spent teardownOnce, left cooked mode, and erased the live band —
// so the surviving process can no longer paint or read keys. This runs on the
// main loop (terminal + renderer state is main-loop-only): it re-enters raw
// mode, re-arms the modes teardown turned off, re-arms teardownOnce so a later
// real exit still restores the terminal, clears the no-frames latch, and
// repaints (TeardownLog left the renderer marked for a full redraw). If raw mode
// can't be re-entered the terminal is unusable for input, so fall back to a
// clean exit rather than claim the process can continue.
func (i *Interactive) resumeAfterFailedRestart(cause error) {
	restore, err := i.cfg.Terminal.EnterRaw()
	if err != nil {
		// Terminal is still in cooked mode (teardown restored it), so the shell
		// is usable — just end the run loop cleanly rather than live on half-torn.
		fmt.Fprintf(os.Stderr, "relaunch: restart failed (%v) and the terminal could not be recovered (%v); exiting\n", cause, err)
		select {
		case <-i.restartFailQuit:
		default:
			close(i.restartFailQuit)
		}
		return
	}
	i.restoreRaw = restore
	i.teardownOnce = sync.Once{}
	i.shuttingDown.Store(false)
	i.armTerminalModes()
	cols, rows := i.cfg.Terminal.Size()
	i.rend.Resize(cols, rows)
	i.setStatusErr(i18n.T("restart failed: %s — continuing on the current build", cause.Error()))
	i.invalidate()
}

// Run blocks until the user quits.
func (i *Interactive) Run(ctx context.Context) error {
	i.runCtx = ctx
	i.restartFailQuit = make(chan struct{})
	// Rides the one-shot note area rather than statusOK: startup already
	// competes for the status line (the restricted-workspace notice), and
	// the last writer would silently win.
	if i.cfg.BootNotice != "" {
		i.extNotes = append(i.extNotes, "  "+i.cfg.Theme.FG256(i.cfg.Theme.Accent, "↻ "+i.cfg.BootNotice))
	}

	// Streaming-repaint cap (see resolveBusyRedrawInterval). The note is
	// emitted to stderr only when overridden, so a bug report from a user
	// running a non-default rate shows it; it lands before raw mode so it
	// doesn't disturb the TUI.
	busyRedrawInterval, redrawNote := resolveBusyRedrawInterval()
	if redrawNote != "" {
		fmt.Fprintln(os.Stderr, "note:", redrawNote)
	}

	term := i.cfg.Terminal
	restore, err := term.EnterRaw()
	if err != nil {
		return err
	}
	i.restoreRaw = restore
	// Registered BEFORE the terminal teardown so it runs AFTER it (defers are
	// LIFO): the write can take a round trip to a daemon, and the user should be
	// looking at their restored shell while it happens rather than at a raw
	// screen. The session is resolved at exit time, not here — by then the user
	// may have switched several times.
	defer func() { i.flushComposerDraft(i.carrierSession()) }()
	defer i.teardownTerminal()

	// OSC 8 hyperlinks, if this terminal has them. Detected once here
	// rather than sniffed at each render: the answer cannot change
	// mid-session, and a renderer that reads the environment is a
	// renderer whose tests assert the machine they ran on.
	//
	// This is the other half of leaving selection to the terminal (see
	// below). Native selection copies what is on screen, including the
	// newlines terva's own wrap put inside a long URL — so a link that
	// wraps is neither clickable nor cleanly copyable. OSC 8 carries the
	// target out of band, which makes the wrap irrelevant to the click.
	tui.SetHyperlinks(tui.DetectHyperlinkSupport())

	// OSC 9;4 progress, on the same once-at-startup terms and for the same
	// reason. Off unless the terminal is known to implement it (or the user
	// forced it on), because an unrecognised terminal may read a bare OSC 9
	// as iTerm2's notification extension — see packages/tui/progress.go.
	tui.SetProgress(tui.DetectProgressSupport())

	// Enabling mouse reporting steals click-drag selection from the
	// host terminal (VS Code, Ghostty, iTerm). The user prefers native
	// selection over the wheel-speed boost, so we no longer turn it
	// on automatically. Wheel events fall through to the terminal's
	// own scrollback handler.
	// Keep terva on the terminal's main screen. We intentionally do not
	// enter the alternate-screen buffer (CSI ?1049h). The renderer emits
	// chat as normal terminal flow/scrollback and redraws only the live
	// input/status block on normal typing.
	i.armTerminalModes()
	_, _ = term.Write([]byte(tui.SeqClearScreenNoHome + tui.SeqClearScrollback + tui.MoveTo(1, 1)))
	// Tell the terminal our working directory (OSC 7) so "new tab / split
	// here" opens in the launch cwd instead of inheriting a stale directory
	// from an extension subprocess. Harmless on terminals that ignore it.
	if seq := tui.ReportCWD(i.cfg.CWD); seq != "" {
		_, _ = term.Write([]byte(seq))
	}

	// Self-restart (--allow-restart): syscall.Exec skips the teardown defer
	// above, so the pre-exec hook must return the terminal to the shell's
	// state eagerly — and hand the live session id to the next image so it
	// resumes this conversation instead of starting fresh. The hook fires on
	// the trigger goroutine (the tool call or control verb), but rend is
	// main-loop-only state: marshal the teardown there and wait, bounded —
	// relaunch.Delay outlasts the wait — falling back to a direct
	// once-guarded call if the main loop is wedged. Torn-down-off-main beats
	// exec'ing into a raw, half-painted terminal.
	if relaunch.Enabled() {
		relaunch.OnPreExec(func(string) {
			relaunch.SetHandoff("SESSION", i.carrierSession())
			done := make(chan struct{})
			i.runOnMain(func() { i.teardownTerminal(); close(done) })
			select {
			case <-done:
			case <-time.After(200 * time.Millisecond):
				i.teardownTerminal()
			}
		})
		// If the deferred exec fails, relaunch keeps this process serving — but
		// the pre-exec hook already tore the terminal down. Marshal a recovery
		// onto the main loop so the survived process becomes a live TUI again
		// (or exits cleanly) instead of a dead one holding a torn-down terminal.
		relaunch.OnFailure(func(err error) {
			i.runOnMain(func() { i.resumeAfterFailedRestart(err) })
		})
	}

	// Streaming pacer: drains buffered text deltas at a steady rate
	// so typewriter feel is identical across providers regardless of
	// upstream chunk size. Starts here so it lives for the whole
	// session and exits with ctx.
	go i.turns.runPacer(ctx, i.invalidate)
	go i.runGitProber(ctx)
	go i.runStatusScripts(ctx)
	// ctrlproto mode: the event pump replaces the synchronous per-turn sink —
	// one reliable subscription for the whole session (tui-on-ctrlproto.md).
	if i.cfg.Carrier != nil {
		go i.runCarrierLoop(ctx)
		// ...and its sibling on the workspace address, for the events that are
		// not about any session (workspace surfaces, locale, notices).
		go i.runWorkspaceLoop(ctx)
	}

	cols, rows := term.Size()
	i.rend.Resize(cols, rows)
	term.OnResize(func() {
		// This callback runs on the signal-handler goroutine. The
		// editor and renderer it would need are main-loop-only state,
		// so hand the event to the main loop instead of doing the
		// work here. The buffered-1 send coalesces SIGWINCH storms
		// (drag-resize) into one repaint per loop pass; the main loop
		// redraws immediately on receipt — a window resize is a
		// discrete user action where the throttled invalidate path's
		// delay would read as brokenness.
		select {
		case i.resize <- struct{}{}:
		default:
		}
	})

	if i.cfg.InitialInput != "" {
		i.ed.SetValue(i.cfg.InitialInput)
	}

	// Stamp the welcome time and schedule a one-shot redraw at the
	// expiry so the version suffix disappears on its own even if the
	// user hasn't typed anything yet.
	i.welcomeStart = time.Now()
	i.welcomeGreeting = i.cfg.Theme.Greeting()
	time.AfterFunc(welcomeVersionDuration, i.invalidate)

	// Anchor the burn-rate epoch: cost accrued before this run (a
	// resumed session's history, preloaded into cumUsage) belongs to
	// the base, not to the live $/hr.
	i.mu.Lock()
	i.costBaseAt = time.Now()
	i.costBase = i.cumUsage.CostUSD
	i.mu.Unlock()

	// The resume pin (--continue, --resume, --session) used to live here,
	// calling scrollToBottom off the crutch agent's transcript. It was a
	// no-op: everything scrollToBottom zeroes — scrollOffset, parkedTurn,
	// parkedTotal, prevChatLen, prevChatCols — is still zero this early in
	// Run, and the invalidate it also does is redundant before the first
	// paint. Verified by probe: the block ran and found every field zero.
	//
	// A real resume pin has to hang off the first snapshot, because the
	// transcript now arrives from the pump after Run has started. Nothing
	// currently needs it — the viewport starts pinned to the bottom.

	// No credential at startup? Auto-open the login dialog, and mark
	// the status line. The user can Esc out of the dialog if they
	// want to dismiss it (e.g. to check /help or /exit first). On a
	// carrier, only a login-capable host (in-process carrier, marked by
	// CarrierLogin) logs in here — a remote or replay carrier leaves it
	// nil because the daemon owns credentials (and a replay carrier has
	// no agent at all), so skip it there.
	if !i.ready() && (i.cfg.Carrier == nil || i.cfg.CarrierLogin != nil) {
		i.statusErr = i18n.T("not logged in. pick a login method below or press esc to dismiss.")
		if i.cfg.LoginNotice != "" {
			i.statusErr = i18n.T("%s — pick a login method below or press esc to dismiss.", i.cfg.LoginNotice)
		}
		i.dialog.Open(i.cfg.AuthStore)
		// After Open, which clears any previous offer. Only with a hook to run
		// it: a carrier that cannot bind a session must not advertise a row that
		// would do nothing.
		if o := i.cfg.ProviderSwitchOffer; o.Provider != "" && i.cfg.CarrierUseProvider != nil {
			i.dialog.OfferSession(o.Provider, o.Model)
		}
	} else if i.cfg.JailNotice != "" {
		// A saved rule took the sandbox down for this directory. Say it before
		// the trust nag: trust withholds capability (the safe direction, and
		// the message is an offer), while this GRANTED capability — and unlike
		// a flag, the user is not being reminded by having just typed it.
		i.statusErr = i18n.T("%s", i.cfg.JailNotice)
	} else if !i.cfg.Trusted && i.cfg.GatedContentPresent {
		// Workspace Trust reminder: the cwd ships project extensions/
		// skills/context that were NOT loaded because the directory is
		// untrusted. Tell the user once, on the status line, how to opt
		// in. No prompt/dialog (inform-don't-prompt, decision #2).
		i.statusOK = i18n.T("restricted workspace: project extensions/skills/context not loaded — /trust to load them")
	}
	// --resume: open the session picker over the fresh boot. On a
	// credential-less boot the login dialog above stays armed instead;
	// finishCarrierLogin opens the picker after the first successful login.
	// Esc closes the picker onto the session the boot already bound — what
	// the command would have done without the flag.
	if i.bootSessionsPending && i.ready() {
		i.bootSessionsPending = false
		i.openSessionsDialog()
	}

	// Input goroutine. Buffered generously so a drag-drop that the
	// terminal delivers as a burst of single-character key events
	// (no bracketed paste) can be drained in one main-loop pass
	// instead of triggering a redraw per character.
	keys := make(chan tui.Key, 256)
	go func() {
		// Routed rather than term.ReadByte directly: this goroutine is the
		// session's only reader of stdin, and a handoff borrows its bytes
		// instead of starting a second reader to race it. With no handoff
		// installed these are the terminal's own methods.
		reader := tui.NewReaderWithPeek(i.readByteRouted, i.peekByteRouted)
		for {
			k, err := reader.Read()
			if err != nil {
				return
			}
			keys <- k
		}
	}()

	// Auth events are NOT consumed here any more. A provider login is a fact about
	// the workspace, not about this frontend, and it arrives as an auth_state event
	// on the workspace address like any other — through runWorkspaceLoop, the same
	// pump the web panel's equivalent uses. That is what lets a device-code login
	// approved on a phone reach a TUI that never started it.

	// Animation ticker: drives spinner and dialog-related redraws when
	// nothing else changed. 120ms is slow enough that highlighting a huge
	// transcript doesn't spin the cpu.
	tick := time.NewTicker(120 * time.Millisecond)
	defer tick.Stop()

	// Redraw throttle: coalesce bursts of invalidate() calls so we paint
	// at most once per interval. Huge tool-result dumps can fire hundreds
	// of invalidations while the user is typing; without this, the input
	// goroutine never gets CPU and keystrokes lag.
	//
	// The interval is idleRedrawInterval normally, but widens to
	// busyRedrawInterval (the streaming-repaint cap, default 30fps) while a
	// turn is busy — the only time paints fire at high frequency. Capping
	// there cuts terminal-emulator load and SSH traffic and bounds
	// worst-case CPU, without slowing keystroke echo at an idle prompt.
	var lastRedraw time.Time
	var pendingRedraw bool
	var pendingTimer *time.Timer

	drainPending := func() {
		if pendingTimer != nil {
			pendingTimer.Stop()
			pendingTimer = nil
		}
		if pendingRedraw {
			pendingRedraw = false
			lastRedraw = time.Now()
			i.redraw()
		}
	}

	requestRedraw := func() {
		minInterval := idleRedrawInterval
		if i.turns.Busy() {
			minInterval = busyRedrawInterval
		}
		since := time.Since(lastRedraw)
		if since >= minInterval {
			// Redrawing right now subsumes any pending redraw, so clear
			// the throttle state. Without this, a pending flag stays
			// stuck at true and subsequent invalidate() calls within
			// redrawMinInterval get dropped — which is exactly how the
			// final "turn finished" frame went missing until the user
			// nudged the ui by typing or scrolling.
			if pendingTimer != nil {
				pendingTimer.Stop()
			}
			pendingRedraw = false
			lastRedraw = time.Now()
			i.redraw()
			return
		}
		if pendingRedraw {
			return // already scheduled
		}
		pendingRedraw = true
		wait := minInterval - since
		if pendingTimer == nil {
			pendingTimer = time.AfterFunc(wait, func() {
				// Poke the dirty channel so the main loop wakes and
				// drains the pending redraw on its own goroutine. We
				// can't call drainPending here directly — it touches
				// closure state shared with the main loop.
				i.invalidate()
			})
		} else {
			pendingTimer.Reset(wait)
		}
	}

	i.invalidate()

	updates := i.cfg.UpdateInfoChan  // nil-safe; nil channel blocks forever in select
	changelog := i.cfg.ChangelogChan // single-shot, see case below

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-i.restartFailQuit:
			// A failed self-restart left the terminal unrecoverable; the
			// resume path restored cooked mode and asked us to exit cleanly.
			return nil
		case k := <-keys:
			if done := i.handleKey(ctx, k); done {
				return nil
			}
			// Drain any keystrokes that arrived during this iteration.
			// VS Code (and other terminals that don't bracket drops as
			// paste) deliver a path one rune at a time — without this
			// loop the editor would render between every rune and a
			// long path on a heavy transcript would visibly type in.
		drain:
			for {
				select {
				case k2 := <-keys:
					if done := i.handleKey(ctx, k2); done {
						return nil
					}
				default:
					break drain
				}
			}
			i.invalidate()
		case <-i.resize:
			// SIGWINCH, marshalled from the signal goroutine. Resize
			// the renderer and repaint right away, bypassing the
			// redraw throttle: a window resize is a discrete user
			// action where a stale frame reads as brokenness.
			c, r := term.Size()
			prevC, prevR := i.rend.Size()
			i.rend.Resize(c, r)
			if c == prevC && r == prevR {
				// A same-size SIGWINCH is not a resize — it is a terminal
				// multiplexer reattach (dtach/abduco/screen re-send WINCH
				// on attach) or a spurious signal. Resize() no-ops on an
				// unchanged size and the renderer still believes its cached
				// frame is on screen, so a plain redraw would emit nothing
				// and the reattached terminal would stay blank until the
				// next keypress. Force the clean full repaint a reattaching
				// user expects — the same clear+repaint Ctrl+L (keyRepaint)
				// runs. A real resize already clears inside Resize(), so
				// this only fires for the reattach case.
				i.rend.Clear()
			}
			i.redraw()
		case fn := <-i.actions:
			// Work marshalled onto the main goroutine by off-main
			// callers (see runOnMain). Drain a burst so a flurry of
			// editor inserts / dialog updates all land before the
			// next redraw rather than one per loop turn.
			fn()
		drainActions:
			for {
				select {
				case fn2 := <-i.actions:
					fn2()
				default:
					break drainActions
				}
			}
			i.invalidate()
		case info, ok := <-updates:
			if ok && info.Available {
				i.mu.Lock()
				i.updateInfo = info
				i.mu.Unlock()
				i.invalidate()
			}
			updates = nil // single-shot; subsequent iterations skip this case
		case cl, ok := <-changelog:
			if ok && cl.Body != "" {
				i.changelogDialog.Open(cl.Version, cl.URL, cl.Body)
				i.invalidate()
			}
			changelog = nil // single-shot
		case <-i.dirty:
			requestRedraw()
		case <-tick.C:
			// Always drain a pending redraw on the tick. This is the
			// safety net that catches the case where the dirty channel
			// was saturated when the final "turn finished" invalidate
			// fired, or where the throttle scheduled a deferred redraw
			// and the AfterFunc-driven invalidate got dropped on a
			// full channel.
			drainPending()
			// Only force a periodic redraw when something is actually
			// animating (the main spinner during a busy turn, or the
			// btw side-chat spinner while it's awaiting a response).
			// Static pickers (model, session, jump, etc.) don't need
			// the tick and firing it cancels the terminal's cursor
			// blink inside dialogs that host their own editor (btw),
			// because each frame re-emits hide-cursor + show-cursor.
			//
			// Which overlays animate (btw/migrate loading spinners,
			// the live swarm dashboard) is declared per-entry in the
			// overlay registry via the animating hook.
			if i.turns.Busy() || i.overlayAnimating() {
				requestRedraw()
			}
			// The idle offer rides the same tick rather than its own timer:
			// nothing here needs 120ms precision, and a tick that already runs
			// is cheaper than a timer that has to be armed and cancelled from
			// every path that changes the answer.
			i.maybeOfferNextStep()
			// The draft saver rides it too, and for the same reason: the
			// debounce needs no better resolution than this, and a timer
			// would have to be armed and cancelled from every editing path.
			i.maybeSaveComposerDraft()
			// Minute-boundary refresh: the status bar renders minute-
			// granular text (↻ reset countdowns, the burn rate) that
			// otherwise goes stale while idle — nothing else invalidates
			// the frame. One redraw per minute; when no rendered text
			// actually changed, DrawLog's idle no-op fast path makes it
			// free (and keeps the cursor-blink behavior intact).
			if m := time.Now().Truncate(time.Minute); m != i.lastStatusMinute {
				i.lastStatusMinute = m
				i.pokeStatusScripts()
				requestRedraw()
			}
		}
	}
}

func (i *Interactive) invalidate() {
	select {
	case i.dirty <- struct{}{}:
	default:
	}
}

// runOnMain queues fn to execute on the main Run() goroutine. Use it
// from any goroutine other than the key loop to mutate main-loop-only
// state (the editor, dialogs, etc.), which have no internal locking.
// If the action buffer is somehow saturated we fall back to running
// fn inline so the work isn't silently dropped; that path is best-
// effort and only reachable under extreme back-pressure, where a
// rare unsynchronised mutation is preferable to losing the user's
// inserted text entirely.
func (i *Interactive) runOnMain(fn func()) {
	if fn == nil {
		return
	}
	select {
	case i.actions <- fn:
	default:
		fn()
		i.invalidate()
	}
}

func (i *Interactive) runSlash(ctx context.Context, cmd string) (done bool) {
	parts := strings.Fields(cmd)
	if spec, ok := lookupSlash(parts[0]); ok {
		return spec.run(i, ctx, parts, cmd)
	}
	// Last-resort fallback: try the extension manager. Built-in
	// commands always win; this branch only fires for slash commands
	// the extension manager registered. Same routing as the editor's
	// submit-handler dispatch path so the autocomplete "enter on
	// highlighted suggestion" flow also works.
	extName := strings.TrimPrefix(parts[0], "/")
	if i.cfg.Extensions != nil && i.cfg.Extensions.HasCommand(extName) {
		rest := ""
		if len(parts) > 1 {
			rest = strings.Join(parts[1:], " ")
		}
		go i.invokeExtensionCommand(ctx, extName, rest)
		return false
	}
	i.mu.Lock()
	i.statusErr = i18n.T("unknown command: %s", parts[0])
	i.mu.Unlock()
	return false
}
