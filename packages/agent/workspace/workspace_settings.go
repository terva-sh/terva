package workspace

import (
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"

	"terva.sh/terva/packages/agent/build"
	"terva.sh/terva/packages/agent/config"
	"terva.sh/terva/packages/agent/ctrlproto"
	"terva.sh/terva/packages/agent/modelreg"
	"terva.sh/terva/packages/agent/tools"
	"terva.sh/terva/packages/core"
	"terva.sh/terva/packages/core/lazytools"
	"terva.sh/terva/packages/core/permission"
	"terva.sh/terva/packages/i18n"
	"terva.sh/terva/packages/provider"
)

// The settings pane — the first management surface (see docs/proposals/
// web-surfaces.md). v1 exposes approval mode (per-session, live via the confirm
// gate), reasoning (config default + live), and auto-title (config). Persisted
// settings go through MutateConfig (concurrency-safe); per-session ones apply to
// the session's live agent/gate.

// The option labels are declared here (init time, before i18n.Configure) but
// displayed later, so they carry i18n.M marks (extractor records them, value
// stays English) and are translated at render time by localizeOptions.
var approvalOptions = []ctrlproto.SettingOption{
	{Value: "plan", Label: i18n.M("plan — read-only")},
	{Value: "ask", Label: i18n.M("ask — prompt everything")},
	{Value: "auto-edit", Label: i18n.M("auto-edit — auto reads/edits, ask commands")},
	{Value: "workspace", Label: i18n.M("workspace — auto in-workspace, ask foreign")},
	{Value: "yolo", Label: i18n.M("yolo — no prompts")},
}

// The labels fold in each level's rough token budget (the SettingOption wire
// carries no per-option description), so both the web dropdown and the TUI
// picker render self-describing choices from this one source.
var reasoningOptions = []ctrlproto.SettingOption{
	{Value: "", Label: i18n.M("off")},
	{Value: "minimum", Label: i18n.M("minimum — very brief (~1k tokens)")},
	{Value: "low", Label: i18n.M("low — light (~2k tokens)")},
	{Value: "medium", Label: i18n.M("medium — moderate (~8k tokens)")},
	{Value: "high", Label: i18n.M("high — deep (~16k tokens)")},
	{Value: "maximum", Label: i18n.M("maximum — highest (~32k tokens)")},
	{Value: "max", Label: i18n.M("max — native max (GPT-5.6 / adaptive Claude)")},
}

// The labels describe what lands in the session record rather than naming the
// provider's enum, since the choice only means anything as "how much of the
// model's reasoning gets written down".
var reasoningSummaryOptions = []ctrlproto.SettingOption{
	{Value: "", Label: i18n.M("off")},
	{Value: "auto", Label: i18n.M("auto — the provider's own detail level")},
	{Value: "concise", Label: i18n.M("concise — a short précis per turn")},
	{Value: "detailed", Label: i18n.M("detailed — fuller narration per turn")},
}

var autoCompactOptions = []ctrlproto.SettingOption{
	{Value: "steps", Label: i18n.M("steps — condense mid-turn as the window fills")},
	{Value: "turns", Label: i18n.M("turns — condense only at turn boundaries")},
	{Value: "off", Label: i18n.M("off — never auto-condense")},
}

var themeOptions = []ctrlproto.SettingOption{
	{Value: "auto", Label: i18n.M("auto — match the terminal")},
	{Value: "dark", Label: i18n.M("dark")},
	{Value: "light", Label: i18n.M("light")},
	{Value: "dark-daltonized", Label: i18n.M("dark (daltonized)")},
	{Value: "light-daltonized", Label: i18n.M("light (daltonized)")},
	{Value: "daltonized", Label: i18n.M("daltonized")},
}

var temperatureOptions = []ctrlproto.SettingOption{
	{Value: "", Label: i18n.M("default — the model/provider default")},
	{Value: "0", Label: i18n.M("0.0 — most deterministic")},
	{Value: "0.3", Label: i18n.M("0.3")},
	{Value: "0.7", Label: i18n.M("0.7")},
	{Value: "1", Label: i18n.M("1.0 — most varied")},
}

var swarmStallOptions = []ctrlproto.SettingOption{
	{Value: "15", Label: i18n.M("15 minutes")},
	{Value: "30", Label: i18n.M("30 minutes (default)")},
	{Value: "60", Label: i18n.M("60 minutes")},
	{Value: "120", Label: i18n.M("2 hours")},
	{Value: "0", Label: i18n.M("off: wait for every sub-agent")},
}

// maxSwarmMinutes bounds a typed sub-agent timer: one week. The presets stay
// well inside it (TKT-01MABQ3RD46KPH282C2BATQYXP).
const maxSwarmMinutes = 10080

// swarmMinutesInput is the typed field beside the timer presets. 0 is the
// "off" preset, so a typed value starts at 1.
func swarmMinutesInput() *ctrlproto.SettingInput {
	return &ctrlproto.SettingInput{Min: 1, Max: maxSwarmMinutes, Unit: i18n.T("minutes")}
}

var swarmIdleReapOptions = []ctrlproto.SettingOption{
	{Value: "0", Label: i18n.M("off (default): a sub-agent waits until a person stops it")},
	{Value: "30", Label: i18n.M("30 minutes")},
	{Value: "60", Label: i18n.M("60 minutes")},
	{Value: "240", Label: i18n.M("4 hours")},
	{Value: "1440", Label: i18n.M("1 day")},
}

// The labels name what goes on the wire, because that is the whole of what
// this setting changes. Neither option is presented as the better one: the
// default is terva, and the measurement behind it is in openai_codex.go.
var codexIdentityOptions = []ctrlproto.SettingOption{
	{Value: provider.CodexIdentityTerva, Label: i18n.M("terva — send terva's own name (default)")},
	{Value: provider.CodexIdentityNative, Label: i18n.M("codex_cli_rs — send OpenAI's Codex CLI name")},
}

// The provider-scoped activation-continuation override. Empty leads, because
// inheriting the global is what an operator who never touched this has.
var activationContinuationOptions = []ctrlproto.SettingOption{
	{Value: build.ActivationContinuationInherit, Label: i18n.M("inherit the global setting (default)")},
	{Value: build.ActivationContinuationOn, Label: i18n.M("on: continue the turn after an activation")},
	{Value: build.ActivationContinuationOff, Label: i18n.M("off: wait for your next message")},
}

// optionsWithCurrent prepends value as a bare option when it is non-empty and
// absent from opts, so an enum setting whose current value is a custom theme or
// an off-preset temperature (set by hand in config.json) still round-trips —
// the SettingItem.Value always matches a listed option.
func optionsWithCurrent(opts []ctrlproto.SettingOption, value string) []ctrlproto.SettingOption {
	if value == "" {
		return opts
	}
	for _, o := range opts {
		if o.Value == value {
			return opts
		}
	}
	// A custom value (e.g. a user theme name, an off-preset temperature) is
	// displayed verbatim; localizeOptions' i18n.T leaves an unknown string as-is.
	return append([]ctrlproto.SettingOption{{Value: value, Label: value}}, opts...)
}

// localizeOptions returns a copy of opts with each label translated to the
// active language — the render-time half of the i18n.M declared above.
func localizeOptions(opts []ctrlproto.SettingOption) []ctrlproto.SettingOption {
	out := make([]ctrlproto.SettingOption, len(opts))
	for i, o := range opts {
		out[i] = ctrlproto.SettingOption{Value: o.Value, Label: i18n.T(o.Label)}
	}
	return out
}

// settingGroups declares the pane's categories, in display order — the one
// taxonomy both clients render (docs/proposals/settings-groups.md). Order is
// consequence: security first, cosmetics late. Labels and descriptions are
// declared with i18n.M and translated at render by localizeGroups. The TUI
// appends one local group (the status line) after these; it never rides the
// wire because a terminal-only layout has no business there.
var settingGroups = []ctrlproto.SettingGroup{
	{ID: "security", Label: i18n.M("Security & trust"), Desc: i18n.M("Approval gating, the tool-call classifier, and workspace trust.")},
	{ID: "model", Label: i18n.M("Model & thinking"), Desc: i18n.M("Reasoning depth, thinking display and record, and sampling temperature.")},
	{ID: "provider", Label: i18n.M("Provider"), Desc: i18n.M("Settings that belong to the provider serving this session, not to the model.")},
	{ID: "context", Label: i18n.M("Context & prompt"), Desc: i18n.M("What rides the prompt, and how the transcript condenses as it fills.")},
	{ID: "agents", Label: i18n.M("Delegation & panels"), Desc: i18n.M("Background sub-agents, external workers, and deliberation panels.")},
	{ID: "reliability", Label: i18n.M("Reliability & diagnostics"), Desc: i18n.M("Stuck-loop handling, and records of cache losses and transports.")},
	{ID: "stage", Label: i18n.M("Stage"), Desc: i18n.M("How long the Stage writing tools may write. A card can set its own line length on its card sheet.")},
	{ID: "interface", Label: i18n.M("Interface"), Desc: i18n.M("Language, theme, and how the clients present files, images, and suggestions.")},
}

// localizeGroups is localizeOptions for the group declarations.
func localizeGroups() []ctrlproto.SettingGroup {
	out := make([]ctrlproto.SettingGroup, len(settingGroups))
	for i, g := range settingGroups {
		out[i] = ctrlproto.SettingGroup{ID: g.ID, Label: i18n.T(g.Label), Desc: i18n.T(g.Desc)}
	}
	return out
}

// orderItemsByGroup stable-sorts items into settingGroups' declared order, so
// the flat array a groups-blind client renders reads group-by-group. Stable,
// so construction order survives within a group — that is what keeps a
// conditional child (auto_swarm_nudge, raati_spare_host) directly under its
// parent. An undeclared or empty Group sorts last, visibly, not silently
// dropped; the guard test fails on one before it ships.
func orderItemsByGroup(items []ctrlproto.SettingItem) []ctrlproto.SettingItem {
	rank := make(map[string]int, len(settingGroups))
	for i, g := range settingGroups {
		rank[g.ID] = i
	}
	groupRank := func(it ctrlproto.SettingItem) int {
		if r, ok := rank[it.Group]; ok {
			return r
		}
		return len(settingGroups)
	}
	slices.SortStableFunc(items, func(a, b ctrlproto.SettingItem) int {
		return groupRank(a) - groupRank(b)
	})
	return items
}

// featureItem projects one engine feature into its settings toggle — the
// single shape both the beside-lazy_tools placement and the trailing loop use.
func featureItem(cfg config.Config, f build.EngineFeature) ctrlproto.SettingItem {
	return ctrlproto.SettingItem{
		Key: f.ID, Group: f.Group, Label: i18n.T(f.Title), Type: "bool",
		Value:       boolStr(build.EngineFeatureOn(cfg.EngineFeatures, f)),
		Description: i18n.T(f.Desc),
		Note:        i18n.T("applies live to every session"),
	}
}

// advisorRoute returns the route of the session's advisor as "provider model",
// and empty when the session's registry holds no advisor tool. It reads the
// registry and not the configuration, so the interface shows an advisor
// exactly when a call can reach one.
func (s *wsSession) advisorRoute() string {
	if s == nil || s.agent == nil {
		return ""
	}
	tl, ok := s.agent.LookupTool(tools.AdvisorToolName)
	if !ok {
		return ""
	}
	adv, ok := tl.(*tools.AdvisorTool)
	if !ok {
		return ""
	}
	return adv.Route.Label()
}

// tierProviders are the providers other than the host's that a rung of this
// session's ladder names, as its status tool reports them.
func (s *wsSession) tierProviders() []string {
	if s == nil || s.agent == nil {
		return nil
	}
	tl, ok := s.agent.LookupTool(statusToolName)
	if !ok {
		return nil
	}
	st, ok := tl.(*tools.StatusTool)
	if !ok {
		return nil
	}
	return st.TierProviders
}

// swarmPosture is the posture that this session's prompt holds, as its status
// tool reports it, and empty for the parallel default.
func (s *wsSession) swarmPosture() string {
	if s == nil || s.agent == nil {
		return ""
	}
	tl, ok := s.agent.LookupTool(statusToolName)
	if !ok {
		return ""
	}
	st, ok := tl.(*tools.StatusTool)
	if !ok {
		return ""
	}
	return st.SwarmPosture
}

// settingsView builds the settings pane for this session.
func (s *wsSession) settingsView() ctrlproto.SettingsView {
	cfg, _ := config.LoadConfig()

	approval := string(permission.ApprovalYolo)
	classifier := string(permission.ClassifierOff)
	if s.gate != nil {
		approval = string(s.gate.Mode())
		classifier = string(s.gate.ClassifierMode())
	}
	autoSwarm := cfg.AutoSwarmEnabled != nil && *cfg.AutoSwarmEnabled

	items := []ctrlproto.SettingItem{
		{
			Key: "approval", Group: "security", Label: i18n.T("Approval mode"), Type: "enum",
			Value: approval, Options: localizeOptions(approvalOptions),
			Description: i18n.T("How tool calls are gated for this session."),
			Note:        i18n.T("per-session — not saved (a security posture, like the TUI)"),
		},
		// Workspace Trust sits next to the approval mode because it is the other
		// half of the same question. Before this it was reachable only as a slash
		// command, so a TUI user with the settings pane open had no way to see
		// whether the directory was trusted, let alone change it — the web panel
		// has had the toggle in its workspace drawer since trust shipped.
		// Report-only, and deliberately so. Approval mode is a per-session
		// posture anyone at this surface may change; the classifier is not,
		// because `approve` lets a model permit tool calls with nobody asked.
		// The web panel is reachable over a network, so making that flippable
		// here would hand a remote peer the one switch the user-layer-only rule
		// exists to protect. It carries a single option — its current value —
		// so no client can offer a change, and settingsAction refuses the key
		// outright as the second lock.
		{
			Key: "classifier", Group: "security", Label: i18n.T("Approval classifier"), Type: "enum",
			Value: classifier, Options: []ctrlproto.SettingOption{{Value: classifier, Label: classifier}},
			Description: i18n.T("Whether a model screens the tool calls that would otherwise prompt you."),
			Note:        i18n.T("read-only here — set classifier.mode in your user config.json"),
		},
		{
			Key: "trust", Group: "security", Label: i18n.T("Trust this workspace"), Type: "bool",
			Value:       boolStr(s.trusted.Load()),
			Description: i18n.T("Load this directory's project extensions, skills, and context files. Off is the safe default for a cloned repo: its code cannot run and its instructions cannot steer the agent."),
			Note:        i18n.T("this directory only — recorded outside the project, applies live to every session"),
		},
		{
			Key: "reasoning", Group: "model", Label: i18n.T("Thinking"), Type: "enum",
			Value: cfg.Reasoning, Options: localizeOptions(reasoningOptions),
			Description: i18n.T("Reasoning effort. Applies live and becomes the default for new sessions."),
		},
		{
			Key: "show_reasoning", Group: "model", Label: i18n.T("Show thinking"), Type: "bool",
			Value:       boolStr(cfg.ShowReasoning),
			Description: i18n.T("Show what the model is working on, on its own line, while it works. Nothing is written to the session file."),
			Note:        i18n.T("asks the providers that must be asked (openai-codex, google) — anthropic sends thinking unbidden and shows it either way"),
		},
		{
			Key: "reasoning_summary", Group: "model", Label: i18n.T("Record thinking"), Type: "enum",
			Value: cfg.ReasoningSummaryMode(), Options: localizeOptions(reasoningSummaryOptions),
			Description: i18n.T("Persist a readable summary of the model's reasoning, so an unattended run can be reviewed for why it acted."),
			Note:        i18n.T("every provider that sends thinking — with it off, anthropic thinking is dropped from the session entirely"),
		},
		{
			Key: "auto_title", Group: "interface", Label: i18n.T("Auto-title sessions"), Type: "bool",
			Value:       boolStr(cfg.AutoTitle != nil && *cfg.AutoTitle),
			Description: i18n.T("Generate a short session title with a small model call instead of the first message line."),
		},
		{
			Key: "language", Group: "interface", Label: i18n.T("Language"), Type: "enum",
			Value: i18n.ActiveLang(), Options: localeOptions(),
			Description: i18n.T("UI language. Switches live for every open tab and is saved as the default."),
		},
		{
			Key: "auto_swarm", Group: "agents", Label: i18n.T("Background sub-agents"), Type: "bool",
			Value:       boolStr(autoSwarm),
			Description: i18n.T("Let the agent spawn background sub-agents (swarm_spawn) for independent parallel sub-tasks."),
			Note:        i18n.T("applies to new sessions"),
		},
	}
	// The nudge is meaningful only when the tool is on (Toggle 2 nested under
	// Toggle 1); it re-appears when auto_swarm flips on (the surface
	// re-fetches). Placed directly after its parent, so the nesting survives
	// inside the agents group when orderItemsByGroup runs.
	if autoSwarm {
		items = append(items, ctrlproto.SettingItem{
			Key: "auto_swarm_nudge", Group: "agents", Label: i18n.T("Proactive delegation"), Type: "bool",
			Value:       boolStr(cfg.AutoSwarmNudge == nil || *cfg.AutoSwarmNudge),
			Description: i18n.T("Nudge the agent to proactively split work across sub-agents. Off keeps the tool but lets the agent decide when to use it."),
			Note:        i18n.T("applies to new sessions"),
		})
		// External workers nest under auto_swarm the same way the nudge does — the
		// backend param lives on swarm_spawn, so it is meaningless until the tool
		// exists. A separate, stronger toggle: these sub-agents are FOREIGN
		// processes that authenticate themselves and run outside terva's policy.
		items = append(items, ctrlproto.SettingItem{
			Key: "external_workers", Group: "agents", Label: i18n.T("External agent workers"), Type: "bool",
			Value:       boolStr(cfg.ExternalWorkersEnabled != nil && *cfg.ExternalWorkersEnabled),
			Description: i18n.T("Let swarm_spawn hand a task to an external coding agent (e.g. Claude Code) instead of a native sub-agent. The worker runs in its own checkout with its own tools and credentials, and reports its result back the same way."),
			Note:        i18n.T("applies live per spawn"),
		})
	}
	// 🔑 Talkoot names what its members may do and spend, so only the user
	// layer turns it on, and this row writes nowhere else (MutateConfig). The
	// daemon mounts /talkoot/ when it starts, so a change waits for a restart.
	items = append(items, ctrlproto.SettingItem{
		Key: "talkoot", Group: "agents", Label: i18n.T("Talkoot teams"), Type: "bool",
		Value:       boolStr(cfg.TalkootEnabled != nil && *cfg.TalkootEnabled),
		Description: i18n.T("Run persistent teams of agents that talk in a shared room, and serve the Talkoot app at /talkoot/. Each team's roster sets what its members may do and spend."),
		Note:        i18n.T("applies after the daemon restarts"),
	})
	// Wakes mean nothing while Talkoot is off, so the row is under its parent
	// as the nudge is under auto_swarm.
	if cfg.TalkootEnabled != nil && *cfg.TalkootEnabled {
		items = append(items, talkootWakesItem(cfg))
	}
	items = append(items, ctrlproto.SettingItem{
		Key: "lazy_tools", Group: "context", Label: i18n.T("Lazy tool loading"), Type: "bool",
		Value:       boolStr(cfg.LazyToolsOn()),
		Description: i18n.T("Advertise only the core coding tools at first and let the agent load extension/MCP tool groups on demand (activate_tools), trimming the tool schemas that fill context every turn."),
		Note:        i18n.T("applies to new sessions"),
	})
	// A lazy-tools-bound feature nests under the lazy_tools toggle the way the
	// nudge nests under auto_swarm: hidden while meaningless, re-appearing when
	// the parent flips on (the surface re-fetches). Placed here, directly after
	// its parent, so the nesting survives inside the context group.
	for _, f := range build.EngineFeatures {
		if f.RequiresLazyTools && cfg.LazyToolsOn() {
			items = append(items, featureItem(cfg, f))
		}
	}
	items = append(items, []ctrlproto.SettingItem{
		{
			Key: "next_step", Group: "interface", Label: i18n.T("Suggest a next step automatically"), Type: "bool",
			Value: boolStr(cfg.NextStepSuggestions),
			// The cost is stated rather than left to be inferred: this is the
			// one setting in the pane that spends money on its own initiative,
			// without the user having sent anything.
			//
			// "automatically" is load-bearing in both the label and the last
			// sentence. What this switch governs is the UNASKED offer; /nextstep
			// asks for one either way, and a user reading "off" here should not
			// conclude the command is unavailable to them.
			//
			// The connection list is provider.ToolBanKeepsCache as the
			// description reads it (TKT-01M2ZT3SM). Change both together.
			Description: i18n.T("After a reply, if you go quiet with an empty composer, offer a short suggested next message as ghost text. Tab or the right arrow accepts it, and nothing is sent until you send it. Costs one extra model call per reply you pause on. The offer runs only on a connection whose prompt cache it can read: Anthropic or an Anthropic-compatible endpoint, or OpenAI, ChatGPT, or another OpenAI-compatible provider serving a model other than Claude. /nextstep asks for one on demand whether this is on or off, on every connection."),
			Note:        i18n.T("off by default — applies live"),
		},
		{
			Key: "web_stage", Group: "interface", Label: i18n.T("Stage surface"), Type: "bool",
			Value:       boolStr(cfg.WebStage),
			Description: i18n.T("Serve the Stage immersive chat/play surface at /stage/ (the config twin of --web-stage). Off by default while Stage stabilizes."),
			Note:        i18n.T("takes effect on the next web launch"),
		},
		{
			Key: "auto_compact", Group: "context", Label: i18n.T("Auto-condense"), Type: "enum",
			Value: autoCompactValue(cfg), Options: localizeOptions(autoCompactOptions),
			Description: i18n.T("When to automatically condense the transcript as the context window fills."),
			Note:        i18n.T("applies live to every session"),
		},
		{
			Key: "temperature", Group: "model", Label: i18n.T("Temperature"), Type: "enum",
			Value:       temperatureValue(cfg),
			Options:     localizeOptions(optionsWithCurrent(temperatureOptions, temperatureValue(cfg))),
			Description: i18n.T("Sampling temperature (0–2). Higher is more varied; the default defers to the model."),
			Note:        i18n.T("applies to new sessions"),
		},
		{
			Key: "theme", Group: "interface", Label: i18n.T("Theme"), Type: "enum",
			Value:       themeValue(cfg),
			Options:     localizeOptions(optionsWithCurrent(themeOptions, themeValue(cfg))),
			Description: i18n.T("Color theme for the terminal UI."),
			Note:        i18n.T("applies to new sessions"),
		},
		{
			Key: "inline_images", Group: "interface", Label: i18n.T("Inline images"), Type: "bool",
			Value:       boolStr(cfg.InlineImagesEnabled == nil || *cfg.InlineImagesEnabled),
			Description: i18n.T("Render images inline in terminals that support an image protocol."),
			Note:        i18n.T("applies to new sessions"),
		},
		{
			Key: "recursive_file_suggest", Group: "interface", Label: i18n.T("Recursive file search"), Type: "bool",
			Value:       boolStr(cfg.RecursiveFileSuggest == nil || *cfg.RecursiveFileSuggest),
			Description: i18n.T("Fuzzy-search the whole tree in the @-mention file picker instead of browsing one directory at a time."),
			Note:        i18n.T("applies to new sessions"),
		},
		{
			Key: "respect_gitignore", Group: "interface", Label: i18n.T("Respect .gitignore"), Type: "bool",
			Value:       boolStr(cfg.RespectGitignore == nil || *cfg.RespectGitignore),
			Description: i18n.T("Hide git-ignored files from the @-mention file picker."),
			Note:        i18n.T("applies to new sessions"),
		},
		{
			Key: "lore", Group: "context", Label: i18n.T("Lore (keyed context)"), Type: "bool",
			Value:       boolStr(cfg.Lore == nil || *cfg.Lore),
			Description: i18n.T("Discover and inject keyword-triggered context entries (lore) into the prompt when their trigger keys appear. Off is the persistent form of --no-lore."),
			Note:        i18n.T("applies to new sessions"),
		},
		{
			Key: "swarm_worktrees", Group: "agents", Label: i18n.T("Swarm worktrees"), Type: "bool",
			Value:       boolStr(cfg.SwarmWorktrees != nil && *cfg.SwarmWorktrees),
			Description: i18n.T("Give each background sub-agent its own git worktree so parallel work never collides in the tree."),
			Note:        i18n.T("applies to new sessions"),
		},
		{
			Key: "swarm_stall_minutes", Group: "agents", Label: i18n.T("Sub-agent stall report"), Type: "enum",
			Value:       swarmStallValue(cfg),
			Options:     localizeOptions(optionsWithCurrent(swarmStallOptions, swarmStallValue(cfg))),
			Description: i18n.T("When every open sub-agent of a batch has sent no event for this long, report the batch anyway: the finished sub-agents, and each silent one with the tool it is in. The report never stops a sub-agent."),
			Note:        i18n.T("applies live to every session"),
			Input:       swarmMinutesInput(),
		},
		{
			Key: "swarm_idle_reap_minutes", Group: "agents", Label: i18n.T("Stop idle sub-agents"), Type: "enum",
			Value:       swarmIdleReapValue(cfg),
			Options:     localizeOptions(optionsWithCurrent(swarmIdleReapOptions, swarmIdleReapValue(cfg))),
			Description: i18n.T("Stop a sub-agent whose task ended this long ago and that has taken no turn since. The stop is graceful and keeps the record, so you can resume the agent. A sub-agent in the middle of a task is never stopped."),
			Note:        i18n.T("applies live to every session"),
			Input:       swarmMinutesInput(),
		},
		{
			Key: "core_pack_offer", Group: "interface", Label: i18n.T("Offer the core tool pack"), Type: "bool",
			Value:       boolStr(!cfg.DisableCorePackOffer),
			Description: i18n.T("Offer to install the recommended extension pack on the first run in a new workspace."),
		},
	}...)
	// Deliberation panels, next to the other agent-capability toggles. The
	// spare-host knob nests under the tool the way the nudge nests under
	// auto_swarm: meaningless until convening exists, re-appearing when it
	// flips on (the surface re-fetches).
	items = append(items, ctrlproto.SettingItem{
		Key: "raati_convene", Group: "agents", Label: i18n.T("Deliberation panels (raati)"), Type: "bool",
		Value:       boolStr(cfg.Raati.ConveneTool),
		Description: i18n.T("Offer the raati_convene tool, letting the agent convene a multi-model panel on a high-stakes or hard-to-reverse decision. One convening spends roughly six sub-agent model turns."),
		Note:        i18n.T("on applies to new sessions; off refuses the next convening live"),
	})
	if cfg.Raati.ConveneTool {
		items = append(items, ctrlproto.SettingItem{
			Key: "raati_spare_host", Group: "agents", Label: i18n.T("Panels spare this session's provider"), Type: "bool",
			Value:       boolStr(cfg.Raati.SpareHost),
			Description: i18n.T("Seat auto-resolved panels on a different provider than the session's own, when swarm_tiers or raati.level2 configure one. Panel traffic on the session's account competes for its provider-side prompt cache — a measured convening evicted the session's 200K cached context, which it then re-read at full price."),
			Note:        i18n.T("applies to the next convening"),
		})
	}
	// Provider settings stay visible across sessions. Each row names its scope.
	items = append(items, ctrlproto.SettingItem{
		Key: "bedrock_aws_cli_credentials", Group: "provider", Label: i18n.T("Bedrock AWS CLI credentials"), Type: "bool",
		Value:       boolStr(cfg.Providers["amazon-bedrock"].AWSCLICredentials),
		Description: i18n.T("Use the AWS CLI to resolve AWS_PROFILE for Bedrock. This supports SSO and role profiles. The CLI may run your profile's credential helper. You must sign in with the AWS CLI yourself."),
		Note:        i18n.T("user config only; off by default; applies to new sessions; disabling stops future helper calls"),
	})
	identityNote := i18n.T("saved in your user config, never read from a project config — applies to new sessions")
	if prov, _ := s.currentModel(); prov != "openai-codex" {
		identityNote = i18n.T("openai-codex only — this session runs on another provider, so this changes what your next codex session sends, not this one")
	}
	items = append(items, ctrlproto.SettingItem{
		Key: "codex_client_identity", Group: "provider", Label: i18n.T("Codex client identity"), Type: "enum",
		Value:   cfg.Providers["openai-codex"].ClientIdentity,
		Options: localizeOptions(codexIdentityOptions),
		// No claim that either setting helps, because the measurement says
		// it does not: originator and user-agent each scored 1/4 against a
		// 0/4 baseline, and the session-id header carried the whole effect.
		// A user who turns this on should know they are buying nothing
		// measured.
		Description: i18n.T("The client name terva presents to OpenAI's Codex endpoint. The default names terva honestly. The alternative presents OpenAI's own Codex CLI, which no measurement here shows to improve prompt caching or anything else."),
		Note:        identityNote,
	})
	// Activation continuation, scoped to the provider this session runs on. The
	// engine feature of the same name is global, and this overrides it for one
	// wire (build/activationcontinuation.go).
	//
	// It targets the CURRENT provider rather than a fixed id, because unlike the
	// codex identity above this setting is not provider-specific in WHAT it does,
	// only in who it applies to. So the note names the wire being configured
	// instead of the row hard-coding one.
	actProv, _ := s.currentModel()
	actNote := i18n.T("saved in your user config — applies live to sessions on %s", actProv)
	switch {
	case actProv == "":
		actNote = i18n.T("this session has no resolved provider, so there is nothing for this row to scope to")
	case !cfg.LazyToolsOn():
		actNote = i18n.T("%s only — inert while lazy tools are off, because nothing activates a tool group then", actProv)
	}
	items = append(items, ctrlproto.SettingItem{
		Key: "provider_activation_continuation", Group: "provider",
		Label: i18n.T("Activation continuation for this provider"), Type: "enum",
		Value:   cfg.Providers[actProv].ActivationContinuation,
		Options: localizeOptions(activationContinuationOptions),
		// The description has to carry the disappointment, because the reason an
		// operator reaches for this row is usually a cache cliff and this does not
		// fix one. Naming the actual saving is the honest half.
		Description: i18n.T("Whether the agent continues its own turn after it activates a tool group, on this provider only. Activating invalidates the cached prompt from the tools rung down, so the next request re-reads it at full price. Off defers that request to your next message, and a user who changes direction never pays it on that prompt at all. The saving is at most one request per activation. It does NOT fix a sustained cache collapse: a 56-session sweep found that activating tools marks those sessions rather than causing them."),
		Note:        actNote,
	})
	// Engine features project into the same pane (the seam build.EngineFeatures
	// declares), each into the settings group its declaration names. The
	// lazy-tools-bound ones were already placed beside their parent above.
	for _, f := range build.EngineFeatures {
		if f.RequiresLazyTools {
			continue
		}
		items = append(items, featureItem(cfg, f))
	}
	// The advisor, while this session holds the tool, and nothing otherwise.
	// A call sends the conversation to this model, so the person must be able
	// to see which one it is. Read-only, with one option, as the classifier
	// is: settingsAction refuses the key.
	if route := s.advisorRoute(); route != "" {
		items = append(items, ctrlproto.SettingItem{
			Key: "advisor", Group: "security", Label: i18n.T("Advisor model"), Type: "enum",
			Value: route, Options: []ctrlproto.SettingOption{{Value: route, Label: route}},
			Description: i18n.T("The stronger model that this session can ask for advice. A call sends the conversation to it."),
			Note:        i18n.T("read-only here — set advisor in your user config.json"),
		})
	}
	// The providers that a rung of this session's ladder puts work on. A rung on
	// another provider sends a task and its files to a second vendor, so the
	// person must see it whether auto-swarm is on or not. Read-only, as the
	// advisor is: settingsAction refuses the key.
	if provs := s.tierProviders(); len(provs) > 0 {
		value := strings.Join(provs, ", ")
		items = append(items, ctrlproto.SettingItem{
			Key: "tier_providers", Group: "security", Label: i18n.T("Swarm tiers on another provider"), Type: "enum",
			Value: value, Options: []ctrlproto.SettingOption{{Value: value, Label: value}},
			Description: i18n.T("A rung of swarm_tiers names another provider. A sub-agent, a classifier check, a groom pass, a talkoot member or a raati seat on that rung sends its task and files there."),
			Note:        i18n.T("read-only here — set swarm_tiers in your user config.json"),
		})
	}
	// The orchestrator posture, while this session's prompt holds it. A person
	// who reads an odd transcript can then see why the host delegated. Read-only,
	// as the advisor is: settingsAction refuses the key.
	if posture := s.swarmPosture(); posture != "" {
		items = append(items, ctrlproto.SettingItem{
			Key: "swarm_posture", Group: "agents", Label: i18n.T("Swarm posture"), Type: "enum",
			Value: posture, Options: []ctrlproto.SettingOption{{Value: posture, Label: posture}},
			Description: i18n.T("The system prompt of this session tells the model to hand routine work to cheaper sub-agents and to keep the design and the final check."),
			Note:        i18n.T("read-only here — set swarm_posture in your user config.json; a change applies to new sessions"),
		})
	}
	items = append(items, stageCapSettingItems()...)
	return ctrlproto.SettingsView{Groups: localizeGroups(), Items: orderItemsByGroup(items)}
}

// autoCompactValue is the current auto-compact policy for the enum, defaulting
// unset/blank to "steps" (core.autoCompactMode's fallback).
func autoCompactValue(cfg config.Config) string {
	if v := strings.ToLower(strings.TrimSpace(cfg.AutoCompact)); v != "" {
		return v
	}
	return "steps"
}

// themeValue maps the stored theme to its enum value: "" (the canonical "auto")
// displays as "auto".
func themeValue(cfg config.Config) string {
	if cfg.Theme == "" {
		return "auto"
	}
	return cfg.Theme
}

// swarmStallValue renders swarm_stall_minutes as the enum value. Unset reads
// as the default, and zero or less reads as "0", which is off.
func swarmStallValue(cfg config.Config) string {
	if cfg.SwarmStallMinutes == nil {
		return strconv.Itoa(config.DefaultSwarmStallMinutes)
	}
	if *cfg.SwarmStallMinutes <= 0 {
		return "0"
	}
	return strconv.Itoa(*cfg.SwarmStallMinutes)
}

// swarmIdleReapValue renders swarm_idle_reap_minutes as the enum value. Unset,
// zero and negative all read as "0", which is off.
func swarmIdleReapValue(cfg config.Config) string {
	if cfg.SwarmIdleReapMinutes == nil || *cfg.SwarmIdleReapMinutes <= 0 {
		return "0"
	}
	return strconv.Itoa(*cfg.SwarmIdleReapMinutes)
}

// temperatureValue renders the stored *float32 as the enum value ("" when unset
// = the model/provider default), in the shortest form that round-trips.
func temperatureValue(cfg config.Config) string {
	if cfg.Temperature == nil {
		return ""
	}
	return strconv.FormatFloat(float64(*cfg.Temperature), 'g', -1, 32)
}

// boolStr renders a bool as the "true"/"false" the SettingItem wire uses.
func boolStr(b bool) string {
	if b {
		return "true"
	}
	return "false"
}

// availableLocales lists the languages the panel can switch to: English (the
// source), every embedded translation, and any on-disk overlay under
// $TERVA_HOME/locales — mirroring `terva locale list`.
func availableLocales() []string {
	set := map[string]bool{"en": true}
	for _, n := range i18n.EmbeddedLocaleNames() {
		set[n] = true
	}
	if entries, err := os.ReadDir(config.LocalesDir()); err == nil {
		for _, e := range entries {
			name := strings.TrimSuffix(e.Name(), ".json")
			if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") || name == "en" ||
				strings.HasSuffix(name, ".todo") || strings.HasSuffix(name, ".export") {
				continue
			}
			set[name] = true
		}
	}
	out := make([]string, 0, len(set))
	for k := range set {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// localeOptions builds the language enum options (tag = value and label).
func localeOptions() []ctrlproto.SettingOption {
	langs := availableLocales()
	opts := make([]ctrlproto.SettingOption, 0, len(langs))
	for _, l := range langs {
		opts = append(opts, ctrlproto.SettingOption{Value: l, Label: l})
	}
	return opts
}

// setApproval switches the session's approval mode, live and not persisted.
func (s *wsSession) setApproval(val string) error {
	mode, err := permission.ParseApprovalMode(val)
	if err != nil {
		return ctrlproto.Errorf(ctrlproto.CodeBadRequest, "%v", err)
	}
	if s.gate != nil {
		s.gate.SetMode(mode)
	}
	// The gate blocks mutating calls, but the mode must also reshape the
	// model's tool VIEW — plan withholds mutating built-ins and non-read-
	// only extension/MCP tools (legacy parity: cli.go setApprovalMode
	// rebuilds the registry). Record the mode on the session's args so
	// this rebuild — and every later one (ext reload, MCP toggle, trust
	// flip) — resolves in it, then swap the tool set live.
	s.mu.Lock()
	s.args.Approval = val
	s.mu.Unlock()
	s.rebuildTools("approval-mode")
	return nil
}

// settingsAction applies a settings change: {action:"set", args:{key,value}}.
func (s *wsSession) settingsAction(action string, args map[string]string) error {
	if action != "set" {
		return ctrlproto.Errorf(ctrlproto.CodeBadRequest, "%s", i18n.T("unknown settings action %q", action))
	}
	key, val := args["key"], args["value"]
	switch key {
	case "tier_providers":
		// A rung's provider decides where content goes, and only the user
		// file may choose that.
		return ctrlproto.Errorf(ctrlproto.CodeBadRequest, "%s", i18n.T("swarm tiers are set in your user config.json (swarm_tiers), not from this surface"))
	case "swarm_posture":
		// The posture is part of the cached system prompt and is user layer
		// only, so this surface neither sets it nor moves it mid-session.
		return ctrlproto.Errorf(ctrlproto.CodeBadRequest, "%s", i18n.T("the swarm posture is set in your user config.json (swarm_posture), not from this surface"))
	case "advisor":
		// The second lock behind the single-option item, as for the
		// classifier. A call sends the conversation to the advisor's provider,
		// and a surface that a network can reach must not choose that provider.
		return ctrlproto.Errorf(ctrlproto.CodeBadRequest, "%s", i18n.T("the advisor is set in your user config.json (advisor), not from this surface"))
	case "classifier":
		// The second lock behind the single-option item in buildSettings. A
		// classifier that could be switched on from this surface would undo the
		// user-layer-only rule the moment the web panel is exposed, so the
		// answer is no regardless of who is asking.
		return ctrlproto.Errorf(ctrlproto.CodeBadRequest, "%s", i18n.T("the approval classifier is set in your user config.json (classifier.mode), not from this surface"))
	case "approval":
		if s.ws.talkootPostureOf(s.id) != "" {
			return ctrlproto.Errorf(ctrlproto.CodeBadRequest, "%s", i18n.T("this session is a talkoot member, and its roster sets its approval mode"))
		}
		if err := s.setApproval(val); err != nil {
			return err
		}
	case "trust":
		// The same verbs /trust and the web drawer's button call, so one act with
		// one meaning wherever it is spelled: persist the verdict, then apply it
		// to every open session. Workspace-scoped, not session-scoped — trusting
		// from one session trusts the directory.
		var err error
		if val == "true" {
			err = s.ws.Trust(s.ws.ctx, false)
		} else {
			err = s.ws.Untrust(s.ws.ctx)
		}
		if err != nil {
			return err
		}
		// The permissions pane shows the verdict, so it is stale the moment this
		// lands. Broadcast to every client, not just the one that toggled.
		s.ws.BroadcastAll(ctrlproto.SurfaceUpdatedEvent("permissions"))
	case "reasoning":
		if err := config.MutateConfig(func(c *config.Config) { c.Reasoning = val }); err != nil {
			return ctrlproto.Errorf(ctrlproto.CodeInternal, "save config: %v", err)
		}
		s.ws.applyReasoning(val) // live to every session's agent
	case "reasoning_summary":
		// Validated strictly here (the surface is a closed enum) while the
		// build path normalizes leniently — a hand-edited config.json falls
		// back to off rather than 400ing every turn.
		switch val {
		case "", "auto", "concise", "detailed":
		default:
			return ctrlproto.Errorf(ctrlproto.CodeBadRequest, "%s", i18n.T("unknown reasoning_summary %q (auto|concise|detailed)", val))
		}
		// Written through a pointer so a chosen "off" is recorded as an explicit
		// choice rather than an absent key, which would read back as the default.
		chosen := val
		if err := config.MutateConfig(func(c *config.Config) { c.ReasoningSummary = &chosen }); err != nil {
			return ctrlproto.Errorf(ctrlproto.CodeInternal, "save config: %v", err)
		}
		s.ws.applyReasoningSummary(val) // live to every session's agent
	case "show_reasoning":
		on := val == "true"
		if err := config.MutateConfig(func(c *config.Config) { c.ShowReasoning = on }); err != nil {
			return ctrlproto.Errorf(ctrlproto.CodeInternal, "save config: %v", err)
		}
		s.ws.applyShowReasoning(on) // live to every session's agent
	case "auto_title":
		on := val == "true"
		if err := config.MutateConfig(func(c *config.Config) { c.AutoTitle = &on }); err != nil {
			return ctrlproto.Errorf(ctrlproto.CodeInternal, "save config: %v", err)
		}
	case "raati_convene":
		// Persist-only: registration happens at session build, so turning it
		// ON reaches new sessions — but the tool's Enabled func re-reads the
		// config per call, so turning it OFF refuses the next convening in
		// every session that already has the tool.
		on := val == "true"
		if err := config.MutateConfig(func(c *config.Config) { c.Raati.ConveneTool = on }); err != nil {
			return ctrlproto.Errorf(ctrlproto.CodeInternal, "save config: %v", err)
		}
	case "raati_spare_host":
		// Live via the tool's SpareHost func — the next convening seats
		// under the new policy, no rebuild.
		on := val == "true"
		if err := config.MutateConfig(func(c *config.Config) { c.Raati.SpareHost = on }); err != nil {
			return ctrlproto.Errorf(ctrlproto.CodeInternal, "save config: %v", err)
		}
	case "lazy_tools":
		// Persist-only, like auto_title: lazy visibility is resolved at session
		// build (NewAgent → lazytools.New + the activate_tools registration),
		// so it applies to new sessions rather than reshaping a running one.
		on := val == "true"
		if err := config.MutateConfig(func(c *config.Config) { c.LazyTools = &on }); err != nil {
			return ctrlproto.Errorf(ctrlproto.CodeInternal, "save config: %v", err)
		}
	case "next_step":
		// Persisted here and mirrored into the client by the settings pump
		// (refreshCarrierApprovalMode), because the trigger, the composer and
		// the offer all live in the frontend. "Applies live" is that mirror:
		// nothing has to be rebuilt for a toggle to take effect.
		on := val == "true"
		if err := config.MutateConfig(func(c *config.Config) { c.NextStepSuggestions = on }); err != nil {
			return ctrlproto.Errorf(ctrlproto.CodeInternal, "save config: %v", err)
		}
	case "web_stage":
		// Persist-only: the /stage/ route is mounted when `terva web` starts
		// (web_mode.go reads the flag OR this knob), so a toggle takes effect on
		// the next launch rather than reshaping the running server.
		on := val == "true"
		if err := config.MutateConfig(func(c *config.Config) { c.WebStage = on }); err != nil {
			return ctrlproto.Errorf(ctrlproto.CodeInternal, "save config: %v", err)
		}
	case "auto_compact":
		switch val {
		case "steps", "turns", "off":
		default:
			return ctrlproto.Errorf(ctrlproto.CodeBadRequest, "%s", i18n.T("unknown auto_compact %q (steps|turns|off)", val))
		}
		// Live for every session: terva's compaction policy re-reads config on each
		// threshold check, so this applies on the next check with no rebuild.
		if err := config.MutateConfig(func(c *config.Config) { c.AutoCompact = val }); err != nil {
			return ctrlproto.Errorf(ctrlproto.CodeInternal, "save config: %v", err)
		}
	case "temperature":
		var tp *float32
		if val != "" {
			f, err := strconv.ParseFloat(val, 32)
			if err != nil || f < 0 || f > 2 {
				return ctrlproto.Errorf(ctrlproto.CodeBadRequest, "%s", i18n.T("temperature must be a number between 0 and 2"))
			}
			t := float32(f)
			tp = &t
		}
		if err := config.MutateConfig(func(c *config.Config) { c.Temperature = tp }); err != nil {
			return ctrlproto.Errorf(ctrlproto.CodeInternal, "save config: %v", err)
		}
	case "theme":
		// "auto" is stored as the canonical empty string (SetTheme's convention).
		theme := val
		if theme == "auto" {
			theme = ""
		}
		if err := config.MutateConfig(func(c *config.Config) { c.Theme = theme }); err != nil {
			return ctrlproto.Errorf(ctrlproto.CodeInternal, "save config: %v", err)
		}
	case "inline_images":
		on := val == "true"
		if err := config.MutateConfig(func(c *config.Config) { c.InlineImagesEnabled = &on }); err != nil {
			return ctrlproto.Errorf(ctrlproto.CodeInternal, "save config: %v", err)
		}
	case "recursive_file_suggest":
		on := val == "true"
		if err := config.MutateConfig(func(c *config.Config) { c.RecursiveFileSuggest = &on }); err != nil {
			return ctrlproto.Errorf(ctrlproto.CodeInternal, "save config: %v", err)
		}
	case "respect_gitignore":
		on := val == "true"
		if err := config.MutateConfig(func(c *config.Config) { c.RespectGitignore = &on }); err != nil {
			return ctrlproto.Errorf(ctrlproto.CodeInternal, "save config: %v", err)
		}
	case "lore":
		// Persist-only: lore discovery/injection is resolved at session build
		// (cfg.Lore == nil || *cfg.Lore), so it applies to new sessions — the
		// persistent equivalent of the per-run --no-lore flag.
		on := val == "true"
		if err := config.MutateConfig(func(c *config.Config) { c.Lore = &on }); err != nil {
			return ctrlproto.Errorf(ctrlproto.CodeInternal, "save config: %v", err)
		}
	case "swarm_worktrees":
		on := val == "true"
		if err := config.MutateConfig(func(c *config.Config) { c.SwarmWorktrees = &on }); err != nil {
			return ctrlproto.Errorf(ctrlproto.CodeInternal, "save config: %v", err)
		}
	case "swarm_stall_minutes":
		// Live: the stall check reads config.SwarmStallDeadline on each tick.
		mins, err := strconv.Atoi(val)
		if err != nil || mins < 0 || mins > maxSwarmMinutes {
			return ctrlproto.Errorf(ctrlproto.CodeBadRequest, "%s", i18n.T("swarm_stall_minutes must be a whole number of minutes, from 0 to %d", maxSwarmMinutes))
		}
		if err := config.MutateConfig(func(c *config.Config) { c.SwarmStallMinutes = &mins }); err != nil {
			return ctrlproto.Errorf(ctrlproto.CodeInternal, "save config: %v", err)
		}
	case "swarm_idle_reap_minutes":
		// Live: the task poller reads config.SwarmIdleReapAfter each minute.
		mins, err := strconv.Atoi(val)
		if err != nil || mins < 0 || mins > maxSwarmMinutes {
			return ctrlproto.Errorf(ctrlproto.CodeBadRequest, "%s", i18n.T("swarm_idle_reap_minutes must be a whole number of minutes, from 0 to %d", maxSwarmMinutes))
		}
		if err := config.MutateConfig(func(c *config.Config) { c.SwarmIdleReapMinutes = &mins }); err != nil {
			return ctrlproto.Errorf(ctrlproto.CodeInternal, "save config: %v", err)
		}
	case "core_pack_offer":
		// Inverted: the toggle reads "offer" but the config flag is "disable".
		off := val != "true"
		if err := config.MutateConfig(func(c *config.Config) { c.DisableCorePackOffer = off }); err != nil {
			return ctrlproto.Errorf(ctrlproto.CodeInternal, "save config: %v", err)
		}
	case "auto_swarm":
		// Tool availability (Toggle 1). Persist, then re-derive every live
		// session's view: rebuildTools re-runs injectExtraTools (which reads
		// the fresh AutoSwarmEnabled — the tool half) and re-resolves the
		// system prompt (the nudge half), so the model's tools[] and prompt
		// reflect the toggle on each session's next turn.
		on := val == "true"
		if err := config.MutateConfig(func(c *config.Config) { c.AutoSwarmEnabled = &on }); err != nil {
			return ctrlproto.Errorf(ctrlproto.CodeInternal, "save config: %v", err)
		}
		s.ws.applyAutoSwarm()
	case "auto_swarm_nudge":
		// Proactive-delegation nudge (Toggle 2). Same live re-derivation: the
		// nudge addendum is composed at Resolve time, so a rebuild applies it.
		on := val == "true"
		if err := config.MutateConfig(func(c *config.Config) { c.AutoSwarmNudge = &on }); err != nil {
			return ctrlproto.Errorf(ctrlproto.CodeInternal, "save config: %v", err)
		}
		s.ws.applyAutoSwarm()
	case "external_workers":
		// Read live by the swarm_spawn backend gate (config.ExternalWorkersEnabled)
		// and by newRunner, so persisting is enough — no rebuild. Disabling stops
		// NEW foreign spawns; a worker already running keeps its backend, because
		// newRunner is deliberately unconditional (it must revive persisted ones).
		on := val == "true"
		if err := config.MutateConfig(func(c *config.Config) { c.ExternalWorkersEnabled = &on }); err != nil {
			return ctrlproto.Errorf(ctrlproto.CodeInternal, "save config: %v", err)
		}
	case "talkoot":
		// Persist only. The daemon reads talkoot_enabled when it starts and
		// mounts the app then, so the row's note asks for a restart.
		on := val == "true"
		if err := config.MutateConfig(func(c *config.Config) { c.TalkootEnabled = &on }); err != nil {
			return ctrlproto.Errorf(ctrlproto.CodeInternal, "save config: %v", err)
		}
	case "talkoot_wakes":
		if err := setTalkootWakes(val); err != nil {
			return err
		}
		// 🔑 A session gets talkoot_wake when its tools are built, so a member
		// that was at work before the change needs its tools built again. The
		// seat reads the key at each call, so this is for the tool's presence
		// and not for the authority.
		s.ws.rebuildAllSessions("talkoot-wakes")
	case "language":
		// Switch the daemon's active UI language live: swap the process-global
		// i18n, persist as the default, and tell every tab to re-fetch its string
		// catalog + panes and re-render. Server-rendered strings (surface titles,
		// these settings labels) resolve in the new language on the next fetch;
		// already-baked agent system prompts stay until a new session.
		if !slices.Contains(availableLocales(), val) {
			return ctrlproto.Errorf(ctrlproto.CodeBadRequest, "%s", i18n.T("unknown language %q", val))
		}
		if err := i18n.Configure(val, config.TervaHome()); err != nil {
			return ctrlproto.Errorf(ctrlproto.CodeInternal, "configure locale: %v", err)
		}
		if err := config.MutateConfig(func(c *config.Config) { c.Language = val }); err != nil {
			return ctrlproto.Errorf(ctrlproto.CodeInternal, "save config: %v", err)
		}
		s.ws.BroadcastAll(ctrlproto.LocaleChangedEvent(i18n.ActiveLang()))
	case "bedrock_aws_cli_credentials":
		if val != "true" && val != "false" {
			return ctrlproto.Errorf(ctrlproto.CodeBadRequest, "%s", i18n.T("AWS CLI credentials must be true or false"))
		}
		if err := config.MutateConfig(func(c *config.Config) {
			if c.Providers == nil {
				c.Providers = map[string]config.ProviderSettings{}
			}
			p := c.Providers["amazon-bedrock"]
			p.AWSCLICredentials = val == "true"
			c.Providers["amazon-bedrock"] = p
		}); err != nil {
			return ctrlproto.Errorf(ctrlproto.CodeInternal, "save config: %v", err)
		}
	case "codex_client_identity":
		// Validated against the provider's own vocabulary rather than a literal
		// list here, so the wire cannot become a header-injection point: an
		// unknown word is refused outright, not forwarded as a header value.
		if !provider.ValidCodexIdentity(val) {
			return ctrlproto.Errorf(ctrlproto.CodeBadRequest, "%s", i18n.T("unknown client identity %q (terva|native)", val))
		}
		// MutateConfig is MutateConfigAt(TervaHome()), so this lands in the user
		// layer by construction. That is the requirement and not a convenience:
		// ProviderSettings is deliberately absent from ProjectConfig, so a cloned
		// repository cannot change how terva names itself to a provider. A write
		// path that reached the project layer would undo that.
		if err := config.MutateConfig(func(c *config.Config) {
			if c.Providers == nil {
				c.Providers = map[string]config.ProviderSettings{}
			}
			p := c.Providers["openai-codex"]
			p.ClientIdentity = val
			c.Providers["openai-codex"] = p
		}); err != nil {
			return ctrlproto.Errorf(ctrlproto.CodeInternal, "save config: %v", err)
		}
		// No live apply, and the Note says so. The identity is baked into the
		// codex client when the provider registry builds it (WithCodexClientIdentity),
		// so a running session keeps the name it started with.
	case "provider_activation_continuation":
		if !build.ValidActivationContinuation(val) {
			return ctrlproto.Errorf(ctrlproto.CodeBadRequest, "%s", i18n.T("unknown activation continuation %q (empty inherits the global, otherwise on or off)", val))
		}
		// The row is scoped to the provider this session runs on, so the write is
		// too. A session with no resolved provider has nothing to write against,
		// and guessing one would configure a wire the user never named.
		prov, _ := s.currentModel()
		if prov == "" {
			return ctrlproto.Errorf(ctrlproto.CodeBadRequest, "%s", i18n.T("this session has no resolved provider to scope the setting to"))
		}
		// Same user-layer rule as the identity above, and for the same reason:
		// ProviderSettings is deliberately absent from ProjectConfig, so a cloned
		// repository cannot decide how a session on that provider runs.
		if err := config.MutateConfig(func(c *config.Config) {
			if c.Providers == nil {
				c.Providers = map[string]config.ProviderSettings{}
			}
			p := c.Providers[prov]
			p.ActivationContinuation = val
			c.Providers[prov] = p
		}); err != nil {
			return ctrlproto.Errorf(ctrlproto.CodeInternal, "save config: %v", err)
		}
		// This one DOES apply live, unlike the identity above: it is one setter on
		// the agent rather than a value baked into a client at build time. A
		// session mid-Prompt picks it up on its next Prompt, because the loop
		// snapshots the flag once per Prompt.
		s.ws.applyActivationContinuation()
	default:
		if handled, err := setStageCap(key, val); handled {
			return err
		}
		f, ok := build.EngineFeatureByID(key)
		if !ok {
			return ctrlproto.Errorf(ctrlproto.CodeBadRequest, "%s", i18n.T("unknown setting %q", key))
		}
		// An engine feature: persist the override, then flip every live
		// session's agent through the feature's own Apply (new sessions read
		// the override at build). A session mid-Prompt picks it up on its
		// next Prompt — the loop snapshots its gates per Prompt.
		on := val == "true"
		if err := config.MutateConfig(func(c *config.Config) {
			if c.EngineFeatures == nil {
				c.EngineFeatures = map[string]bool{}
			}
			c.EngineFeatures[key] = on
		}); err != nil {
			return ctrlproto.Errorf(ctrlproto.CodeInternal, "save config: %v", err)
		}
		s.ws.applyEngineFeature(f, on)
		if f.ID == build.ActivationContinuationFeatureID {
			// applyEngineFeature just pushed the global onto EVERY live agent,
			// which is right for the other features and wrong for this one: it
			// would erase a per-provider override until the next rebuild. Re-resolve
			// per session so the override survives a global toggle.
			s.ws.applyActivationContinuation()
		}
	}
	// Settings surface reflects per-session (approval) + shared config; nudge
	// every client to re-fetch so config changes converge across sessions.
	s.ws.BroadcastAll(ctrlproto.SurfaceUpdatedEvent("settings"))
	return nil
}

// applyAutoSwarm rebuilds every live session's model-facing view (tool set +
// system prompt) after an auto-swarm toggle — both halves read the persisted
// config fresh inside rebuildTools' Resolve/inject pipeline.
func (w *Workspace) applyAutoSwarm() {
	w.rebuildAllSessions("auto-swarm")
}

// applyReasoning sets the reasoning level live on every session's agent (a
// lock-guarded field write), so a change takes effect immediately everywhere.
//
// A session that set its OWN level is skipped. The global control is the
// default new sessions inherit and the value un-overridden sessions follow —
// not a re-level of every conversation, which would make a deliberate
// per-session choice evaporate the next time the default moved. This is the
// same division models already draw: models.set_default writes the default and
// leaves a switched session on the model it was switched to.
//
// level is the RAW global value, so "" here means the global itself is unset
// and the un-overridden sessions should fall back to their model's default.
func (w *Workspace) applyReasoning(level string) {
	w.mu.Lock()
	sess := make([]*wsSession, 0, len(w.sessions))
	for _, s := range w.sessions {
		sess = append(sess, s)
	}
	w.mu.Unlock()
	for _, s := range sess {
		s.reapplyModelReasoning(level)
	}
}

// reapplyModelReasoning puts the session's agent on the level the precedence
// chain gives for the model it is CURRENTLY on. A session that set its own
// level is left alone: that is rung 1 and outranks everything decided here.
//
// It exists because three paths used to hand the agent the raw GLOBAL level and
// skip the operator's per-model rung entirely — a live /settings change, a
// session clearing its override, and a model switch, which re-resolved nothing
// at all so a per-model level baked in at build survived onto the next model.
// Each one made a models.json `defaultReasoning` look like dead config the
// moment the session moved, which is the same class of bug the precedence fix
// itself was for: a chain composed correctly in one place and walked by hand,
// differently, everywhere else.
//
// global is the RAW global level ("" when unset).
func (s *wsSession) reapplyModelReasoning(global string) {
	if s.agent == nil || s.currentReasoning() != "" {
		return
	}
	prov, modelID := s.currentModel()
	m, err := modelreg.FindModel(prov, modelID)
	if err != nil {
		// An unresolvable model has no rungs to offer, so the global is the
		// whole chain — and it is what this path did before the per-model rung
		// existed. Degrading to the old answer beats stranding the session.
		applyRawReasoning(s.agent, global)
		return
	}
	applyRawReasoning(s.agent, build.ResolveRawReasoning("", m, global))
}

// applyRawReasoning puts a RAW level onto an agent with the same set-signal the
// build path uses: a non-empty raw level (including "off", which normalizes to
// "") is an explicit choice that beats the model's DefaultReasoning, while an
// empty one means nothing was chosen and the model's default should apply.
//
// One helper because getting this wrong is invisible — SetReasoning("") and
// ClearReasoning() produce the same Reasoning field and differ only in
// ReasoningSet, so a mix-up shows up as a model quietly thinking at the wrong
// depth rather than as an error.
func applyRawReasoning(a *core.Agent, raw string) {
	if raw == "" {
		a.ClearReasoning()
		return
	}
	a.SetReasoning(provider.NormalizeReasoning(raw))
}

// applyReasoningSummary switches reasoning-summary persistence live on every
// session's agent — the same fan-out as applyReasoning. The next turn's request
// carries it; turns already in flight keep the value they started with.
func (w *Workspace) applyReasoningSummary(mode string) {
	w.mu.Lock()
	sess := make([]*wsSession, 0, len(w.sessions))
	for _, s := range w.sessions {
		sess = append(sess, s)
	}
	w.mu.Unlock()
	for _, s := range sess {
		if s.agent != nil {
			s.agent.SetReasoningSummary(mode)
		}
	}
}

// applyShowReasoning flips live reasoning display on every session's agent, the
// same fan-out as applyReasoningSummary.
func (w *Workspace) applyShowReasoning(on bool) {
	w.mu.Lock()
	sess := make([]*wsSession, 0, len(w.sessions))
	for _, s := range w.sessions {
		sess = append(sess, s)
	}
	w.mu.Unlock()
	for _, s := range sess {
		if s.agent != nil {
			s.agent.SetShowReasoning(on)
		}
	}
}

// applyActivationContinuation re-resolves activation continuation for every live
// session against its OWN provider and pushes the result onto its agent.
//
// Every write that can change the answer lands here: the global engine-feature
// toggle and a per-provider override. Resolving per session rather than per
// write is what keeps the two from fighting. applyEngineFeature pushes ONE value
// onto every agent, which is correct for the other features and would erase an
// override for this one.
//
// It reads the config fresh, so clearing an override back to inherit restores
// the global rather than leaving the last value standing.
func (w *Workspace) applyActivationContinuation() {
	cfg, _ := config.LoadConfig()
	w.mu.Lock()
	sess := make([]*wsSession, 0, len(w.sessions))
	for _, s := range w.sessions {
		sess = append(sess, s)
	}
	w.mu.Unlock()
	for _, s := range sess {
		if s.agent == nil {
			continue
		}
		prov, _ := s.currentModel()
		lazytools.Of(s.agent).SetContinuation(build.ActivationContinuationFor(cfg.EngineFeatures, cfg.Providers[prov].ActivationContinuation))
	}
}

// applyEngineFeature flips an engine feature live on every session's agent —
// the same fan-out as applyReasoning, through the feature's own Apply.
func (w *Workspace) applyEngineFeature(f build.EngineFeature, on bool) {
	w.mu.Lock()
	sess := make([]*wsSession, 0, len(w.sessions))
	for _, s := range w.sessions {
		sess = append(sess, s)
	}
	w.mu.Unlock()
	for _, s := range sess {
		if s.agent != nil {
			f.Apply(s.agent, on)
		}
	}
}
