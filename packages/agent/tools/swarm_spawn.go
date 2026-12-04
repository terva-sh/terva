package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"

	ticket "github.com/terva-sh/git-ticket/ticket"

	"terva.sh/terva/packages/agent/swarm"
	"terva.sh/terva/packages/core"
	"terva.sh/terva/packages/i18n"
	"terva.sh/terva/packages/provider"
)

// SwarmSpawnTool lets the main agent fork a background sub-agent
// against the host's cwd via swarm.Swarm.SpawnReq. The sub-agent runs
// in parallel: the tool returns the agent id immediately and the main
// turn continues uninterrupted. The user can monitor / chat with the
// spawned agent via /swarm.
//
// Gated by the auto_swarm_enabled config flag at call time so a user
// can flip it off mid-session and the next call refuses cleanly
// without re-registering the tool.
type SwarmSpawnTool struct {
	// Swarm is the supervisor used to spawn agents. Nil means
	// "auto-swarm not available in this mode" and the tool always
	// errors.
	Swarm *swarm.Swarm

	// Enabled reads the live config flag. Lets users toggle from
	// /settings without rebuilding the agent. When nil, the tool
	// is treated as disabled.
	Enabled func() bool

	// OnSpawned, if set, is called after every successful spawn with
	// the new agent + the task it was started with. Used by the
	// interactive host to track agents and surface a summary back
	// in the main chat once they all finish.
	OnSpawned func(agent *swarm.Agent, task string)

	// HostProvider / HostModel are the host agent's current provider and
	// model. They back the `tier` parameter: a weak/medium/strong tier
	// resolves to a concrete model of that strength for HostProvider,
	// capped so the sub-agent is never stronger than the host (see
	// ResolveSwarmTier). Empty disables tier resolution (the sub-agent
	// inherits the host model), so older construction sites still work.
	HostProvider string
	HostModel    string
	// hostMu guards live mutation of HostProvider/HostModel by SetHost when
	// the host session swaps models mid-turn; Execute reads them through
	// host() under the read lock. Construction sets the fields directly,
	// before the tool is registered, so those writes need no lock.
	hostMu sync.RWMutex

	// Tiers is the user's per-provider tier→model override (Config.SwarmTiers).
	// It composes over the built-in family table, so a provider terva can't
	// guess (a gateway) still resolves a tier when the user configures it. Nil
	// is fine — resolution falls back to the built-in table then the host model.
	Tiers SwarmTierMap
	// CheckRoute reports why a route on a rung of another provider cannot
	// run: no credential, or a model that is not in that provider's catalog.
	// Nil refuses every such rung, so a host that cannot check one never
	// starts it.
	CheckRoute func(provider, model string) error

	// DefaultTier reads the user's swarm_default_tier at call time, as Enabled
	// reads its flag, so a change in settings applies to the next spawn. A
	// spawn that names no tier, no model and no provider resolves this tier.
	// Nil, an empty value, and a value that names no tier all mean no default,
	// and such a spawn runs on the host model.
	DefaultTier func() string

	// PersonaResolver, when set, validates a model-supplied persona NAME
	// against the trusted library and returns its canonical name (error if
	// unknown). Nil skips the existence check; the inline path-rejection in
	// Execute still applies regardless, so the model can never name a path.
	PersonaResolver func(name string) (string, error)

	// Personas is the dispatchable persona names, injected as the `persona`
	// argument's schema enum so the model can only pick a real specialist (and
	// gets validation for free). Empty leaves `persona` a free string. The
	// human-readable roster (what each persona is good for) rides the system
	// prompt when the proactive nudge is on; this is just the value set.
	Personas []string

	// Trusted reads the live Workspace Trust verdict for the cwd the
	// sub-agents would run in. An untrusted workspace degrades children
	// silently — they boot without project extensions, skills, or context
	// files, and only a stderr line in their own event log says so — so
	// Execute refuses the spawn with guidance to have the user run
	// `terva trust` (or pass allow_untrusted to proceed degraded). Nil
	// means the host doesn't track trust; the gate is skipped.
	Trusted func() bool

	// ConfirmUntrusted asks the USER whether to spawn into an untrusted
	// workspace, and is the whole reason that case is no longer a flat
	// refusal. Allowing runs the sub-agents degraded; refusing returns a
	// tool error saying so, which is the model's cue to stop asking and
	// let the user trust the workspace first.
	//
	// A host-injected closure for the same reason AllowBackend is one:
	// this package cannot import build (that would cycle), so the host
	// hands down a door onto its ConfirmGate. reason carries the gate's
	// refusal text so the model can tell "the user said no" from "there
	// was nobody to ask".
	//
	// Nil means this host has no interactive gate — headless, rpc, a
	// sub-agent's own registry — and the old refusal-with-guidance stands.
	// That is deliberate: a mode with no human attached must not block a
	// turn waiting for one.
	ConfirmUntrusted func(ctx context.Context, preview string) (allow bool, reason string)

	// Unattended, if set, returns the mark for a sub-agent that the turn at
	// work starts: the chain of that turn, when no person began it. Nil, or
	// a nil mark, is a sub-agent of attended work.
	//
	// 🔑 The host answers it. No argument of the tool reaches the mark, so
	// a model cannot set it and cannot clear it.
	Unattended func() *swarm.Unattended

	// AllowBackend gates and validates the `backend` argument — a request to run
	// the task on a NON-terva agent (see the worker package) instead of a native
	// sub-agent. The host supplies it: this package cannot import the worker
	// registry (that would cycle through build), so the host injects a closure
	// that reads the external-workers config gate LIVE and validates the name
	// against the registered backends. Returning an error rejects the spawn with
	// that message; returning nil allows it. Nil means this host offers no
	// external backends at all, and any `backend` request is refused.
	AllowBackend func(name string) error

	// Tickets is the ticket store behind the `ticket` argument, and nil when the
	// session has none. The host wires it from the built registry, which is the
	// only place the core exists. Nil makes a ticket spawn refuse rather than
	// silently spawn an unassigned sub-agent.
	Tickets *TicketCore
}

// SetHost updates the host provider/model this tool inherits for tier
// resolution and omitted-route spawns. Safe to call while a turn runs: a
// mid-session model swap mutates this live, and Execute reads through
// host() under the read lock. Implements HostRouted.
func (t *SwarmSpawnTool) SetHost(provider, model string) {
	t.hostMu.Lock()
	defer t.hostMu.Unlock()
	t.HostProvider = provider
	t.HostModel = model
}

func (t *SwarmSpawnTool) host() (provider, model string) {
	t.hostMu.RLock()
	defer t.hostMu.RUnlock()
	return t.HostProvider, t.HostModel
}

type swarmSpawnArgs struct {
	Task     string `json:"task"`
	Persona  string `json:"persona,omitempty"`
	Model    string `json:"model,omitempty"`
	Provider string `json:"provider,omitempty"`
	Tier     string `json:"tier,omitempty"`
	// Reasoning pins the sub-agent's thinking effort. Unlike Tier it is
	// orthogonal to the route: it is valid with a pinned model, with a tier,
	// or on its own, and it overrides the effort a tier resolved.
	Reasoning      string `json:"reasoning,omitempty"`
	AllowUntrusted bool   `json:"allow_untrusted,omitempty"`
	Backend        string `json:"backend,omitempty"`
	// Ticket assigns a ticket to the sub-agent: the supervisor claims it on the
	// child's behalf and renders it into the spawn context.
	Ticket string `json:"ticket,omitempty"`
	// DeliverableSchema is the structured-deliverable contract: a JSON
	// schema the sub-agent's report must match (see SpawnRequest.Schema).
	DeliverableSchema json.RawMessage `json:"deliverable_schema,omitempty"`
	// Targets makes the call a fan-out: one sub-agent for each target, with
	// {target} in Task replaced by it (swarm_spawn_targets.go).
	Targets []string `json:"targets,omitempty"`
}

const swarmSpawnSchema = `{
  "type": "object",
  "properties": {
    "task": {
      "type": "string",
      "description": "The full description of the task for the sub-agent. Be specific. The sub-agent has the same tools: read, write, edit, and bash. It uses this working directory. But it starts with no context from this conversation. When you give targets, the task is a template, and it must hold {target}."
    },
    "targets": {
      "type": "array",
      "items": {"type": "string"},
      "minItems": 1,
      "maxItems": 8,
      "description": "An optional list of 1 to 8 targets, for example directories, packages, or files. The tool starts one sub-agent for each target. Each sub-agent gets the task with {target} replaced by its own target. All the sub-agents use the same tier, persona, and deliverable_schema, so their reports have one shape. Use this field when many targets get the same task. Do not give ticket with this field."
    },
    "persona": {
      "type": "string",
      "description": "An optional persona that makes the sub-agent a specialist. Select the persona with a purpose that agrees with the task. Your instructions tell what each persona does well. Omit this field for a sub-agent with a general purpose."
    },
    "deliverable_schema": {
      "type": "object",
      "description": "An optional JSON schema. The report of the sub-agent must agree with this schema, and the \"type\" at the top level must be \"object\". The sub-agent then gets a deliver_result tool for this schema. The tool shows the JSON in the summary and on the swarm dashboard. Use this field when a program reads the result, for example a list of findings, a count, or a verdict. Omit it for an answer in prose."
    },
    "tier": {
      "type": "string",
      "enum": ["weak", "medium", "strong", "cheap", "host"],
      "description": "An optional tier for the sub-agent model, valid only when you omit model and provider. Use weak, medium, or strong for the strength of the model, which is never above the host model. Use cheap for a routine task, and the tool selects the least expensive model whatever the host model is. Use host to give the sub-agent the host model. The user's ladder gives the model and its provider, or the host model when it has none. If you omit this field, the tool uses the default tier of the user, or the host model without one."
    },
    "model": {
      "type": "string",
      "description": "An optional model id for the sub-agent. Usually omit model and provider, and the sub-agent then uses the provider, model, and authentication of the host session. A model id is valid for its provider only. Therefore, if you give this field, you must also give provider. Do not get the provider from the name of the model."
    },
    "provider": {
      "type": "string",
      "description": "An optional provider id. Usually omit model and provider, and the sub-agent then uses the host session. If you give this field, you must also give model."
    },
    "reasoning": {
      "type": "string",
      "description": "An optional effort level for the sub-agent. A low effort suits a task of search or collection. A high effort suits a task of design or diagnosis. This field is valid with any model, provider, or tier, because the effort is separate from the model. It overrides the effort that a tier selects. Omit this field, and the sub-agent then selects its own effort."
    },
    "allow_untrusted": {
      "type": "boolean",
      "description": "Set this to true only after the user refuses to trust this workspace but still wants sub-agents. The tool then starts each sub-agent with less capability: no project extensions, no skills, and no context files. Usually omit this field. If the workspace is not trusted, ask the user to run 'terva trust' first."
    },
    "backend": {
      "type": "string",
      "description": "Optional. Give this task to an external coding agent instead of a terva sub-agent, for example \"claude\" for Claude Code. The external agent works in its own checkout and uses its own tools and credentials. It reports its result in the same way as a terva sub-agent. This field is available only when the user permits external workers. Omit it for a usual terva sub-agent, which is almost always correct."
    },
    "ticket": {
      "type": "string",
      "description": "An optional ticket id to assign to the sub-agent. The tool claims the ticket for the sub-agent. The tool adds the ticket to the task text, so the sub-agent reads the plan and the criteria. The tool does not start the sub-agent when it cannot claim the ticket, and it names the reason. A sub-agent never closes a ticket. You read the report and you decide."
    }
  },
  "required": ["task"]
}`

func (t *SwarmSpawnTool) Name() string { return "swarm_spawn" }
func (t *SwarmSpawnTool) Description() string {
	return i18n.D("tool.swarm_spawn.description", "Start a sub-agent in the background to do an independent task at the same time as your own work. The tool returns the id of the sub-agent immediately, and the sub-agent continues while this conversation continues. Do not wait for the sub-agent before you start your next task.\n\nThe sub-agent uses this working directory and has the same tools. But it starts with no context from this conversation. Therefore give it a complete description of its task.\n\nUse this tool to divide work that is fully independent. For example, write the tests while you write the feature, or examine three files at the same time. Do not use this tool for a task of one small step, for steps that must occur in sequence, or when the user asks you to do the work yourself.\n\nWhen all of your sub-agents stop, you get one [auto-swarm update] message. This message gives the result of each sub-agent for you to summarize.\n\nGive `targets` to start one sub-agent for each target from one task template.\n\nGive `ticket` to assign a ticket to the sub-agent. The tool claims the ticket for the sub-agent and adds it to the task text. The tool does not start the sub-agent when it cannot claim the ticket, and it names the reason. A sub-agent never closes a ticket. You read the report and you decide.")
}

// Schema fills the two enums the const template leaves open. The `reasoning`
// enum always comes from provider.ReasoningLevels, because a hand-written copy
// of the ladder is how "max" came to be enforced but never advertised. The
// `persona` enum appears only when the host supplies dispatchable names, so the
// model can pick a real specialist and gets validation for free; with none it
// stays a free string.
func (t *SwarmSpawnTool) Schema() json.RawMessage {
	var m map[string]any
	if err := json.Unmarshal([]byte(swarmSpawnSchema), &m); err != nil {
		return json.RawMessage(swarmSpawnSchema)
	}
	if props, ok := m["properties"].(map[string]any); ok {
		if p, ok := props["reasoning"].(map[string]any); ok {
			p["enum"] = provider.ReasoningLevels
		}
		if len(t.Personas) > 0 {
			if p, ok := props["persona"].(map[string]any); ok {
				p["enum"] = t.Personas
			}
		}
	}
	if out, err := json.Marshal(m); err == nil {
		return out
	}
	return json.RawMessage(swarmSpawnSchema)
}

func (t *SwarmSpawnTool) Execute(ctx context.Context, raw json.RawMessage, progress func(string)) (core.ToolResult, error) {
	if t.Swarm == nil {
		return toolErr("swarm_spawn: swarm supervisor not available in this mode"), nil
	}
	if t.Enabled == nil || !t.Enabled() {
		return toolErr("swarm_spawn: auto-swarm is disabled. Ask the user to enable it from /settings before delegating sub-tasks."), nil
	}
	var a swarmSpawnArgs
	if err := json.Unmarshal(raw, &a); err != nil {
		return core.ToolResult{}, fmt.Errorf("invalid args: %w", err)
	}
	if len(a.Targets) > 0 {
		return t.fanOut(ctx, a, progress)
	}
	// 🚨 An explicit empty list with a template would start one sub-agent on
	// the literal {target}. A list that is absent, or empty beside a plain
	// task, is a single spawn: some models send [] for an optional array.
	if a.Targets != nil && strings.Contains(a.Task, spawnTargetPlaceholder) {
		return toolErr("swarm_spawn: targets is empty, and the task holds " + spawnTargetPlaceholder + ". Give 1 to 8 targets, or write the task without " + spawnTargetPlaceholder + "."), nil
	}
	task := strings.TrimSpace(a.Task)
	if task == "" {
		return toolErr("swarm_spawn: task is required"), nil
	}

	// Untrusted workspaces degrade sub-agents silently (no project
	// extensions/skills/context files), so surface it HERE, where the
	// calling agent can relay it and the user can fix it — not as a
	// stderr line buried in the child's own event log.
	untrusted := t.Trusted != nil && !t.Trusted()
	if untrusted && !a.AllowUntrusted {
		// Ask the USER, not the model. This used to be a tool error whose
		// text told the model to "ask the user to trust it" — and in a
		// 17.5-hour session that hit it five times across 24 hours, the
		// model relayed it exactly zero times: not one of its 195
		// user-facing messages mentioned trust. A refusal only a human can
		// clear cannot be delivered through a channel the human never
		// reads, so it goes to the approval gate instead, where allowing
		// means "run degraded" and refusing means "I would rather fix the
		// trust".
		if t.ConfirmUntrusted != nil {
			allow, reason := t.ConfirmUntrusted(ctx, untrustedSpawnPreview)
			if !allow {
				return toolErr("swarm_spawn: " + untrustedDeclined(reason)), nil
			}
		} else {
			// No gate wired (headless, rpc, a host with no confirmer). The
			// advice has to name a fix that works right now: /trust applies
			// to the running session, no restart.
			return toolErr("swarm_spawn: this workspace is untrusted, so sub-agents would run WITHOUT its project extensions, skills, and context files. Ask the user to trust it — `/trust` in the TUI, the trust toggle in settings, or `terva trust` in a shell — then retry. It takes effect immediately; no restart. If the user explicitly wants degraded sub-agents instead, retry with allow_untrusted: true."), nil
		}
	}

	persona := strings.TrimSpace(a.Persona)
	if persona != "" {
		// Security: a model-supplied persona may only NAME a trusted persona,
		// never a path — it must not point a sub-agent at an arbitrary file.
		if strings.ContainsAny(persona, `/\`) || strings.HasSuffix(persona, ".md") {
			return toolErr("swarm_spawn: persona must be a built-in/installed persona NAME, not a path"), nil
		}
		if t.PersonaResolver != nil {
			resolved, err := t.PersonaResolver(persona)
			if err != nil {
				return toolErr("swarm_spawn: " + err.Error()), nil
			}
			persona = resolved
		}
	}

	hostProvider, hostModel := t.host()
	route, errMsg := resolveSpawnRoute(a, hostProvider, hostModel, t.Tiers, t.defaultTier())
	if errMsg != "" {
		return toolErr("swarm_spawn: " + errMsg), nil
	}
	// 🔑 A rung on another provider that cannot run refuses the spawn. It does
	// not fall back to the host model: the person chose a cheaper route, and a
	// silent fallback would bill the dearest one in its place.
	if msg := t.checkTierRoute(route, hostProvider); msg != "" {
		return toolErr("swarm_spawn: " + msg), nil
	}

	// A request to run this task on an external agent is gated and validated by
	// the host (the config gate is read live there, and the name is checked
	// against the registered backends). A native sub-agent — the overwhelming
	// default — leaves this empty and the whole check is skipped.
	backend := strings.TrimSpace(a.Backend)
	if backend != "" {
		if t.AllowBackend == nil {
			return toolErr("swarm_spawn: external worker backends are not available in this host; omit `backend` to spawn a native sub-agent"), nil
		}
		if err := t.AllowBackend(backend); err != nil {
			return toolErr("swarm_spawn: " + err.Error()), nil
		}
	}

	// 🚨 A chain that no person began never merges, and each sub-agent of
	// such a chain holds that rule on its own gate. An external worker is a
	// process with no terva gate, so no rule would reach it.
	//
	// A process that is itself a sub-agent of such a chain has the mark for
	// all that it does. The swarm holds both rules again at the spawn, and
	// this check is here for the words that the model reads.
	var mark *swarm.Unattended
	if t.Unattended != nil {
		mark = t.Unattended()
	}
	if mark == nil {
		mark = swarm.ProcessMark()
	}
	if mark != nil && backend != "" {
		return toolErr("swarm_spawn: no person began this chain, and such a chain cannot start an external worker, because terva cannot hold the merge rule in that process. Omit `backend` to spawn a native sub-agent, which works under the same rules as you do."), nil
	}

	// The deliverable schema becomes the child's deliver_result argument
	// schema verbatim, so it must parse and be a top-level object (a
	// provider requirement for tool schemas) BEFORE anything spawns.
	if len(a.DeliverableSchema) > 0 {
		var m map[string]any
		if err := json.Unmarshal(a.DeliverableSchema, &m); err != nil {
			return toolErr(fmt.Sprintf("swarm_spawn: deliverable_schema does not parse: %v", err)), nil
		}
		if typ, _ := m["type"].(string); typ != "object" {
			return toolErr(`swarm_spawn: deliverable_schema must declare "type": "object" at the top level (it becomes the sub-agent's deliver_result argument schema)`), nil
		}
	}

	// A ticket assignment resolves BEFORE anything spawns, so a sub-agent never
	// starts on work it cannot hold. The refusal names the reason, because the
	// model has to decide what to do instead, and "not ready" alone would send it
	// guessing.
	schema := a.DeliverableSchema
	var assigned *ticket.Ticket
	if ref := strings.TrimSpace(a.Ticket); ref != "" {
		if t.Tickets == nil {
			return toolErr("swarm_spawn: this session has no ticket store, so `ticket` cannot be assigned. Omit it to spawn an unassigned sub-agent."), nil
		}
		tk, refusal, err := t.Tickets.spawnTicket(ctx, ref)
		if err != nil {
			return toolErr("swarm_spawn: " + err.Error()), nil
		}
		if refusal != "" {
			return toolErr("swarm_spawn: " + refusal), nil
		}
		assigned = tk
		// The ticket IS the briefing. A sub-agent starts with no conversation
		// context, and the ticket already holds what a briefing would repeat.
		//
		// The id LEADS the task text so the swarm recap names the ticket the child
		// was working. The recap prints a truncated task line, and a brief appended
		// at the end falls outside that window, so a dispatcher reading the recap
		// would not learn which ticket the report belongs to.
		task = "Ticket " + tk.ID + ". " + task + "\n\n" + ticketBrief(tk)
		// The criteria become the report contract, so the dispatcher's review is a
		// structured check rather than a reading of prose.
		schema = spawnSchema(schema, tk)
	}

	req := swarm.SpawnRequest{
		Task:      task,
		Model:     route.Model,
		Provider:  route.Provider,
		Reasoning: route.Reasoning,
		Persona:   persona,
		Backend:   backend,
		Schema:    schema,
		// The host's mark, read above. The model's arguments hold none.
		Unattended: mark,
	}
	// The rung that a step climbs from. A spawn on the host model, on a model
	// that the call named, or on a backend has no rung.
	if route.Inherited && route.TierName != TierHost && backend == "" {
		req.Tier = route.TierName
	}
	// Stamp the spawn with the host conversation's session id so the child's
	// meta.json records which conversation it belongs to and the /swarm
	// dashboard can scope to it. The dispatch context carries the calling
	// agent; a live-only conversation (no transcript) leaves the stamp empty.
	if ag := core.AgentFromContext(ctx); ag != nil {
		if sid, _ := ag.SessionIdentity(); sid != "" {
			req.SessionID = sid
		}
	}
	agent, err := t.Swarm.SpawnReq(ctx, req)
	if err != nil {
		return core.ToolResult{}, fmt.Errorf("swarm_spawn: %w", err)
	}
	// The claim names the sub-agent, and that id exists only once the spawn has
	// minted it, so this cannot happen before the spawn. A claim that fails here
	// would leave a sub-agent running on work it does not hold, which is the one
	// state the pre-flight check exists to prevent. It stops instead.
	if assigned != nil {
		if err := t.Tickets.claimForAgent(ctx, assigned.ID, agent.ID, agent.Dir); err != nil {
			_ = t.Swarm.Stop(agent.ID)
			return toolErr(fmt.Sprintf("swarm_spawn: spawned %s but could not claim %s for it: %v. The sub-agent was stopped, and nothing holds the ticket.", agent.ID, assigned.ID, err)), nil
		}
	}
	if t.OnSpawned != nil {
		t.OnSpawned(agent, task)
	}

	// The tier the route used: the one the call named, or the default.
	tier := route.TierName
	var sb strings.Builder
	fmt.Fprintf(&sb, "spawned sub-agent %s\n", agent.ID)
	fmt.Fprintf(&sb, "task: %s\n", truncateTask(task, 200))
	if assigned != nil {
		// The spawn-time claim is a write this tool made outside the swarm, so it
		// is named here rather than left for the dispatcher to discover.
		fmt.Fprintf(&sb, "ticket: %s claimed for this sub-agent, expiring in %s\n", assigned.ID, spawnClaimExpiry)
	}
	if persona != "" {
		fmt.Fprintf(&sb, "persona: %s\n", persona)
	}
	if backend != "" {
		// Name it so the coordinator knows this one runs elsewhere — its result
		// comes back the same way, but it is not a native terva sub-agent.
		fmt.Fprintf(&sb, "backend: %s (external worker)\n", backend)
	}
	// 🔑 A tier that came from the default says so. The model did not ask for
	// it, so without the mark a coordinator reads a cheap sub-agent as its own
	// choice, and it cannot learn that `tier: host` is there to ask for.
	switch {
	case !route.Tier.IsZero() && route.FromDefault:
		fmt.Fprintf(&sb, "model: %s (tier %s, the default tier of the user; give tier host for the host model)\n", route.Tier.Label(), tier)
	case !route.Tier.IsZero():
		fmt.Fprintf(&sb, "model: %s (tier %s)\n", route.Tier.Label(), tier)
	case tier == TierHost && route.Inherited:
		fmt.Fprintf(&sb, "model: %s (tier host: the host model)\n", route.Model)
	case tier != "" && route.Inherited && route.FromDefault:
		fmt.Fprintf(&sb, "model: %s (the default tier %s is unavailable for %s; host model)\n", route.Model, tier, route.Provider)
	case tier != "" && route.Inherited:
		fmt.Fprintf(&sb, "model: %s (tier %s unavailable for %s; host model)\n", route.Model, tier, route.Provider)
	case route.Inherited && route.Model != "":
		fmt.Fprintf(&sb, "model: %s (inherited from host)\n", route.Model)
	case route.Model != "":
		fmt.Fprintf(&sb, "model: %s\n", route.Model)
	}
	if route.Provider != "" {
		if route.Tier.Provider != "" {
			fmt.Fprintf(&sb, "provider: %s (from the rung; the host runs on %s)\n", route.Provider, hostProvider)
		} else if route.Inherited {
			fmt.Fprintf(&sb, "provider: %s (inherited from host)\n", route.Provider)
		} else {
			fmt.Fprintf(&sb, "provider: %s\n", route.Provider)
		}
	}
	// The tier label already carries its own effort, so name the effort on its
	// own line only when the tier did not print it.
	if route.Reasoning != "" && route.Tier.Reasoning != route.Reasoning {
		fmt.Fprintf(&sb, "thinking: %s\n", route.Reasoning)
	}
	if untrusted {
		sb.WriteString("note: UNTRUSTED workspace — the sub-agent runs without project extensions, skills, or context files.\n")
	}
	// Lead with the fact that completion is PUSHED. "Once it has run,
	// session_inspect accepts <id>" read as an instruction to go and look,
	// and a caller with no way to wait invents one — polling the id, or
	// watching the child's files change from a shell. Neither is needed.
	sb.WriteString("\nThe sub-agent is running in the background. Use /swarm in the TUI to monitor it. ")
	sb.WriteString("You do NOT need to wait or poll for it: when its task finishes you are re-invoked automatically with an [auto-swarm update] carrying its findings. ")
	fmt.Fprintf(&sb, "If you do want to look in mid-run, session_inspect takes %q as a session_id and streams what the sub-agent has written so far (the id is NOT a project session id). ", agent.ID)
	sb.WriteString("This conversation continues immediately; work on the next thing, or end your turn if nothing else is pending.")
	// What the OTHER outstanding sub-agents have cost so far. Delegation is the
	// only action whose price is unbounded by the coordinator's own turn, and
	// until now that price arrived only in the recap — after the next spawn
	// decision had already been made.
	sb.WriteString(spawnCostFooter(t.Swarm))
	return core.ToolResult{
		Content: []provider.Content{provider.TextBlock{Text: sb.String()}},
		Details: map[string]any{
			"agent_id":  agent.ID,
			"task":      task,
			"persona":   persona,
			"model":     route.Model,
			"tier":      tier,
			"provider":  route.Provider,
			"reasoning": route.Reasoning,
			// True when the tier came from swarm_default_tier and not from
			// the call.
			"tier_from_default": route.FromDefault,
		},
	}, nil
}

// spawnRoute is the resolved (provider, model) the sub-agent runs on. The
// two fields are a pair: a model id is only meaningful with its provider.
type spawnRoute struct {
	Model     string
	Provider  string
	Inherited bool // both model+provider were omitted → inherits the host route
	// Tier is what the tier resolved to, when one did. A tier can move the
	// MODEL, the thinking EFFORT, or both — on a provider that ships one
	// good model the effort is the only lever there is — so the whole pick
	// is kept rather than just the id.
	Tier TierPick
	// Reasoning is the effort the child is pinned to; empty lets it resolve
	// its own, which is what an untiered spawn has always done.
	Reasoning string
	// TierName is the tier the route used: the one the call named, or the
	// default. Empty when the route used none, which is the case for a spawn
	// that names a model and a provider, whatever tier sits beside them.
	TierName string
	// FromDefault says that TierName came from swarm_default_tier.
	FromDefault bool
}

// resolveSpawnRoute pins the sub-agent's (model, provider) pair. An explicit
// model+provider passes through; omitting both inherits the host's resolved
// route so the sub-agent shares the parent session's provider/model/auth,
// with an optional tier picking a cheaper model from the host provider's
// ladder, on the provider its rung names, which is the host's unless the rung
// names another (an unresolved tier falls back to the host model, still on
// the host provider). A lone model or provider is rejected:
// the sub-agent must not guess the missing partner or infer a provider from
// a model id. Pure (no I/O) so it is unit-testable.
//
// defaultTier is the user's swarm_default_tier, already checked: a rung of the
// ladder, or empty. It acts on one case alone, a spawn that names no tier, no
// model and no provider. The tier `host` asks for the host model whatever the
// default is.
//
// 🔑 The tier is read only when the spawn names no model and no provider, and
// the default follows that rule. A spawn that names both runs on that model,
// with a tier beside them or without one. A default that could move a pinned
// model would make "run this on that model" mean something else on the next
// machine.
func resolveSpawnRoute(a swarmSpawnArgs, hostProvider, hostModel string, tiers SwarmTierMap, defaultTier string) (route spawnRoute, errMsg string) {
	model := strings.TrimSpace(a.Model)
	providerID := strings.TrimSpace(a.Provider)
	tier := strings.ToLower(strings.TrimSpace(a.Tier))

	if (model == "") != (providerID == "") {
		return spawnRoute{}, "set model and provider together, or omit both (optionally with a tier) to inherit the host session"
	}
	if model == "" && providerID == "" {
		route.Inherited = true
		providerID = strings.TrimSpace(hostProvider)
		if tier == "" && defaultTier != "" {
			tier, route.FromDefault = defaultTier, true
		}
		route.TierName = tier
		// `host` resolves nothing: the model stays empty here, and the line
		// below gives the route the host model.
		if tier != "" && tier != TierHost {
			route.Tier = ResolveSwarmTier(hostProvider, hostModel, tier, tiers)
			model, route.Reasoning = route.Tier.Model, route.Tier.Reasoning
			// A rung can name another provider. The model and the provider
			// travel together, or a DeepSeek model id goes to Kimi.
			if route.Tier.Model != "" || route.Tier.Provider != "" {
				providerID = route.Tier.RouteProvider(hostProvider)
			}
		}
		// A rung on another provider with no model keeps the empty model,
		// and the route check refuses it. The host model on that provider
		// is a model nobody named for it.
		if model == "" && route.Tier.Provider == "" {
			model = strings.TrimSpace(hostModel)
		}
	}
	// Effort is orthogonal to the route, so it lands outside the branch above:
	// a caller that pinned a model still gets to say how hard it thinks, and on
	// a provider that ships one good model that is the only lever there is. An
	// explicit value beats whatever effort the tier resolved.
	if r := strings.ToLower(strings.TrimSpace(a.Reasoning)); r != "" {
		if !provider.ValidReasoningLevel(r) {
			return spawnRoute{}, "reasoning must be " + provider.ReasoningLadder()
		}
		route.Reasoning = r
	}
	route.Model = model
	route.Provider = providerID
	return route, ""
}

// ResolveTierRoute is the route of a spawn that names a tier and no model and
// no provider, on a host that runs hostModel on hostProvider. It runs the
// route function of swarm_spawn, so a caller that spawns by tier, such as the
// workflow host, cannot drift from it. The host cap applies. No default tier
// applies, because the caller named the tier.
func ResolveTierRoute(hostProvider, hostModel, tier string, tiers SwarmTierMap) (providerID, model, reasoning string) {
	// A call with no model and no provider cannot get the one error that
	// resolveSpawnRoute returns for a route, and it carries no reasoning to
	// refuse.
	route, _ := resolveSpawnRoute(swarmSpawnArgs{Tier: tier}, hostProvider, hostModel, tiers, "")
	return route.Provider, route.Model, route.Reasoning
}

// checkTierRoute returns why a route on a rung of another provider cannot run,
// and empty when it can or when the route is on the host provider.
func (t *SwarmSpawnTool) checkTierRoute(route spawnRoute, hostProvider string) string {
	if route.Tier.Provider == "" {
		return ""
	}
	setting := fmt.Sprintf("swarm_tiers.%s.%s", hostProvider, route.TierName)
	if route.Tier.Model == "" {
		return fmt.Sprintf("%s names provider %q and no model, and that provider has no built-in model for the rung. No sub-agent started. Name the model in the rung (see terva models tiers)", setting, route.Tier.Provider)
	}
	if t.CheckRoute == nil {
		return fmt.Sprintf("%s names provider %q, and this host cannot check a route on another provider; no sub-agent started", setting, route.Tier.Provider)
	}
	if err := t.CheckRoute(route.Tier.Provider, route.Tier.Model); err != nil {
		return fmt.Sprintf("%s names %s, and that route cannot run: %v. No sub-agent started. Fix the rung or its credential (see terva models tiers)", setting, route.Tier.Label(), err)
	}
	return ""
}

// defaultTier returns the user's default tier as the route resolver takes it:
// a rung of the ladder, or empty when none is set.
func (t *SwarmSpawnTool) defaultTier() string {
	if t.DefaultTier == nil {
		return ""
	}
	tier, _ := SwarmDefaultTier(t.DefaultTier())
	return tier
}

func toolErr(msg string) core.ToolResult {
	return core.ToolResult{
		Content: []provider.Content{provider.TextBlock{Text: msg}},
		IsError: true,
	}
}

func truncateTask(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n-3] + "..."
}

// untrustedSpawnPreview is what the approval prompt shows. It has to carry
// the whole decision on its own: the dialog gives the user a tool name and
// this line, and the tool name alone ("swarm_spawn_untrusted") says nothing
// about what allowing costs.
const untrustedSpawnPreview = "workspace is untrusted — sub-agents would run WITHOUT its project extensions, skills and context files. Allow to spawn degraded; refuse and trust the workspace (/trust) to spawn with full context."

// untrustedDeclined is the model's half of a refusal. It says what the user
// chose so the model stops re-attempting the spawn — the failure mode this
// whole change exists to fix was a model that hit the same wall five times —
// and names allow_untrusted as the explicit override rather than leaving the
// model to rediscover it.
func untrustedDeclined(reason string) string {
	msg := "the user declined to spawn sub-agents into this untrusted workspace"
	if reason != "" {
		msg += " (" + reason + ")"
	}
	return msg + ". Do NOT retry the spawn: either the user is about to trust the workspace (`/trust`, the settings toggle, or `terva trust` — it takes effect immediately, no restart) and you should wait for them to say so, or they want this work done in the main session instead. Retry only if the user explicitly asks for degraded sub-agents, and then pass allow_untrusted: true."
}
