# terva CLI reference

Flags, tools, run modes, and the data directory. The interactive
TUI's own surface (slash commands, keys) lives in [tui.md](tui.md).

## Ways to run terva

terva is one binary and one agent core. What changes between these shapes is
**where the session lives** and **how you reach it**. Every front end drives
the same core over the [control plane](controllers.md) (same sessions, same
permissions, same event stream), so you can even mix them against one session.

**1. The terminal UI: `terva`** *(the default)*
Everything runs in one process bound to your terminal: the agent loop, the
tools, the session. Start it, work, exit. Sessions persist to disk (reopen with
`--continue` / `--resume`), but the *process* is your terminal: close the
terminal and the agent stops. It is the simplest, fastest way to work on one
machine, and what you get by just running `terva`. Guide: [tui.md](tui.md).

**2. The web daemon: `terva web`**
A long-lived server *holds* the workspace. The agent, sessions, credentials,
and tools all live in the daemon; a browser is a thin client that renders and
controls over the wire. The daemon keeps running when no one is watching, so you
can drive it from a browser on any device, disconnect and reconnect without
losing the live turn, and put several clients on one session at once. Run it as
a service for always-on, phone, or remote access. Guide: [web.md](web.md).

**3. The web daemon + an attached terminal: `terva web` + `terva attach`**
The same persistent daemon as (2), reached with the **terminal UI** instead of
(or alongside) a browser. `terva attach <url>` connects the full TUI to a
running daemon as a client; the state stays in the daemon, so the terminal is
disposable and reattachable: the conversation survives a dropped connection,
and the same session is reachable from a terminal and a browser at once. Paired
with a detach tool and systemd it becomes a **persistent terminal** that is
always your live session ([web.md](web.md#a-persistent-terminal)).

The dividing line is where state lives: in (1) it lives in the terminal process
(ephemeral process, on-disk session); in (2) and (3) it lives in a **daemon**,
and the client, browser or terminal, is disposable.

| | `terva` | `terva web` | `terva web` + `attach` |
|---|---|---|---|
| Front end | terminal | browser | terminal |
| Session lives in | terminal process | a daemon | a daemon |
| Survives client disconnect | resumable from disk | yes, live | yes, live |
| Reach from other devices | no | yes | same-host / tunnel |
| Best for | single-machine work | always-on, mobile, remote | a persistent, reattachable TUI |

Beyond these interactive shapes, terva runs headless too: **print**, **json**,
**rpc**, **acp** (editor integration), **replay**, and chat **bot** connectors,
all in [Modes](#modes) below.

## Flags

`terva desktop` opens a native window with an owned loopback server. The full
build includes it, and the min build does not. `--desktop-port PORT` selects a fixed port;
the default is random. `--desktop-app talkoot` opens the window on the
Talkoot app instead of the panel. Closing the window stops the server and preserves
session records. See [Native desktop window](web.md#native-desktop-window)
for runtime requirements and provider login.

| Flag | Description |
|---|---|
| `--provider <id>` | Pick the provider. Around thirty are built in: `anthropic`, `openai`, `openai-codex`, `google`, `kimi`, `deepseek`, `groq`, `mistral`, `xai`, `github-copilot`, `openrouter`, `amazon-bedrock`, `ollama`, `openai-compatible`, `anthropic-compatible`, and more. [providers.md](providers.md) has the full list with login methods; `terva --list-models` prints what your credentials can actually reach. |
| `--model <id>` | Pick the model (see `--list-models`; `--list-models=available` shows only what your credentials can use right now, `--list-models=live+` hides unconfigured catalog noise; see [models.md](models.md)). |
| `--list-models[=<filter>]` | Print the known models and exit. `<filter>` is a comma list of sources (`user`, `live`, `catalog`, `speculative`), a tier threshold like `live+` (that tier and above), or `available` (only providers whose credentials resolve right now). Terms AND together. |
| `--api-key <key>` | Override the API key. |
| `--base-url <url>` | Override the provider base URL (tests, self-hosted). |
| `--insecure` | Skip TLS verification for the inference `--base-url`. Gated to `openai-compatible`/`anthropic-compatible`/`ollama` with an explicit `--base-url`; auth, discovery, and every other provider keep normal verification. For a self-signed local endpoint, nothing else. |
| `--temperature <n>` | Sampling temperature, `0`–`2`. Omit for the provider default. |
| `--system-prompt <text>` | Replace the default system prompt for this run (also overrides `$TERVA_HOME/SYSTEM.md`). |
| `--append-system-prompt <text>` | Append text to the system prompt (repeatable). |
| `--portable`, `--portable=strict` | Strip terva's harness-local self-context from the system prompt, so the agent runs on what its briefing gave it rather than on descriptions of terva's own machinery. For driving terva as a worker from another harness: the `terva:portable` worker backend spawns `terva rpc --portable`. **It is not a run mode**: it changes prompt content only, leaves the tool surface untouched, and pairs with `-p` / `--json` / `rpc`, which are the headless modes. `--portable` drops the harness-local segments (docs and status hints, auto-swarm, cast, tasks, swarm-child, restricted-workspace, footer) while keeping terva's own discovery; `--portable=strict` drops that discovery too (`AGENTS.md`, the skills manifest, lore), which takes the system prompt to roughly 800 bytes, so use it to prove a briefing stands alone rather than as a way to trim context. |
| `--persona <name\|path>` | Load a persona (a built-in/on-disk name, or a path to a `.md` file) as the agent's identity. Omitted, it resolves via `Persona.md`, the `default_persona` config key, then the built-in default. See [personas.md](personas.md). |
| `--recruit <talkoot>` | With `terva attach`, open a new Talkoot recruiter session for that talkoot. It runs Hautoja, unless `--persona` names another persona. The session greets you with static text and makes no model call until you write. It reads the roster, asks about the job, and proposes a member for you to approve in the talkoot's inbox. Other modes refuse the flag, because a talkoot runs in the daemon. |
| `--context-file <path>` | Inject a file's contents into the system prompt (repeatable). |
| `--thinking off\|minimal\|minimum\|low\|medium\|high\|maximum\|max` | Set thinking level on supported models (default: off). `minimal` is an accepted alias for `minimum`. `maximum` and `max` are DIFFERENT rungs: `maximum` is the long-standing top (sent as `xhigh`), while `max` is a tier above it, sent natively only to models that have one (gpt-5.6, gpt-6, adaptive Claude) and clamped to `maximum` elsewhere. This sets the level for the run; a single session can override it, see [Per-session thinking](#per-session-thinking). |
| `-c`, `--continue` | Resume the latest session for this cwd. |
| `-r`, `--resume [id]` | Open the session picker at startup, showing titles, age, model, size, cost; Esc keeps the fresh session. With an `id` (the transcript's filename stem), resume that session directly, no picker. Also works attached: `terva attach -r`. |
| `--session <path>` | Resume a specific session file. |
| `--no-session` | Don't read or write session files. |
| `--replay <path>` | Play a recorded transcript back through the TUI instead of starting a live session (see Modes). |
| `--speed <x>` | Playback multiplier for a replay: `0.5` plays at half the recorded pace, `2` at double. The `[` and `]` keys change it during playback. |
| `--cwd <path>` | Use `<path>` as the working directory. |
| `--add-dir <path>` | Grant writes in an additional existing directory. Repeat the flag for each peer directory. |
| `--trust` | Trust the cwd for **this run only**: project-local extensions, skills, hooks, MCP, and context files load as if the directory were in the trust store, but nothing is persisted. The headless analog of answering the TUI's trust prompt; `terva trust` is the persistent form. |
| `--project` / `--no-project` | Force project-scoped mode on / off for this run, overriding `project_scoped` in `.terva/config.json`. Scoped: data lives in a project-local home and only the project's own extensions load; login and trust stay global. |
| `-e`, `--ext <path>` | Load an extension from `<path>` for this run (repeatable; wins against installed extensions of the same name). |
| `--no-workspace-tools` | Turn off the whole built-in base tool set: read/write/edit/bash/grep/glob plus `terva_status`, `session_inspect`, `ask_user_question`, the `task_*` board, `activate_tools` (lazy activation), and (if configured) `generate_image`; extensions, MCP, and skills stay, leaving an agent with its integrations but no host filesystem/shell. |
| `--no-ext` | Turn off extension discovery for this run. `--ext` still works on top, so `--no-ext --ext ./x` runs only `x`. |
| `--no-mcp` | Turn off MCP servers for this run. |
| `--extensions <csv>` | Only load the listed installed extensions, by manifest name (repeatable). Restrict-only: `--ext` paths bypass it, config disables still subtract. Narrows which extensions are **loaded and spawned**, so a group-room Discord bot gets `--extensions calendar`, so your mail extension's process never starts. It does **not** narrow bundle contributions: the skills, personas, and lore scanners honor only `enabled`/`disable_extensions`, so an excluded extension's bundled content still reaches the prompt. To exclude a bundle too, disable the extension. See [extensions.md](extensions.md#bundle-contributions). |
| `--mcp <csv>` | Only start the listed MCP servers, by name (repeatable). Same restrict-only semantics; the `/mcp` dialog can't live-enable an excluded server for the run. |
| `--no-tools` | All three building blocks above together (plus the `skill` tool), so no tools at all. |
| `--no-skill` | Disable all skills, including built-ins. No `skill` tool is registered and the system prompt has no skill manifest. |
| `--no-builtin-skills` | Drop only the skills compiled into the binary; user and project skills still load. |
| `--no-always-on-skills` | Pin no skill body into the system prompt for this run. Discovery is untouched, so the skills stay loadable on demand and return to the manifest. See [skills.md](skills.md#always-on-skills). |
| `--pin-skill <name>` | Pin one more skill body into the system prompt for this run (repeatable). Adds to the `always_on_skills` config rather than replacing it; `--no-always-on-skills` overrides it. |
| `--tools <csv>` | Only enable the listed (built-in) tools. |
| `--chat` | Conversational meta-mode: all tools off + a talk-naturally, non-coding identity, for fronting a conversation with a persona or card. Mutually exclusive with `--play`. See [personas.md](personas.md#chat-and-play-modes). |
| `--play` | Roleplay/simulation meta-mode: extensions + MCP only (like `--no-workspace-tools`) + an embodied identity, for acting in a [world extension](extensions.md). Mutually exclusive with `--chat`. |
| `--card <path>` | Load a SillyTavern Character Card V2 (`.json` or `.png`) as the immersive chat/play identity. Implies `--chat` when no mode is set; not valid in regular coding mode. See [personas.md](personas.md#character-cards) and [debugging-prompts.md](debugging-prompts.md). |
| `--greeting <n>` | With `--card`, which opening line to seed: `0` = `first_mes`, `1..N` = alternate greetings. |
| `--as <name>` | What a card's `{{user}}` macro resolves to (defaults to the saved name, else `"User"`). |
| `--cast NAME=REF` | Declare an actor a `--play` director can voice via the `actor_spawn` tool (`REF` = a persona name or a card path); repeatable. Implies `--play`; rejected with `--chat`. A trusted project's `.terva/cast.json` can declare a cast too. See [personas.md](personas.md#cast-and-actor-dispatch). |
| `--no-lore` | Disable the lore keyed-context primitive for this run: no discovery, no injection. See [debugging-prompts.md](debugging-prompts.md). |
| `--no-memory` | Disable agent-curated durable memory for this run, entirely: no `memory` tool, no injected block, and no memory file read or written. Memory is on by default (config `memory`). |
| `--no-ticket` / `--no-tickets` | Drop the `ticket_*` tools and their prompt guidance for this run. `terva ticket` still reaches the `.tickets/` store, so an agent that opts out works the ledger on the command line instead. The tools are on by default wherever a store governs the cwd (config `tickets`; a project's `.terva/config.json` may also set `false`, never `true`). |
| `--max-steps <n>` | Cap agent loop iterations to a positive integer. Omit the flag for the default (unlimited); `0` is rejected. |
| `--approval MODE` | Approval mode: `plan` (read-only only), `ask` (confirm everything), `auto-edit` (read-only + file editors run freely, the rest asks), `workspace` (built-in tools + read-only tools run, foreign side-effecting tools ask; the interactive default), `yolo` (run freely; the headless default). Combines with permission rules in config, see [permissions.md](permissions.md). In print / json / rpc modes anything that would need a prompt is **refused** with a model-readable message; allow rules and the mode's auto-allows still run. |
| `--jail` / `--no-jail` | Force the sandbox on / off at startup. Default: on for an interactive session (so the trusted built-in tools stay confined to the cwd), off for headless modes. `/jail` and `/unjail` toggle it at runtime in the TUI. |
| `--no-yolo` | Alias for `--approval ask`. In the interactive TUI a dialog shows the tool name and a one-line preview of its args with five choices (yes, always-this-tool, always-this-tool-saved, always-this-session, no). In print / json / rpc modes there is no prompt to confirm at, so every not-pre-allowed tool call is **refused** rather than run unconfirmed. Use permission rules, an approval carrier (below), or omit the flag for unattended automation. |
| `--rpc-approvals` | In `rpc` mode, answer confirmation prompts over the JSON-RPC wire, where the driver receives an approval request and replies, instead of refusing them. Opt-in: a driver that never answers keeps the safe refuse-by-default. See [rpc.md](rpc.md). |
| `--approval-socket <path>` | Carry `rpc`-mode approvals through a local MCP approval bridge at a Unix socket (terva's own MCP client). The transport-opaque sibling of `--rpc-approvals`; a backend sets one or the other, never both. Fail-closed if the bridge won't start. |
| `--approval-http <addr>` | Carry `rpc`-mode approvals through a Streamable-HTTP MCP permission endpoint (a remote orchestrator). The networked sibling of `--approval-socket`, used only when no local socket carrier claimed the gate. Fail-closed. |
| `--team-socket <path>` | Run the Talkoot MCP bridge at a Unix socket as the `rpc` run's only MCP server, so a `terva:portable` member can reach its team. The worker runner sets it. `terva rpc` exits if the bridge does not load. See [rpc.md](rpc.md). |
| `--connector-manifest <path>` | Load one external chat connector from a `connector.json` for this invocation only (repeatable). Nothing is discovered and nothing persists, following the `--ext` precedent, for connector development. See [connectors.md](connectors.md). |
| `--allow-restart` | Enable Tier-1 self-restart: the agent (via the `terva_restart` tool) or the control plane can re-exec terva into the currently-installed binary. The TUI restores the terminal and resumes its session (`/restart`); web clients reconnect. Off by default. `--web-allow-restart` is an accepted alias, because the capability is not web-only. Needs a platform with `exec(2)`: on Windows the flag warns and does nothing, and no restart control is offered rather than one that could only ever fail. |
| `--swarm-worktrees` | Give each swarm sub-agent its own git worktree instead of sharing the host tree, leased from the built-in worktree engine (the cwd must be a git repo). Overrides the config's `swarm_worktrees` for this run. |
| `--swarm-agent <socket>` | Internal: marks this process a swarm-spawned agent and points it at its supervisor inbox socket. Set by the swarm engine, not by hand. |
| `--substrate <scheme>:<ref>` | Reserved: binds a dispatched actor to a shared authoritative state surface (a world instance, a task board). Threaded through the swarm boot spec; nothing resolves it yet, and empty means the parent projects the substrate. |
| `--dump-prompt[=text\|json\|raw\|sizes\|wire]` | Assemble the prompt for the pending turn, print it, and exit before any model call. `sizes` reports per-section and per-tool byte/token weight; `wire` prints the serialized provider request as JSONL, one line per input item, so two dumps can be diffed to find where a cached prefix diverges. Honors `--session` (read-only). Needs no credential, being a debugging and assertion tool. See [debugging-prompts.md](debugging-prompts.md). |
| `-h`, `--help` | Show the help screen (modes, commands, flags). |
| `-v`, `--version` | Print the version, commit, and build date. |

A few flags are still accepted but do nothing, kept so old scripts don't
break: `--with-skills` / `--with-skill` (user skills load by default now),
`--experimental-oauth` (subscription login is always available), and
`--tui-legacy` / `--tui-ctrlproto` (the legacy TUI driver was removed; the
ctrlproto carrier is the only backend).

### Web-mode flags

These apply to `terva web` / `--web` (see Modes). The server binds
loopback with no auth by default; most flags below exist to widen that
safely (`--web-stage` is the exception: it mounts an extra surface, not auth).
Details in [web.md](web.md), and [secrets.md](secrets.md) for minting the
bearer token with `terva secret web-token`.

| Flag | Description |
|---|---|
| `--web-addr <host:port>` | Listen address (default `127.0.0.1:8730`). |
| `--web-token <token>` | Require this bearer token on requests. The simplest way to expose the panel beyond loopback, but `ps` shows it to every local user, so for anything long-lived use one of the next two. |
| `--web-token-file <path>` | Read the bearer token from a file. Never enters the environment; pairs with systemd `LoadCredential=`. Missing or empty is a startup error, never a silent fall back to no auth. |
| `TERVA_WEB_TOKEN` (env) | The bearer token, for systemd `EnvironmentFile=`. Scrubbed from `os.Environ()` once read, so a child that inherits it (the agent's shell) can't see it with `env`. But the value **remains in `/proc/<pid>/environ`**, where any same-UID process can still read it back. Use `--web-token-file` to keep the token out of process memory entirely. Also supplies `terva attach --token`. |
| `--web-token-require-file` | Hardening opt-in (off by default): accept the token only from `--web-token-file`, and refuse `--web-token` and `TERVA_WEB_TOKEN` as a startup error. For a host that has committed to the file route and wants to prevent a silent regression to a leaky source. |
| `--web-auth-header <name>` | Trust a forward-auth header (e.g. `X-Forwarded-User`) as the authenticated user, for running behind an authenticating reverse proxy. |
| `--web-trusted-proxy <ip\|cidr>` | IPs/CIDRs, besides loopback, allowed to assert that forward-auth header (comma-separated, repeatable). Without it a spoofed header from anywhere else is ignored. |
| `--web-insecure-cidr <ip\|cidr>` | Grant no-auth access to specific IPs/CIDRs besides loopback, a tailnet range for example. The scoped, safer form of `--web-insecure`. |
| `--web-insecure` | Allow binding a non-loopback address with no auth mode at all. Dangerous: anyone who can reach the port drives your agent. |
| `--web-stage` | Mount **Stage**, the immersive chat/play surface, at `/stage/` (off by default), alongside the control panel at `/`. A distinct web app opted into per deployment, gated by the same auth as the panel, and not itself an auth flag. The `web_stage` config knob (or the "Stage surface" Settings toggle) is the persistent twin. See [web.md](web.md#stage-the-immersive-chatplay-surface). |

`--allow-restart` (below) is not web-specific, but web mode refuses to enable it
on an unauthenticated non-loopback listener.

`terva serve` takes every flag above with the same meaning, plus its own
(`--containment`, `--containment-template`, `--tenant-idle-timeout`,
`--tenant-root`, `--tenant-run-dir`). Those are listed in
[serve.md](serve.md#flags).

## Tools

- `read`: read text files, or inline images (PNG, JPEG, GIF, WebP).
- `write`: create or overwrite files, making parent directories as needed.
  Pass `mode` (octal, e.g. `0755`) to set the permission bits in the same
  step (for an executable script) instead of a follow-up `chmod`; omit it
  to keep the secure default (new files honor the umask, existing files keep
  their mode).
- `edit`: one or more exact-match replacements in an existing file, with
  an optional `replaceAll` per edit and a whitespace-tolerant fallback
  when an exact match fails (see
  [context-construction.md](context-construction.md)).
- `bash`: run a shell command in the session cwd, with merged stdout/stderr and a timeout.
- `grep`: search file contents for an RE2 regular expression. Returns `path:line:text` in deterministic order, honors `.gitignore` (and always skips `.git`), skips binary files, and pages via `offset`/`max_results`. Read-only. Prefer it over `bash grep`/`rg`.
- `glob`: list files whose path matches a glob pattern (`**` recurses, e.g. `**/*.go`). Returns paths relative to cwd in lexical order, honors `.gitignore`, and pages via `offset`/`max_results`. Read-only. Prefer it over `bash find`/`ls`.
- `ask_user_question`: ask the user a structured clarifying question (with optional multiple-choice options and/or a free-text answer) and wait for the reply, instead of guessing when requirements are ambiguous. Permitted in every approval mode, plan included, because asking has no side effect. Interactive (TUI) only: in print/json/rpc/ACP modes and swarm subagents there is no question channel (ACP has no native question primitive, only tool-permission requests), so it returns a "no channel, proceed on your best judgment" result rather than blocking.
- `terva_status`: report the agent's own runtime state: model, provider, the running binary's version/commit/build timestamp, the loaded extensions and their versions, working directory, session id and transcript file, reasoning effort, and how full the context window is. Takes no arguments. The extension line matters for a long-lived project agent: beyond files and shell its whole tool surface comes from extensions, so a review or plan it writes should name the versions it ran against. That is what makes a carried-forward finding checkable later instead of merely plausible.
- `task_create` / `task_update` / `task_list` / `task_archive`: the built-in task board: plan multi-step work as checkable tasks (one active at a time, evidence to close, archives per phase). The current board rides each turn as a context card, persists per session, and `task_list format:"markdown"` exports a checkbox worklog. Ships exactly when the coding tools above do.
- `session_inspect`: a bounded, filterable view over a session transcript: this one, another session in this project (by id, as `terva_status` prints), or a swarm sub-agent's (by the id `swarm_spawn` and the auto-swarm recap print). Filter by event kind, tool, or failures; page with `cursor`/`limit`; `expand` returns one event's full text in pages. Secrets are redacted and both the input scan and the output are size-capped. A sub-agent streams its transcript as it works, so a running one can be inspected mid-task; in the brief window before it has written anything, the result says so rather than pretending the filters missed.
- `activate_tools`: present when `lazy_tools` is enabled, which is the default. It activates a hidden capability group; by default the model is automatically continued with the tools live when it finishes the activating reply (activation continuation), otherwise they join the next turn. Visibility only; every revealed tool keeps its normal permission gate. See [standard-tools.md](standard-tools.md#lazy-tool-visibility-lazy_tools).
- `skill`: load a skill's full instructions on demand. Registered unless `--no-skill` (or `--no-tools`); the system prompt carries only the skill manifest until the model asks for one. See [skills.md](skills.md).

The rest of the model-visible surface is **conditional**, and the host injects
each one only when a session opts in. [standard-tools.md](standard-tools.md)
carries the full classification:

- `swarm_spawn`: fire-and-forget parallel sub-agents, in coding sessions with auto-swarm on. A `tier` picks a cheaper model, never a stronger one than the host. A `reasoning` sets the thinking effort, which is separate from the model, so it pairs with a `tier`, with a pinned `model`, or with neither. An optional `targets` list starts one sub-agent for each target from one task template that holds `{target}`. An optional `deliverable_schema` demands a schema-validated structured report from the sub-agent (delivered via a `deliver_result` tool, or a fenced JSON block for workers that can't carry tools). See [tui.md](tui.md) and [standard-tools.md](standard-tools.md#host-injected-skins-conditional).
- `actor_spawn`: the `--play` director voices a declared cast member and waits for its line. Needs `--play` plus a `--cast` (or a trusted project's `.terva/cast.json`). See [personas.md](personas.md#cast-and-actor-dispatch).
- `raati_convene`: convene a deliberation panel on a decisive question, from inside a turn. Opt-in via the `raati.convene_tool` config key; base workspace sessions only. Every call passes the approval gate, because a convening spends real sub-agent turns. See [raati.md](raati.md).
- `generate_image`: turn a prompt into an image, returned inline and optionally written into the workspace through the sandbox. Present only when an `image` config block resolves a backend. See [image-generation.md](image-generation.md).
- `code_execution`: run a short JavaScript program that calls `read`/`grep`/`glob` as functions and returns only what it `print`s, giving multi-step read-only lookups for one tool result's context cost. Present only in binaries built with `-tags terva_scripting` (release builds are). Read-only; every host call a script makes passes the normal permission gate. See [scripting.md](scripting.md).
- `code_execution_mutating`: the same engine with `write`/`edit` added, for a task that makes many small changes derived from what the program reads. A separate tool rather than a flag, so it classifies as mutating: it prompts like any other write and never appears in `plan` mode. No `bash`. Before running, it reports the calls the script will make, and refuses a script it cannot account for. Same build tag. See [scripting.md](scripting.md).
- `worktree_list` / `worktree_create` / `worktree_claim` / `worktree_release` / `worktree_remove`: managed git worktrees with an available/claimed reuse model: create one per task, hand idle ones between agents, remove with dirty/unmerged safety rails. Present only when the session cwd is (or has an immediate child that is) a git repository. `worktree_list` is read-only; the rest mutate git state. See [standard-tools.md](standard-tools.md#current-standard-bundle).
- `ticket_list` / `ticket_search` / `ticket_get` / `ticket_ready` / `ticket_check`: read the repository's `.tickets/` work ledger (the [git-ticket](https://github.com/terva-sh/git-ticket) store `terva ticket` operates on) as structured JSON: filtered listings, full-text search, one ticket in full with its revision and the statuses it may move to next, the claimable set, and the store's check verdict. Present only when a store governs the session cwd; listings page (default 50, cap 200). All five are read-only and survive plan mode. `ticket_get` also resolves the store half of any `ticket:<store>/<id>` reference it returns: a store the `ticket_stores` registry names comes back with its path in `store_path`, and one it does not name comes back with a `store_note` that names the missing store and lists the stores the session does have. The lookup stops at the name. No read tool opens the other store, and `ticket_store` remains the only way to change which store the tools work against. See [standard-tools.md](standard-tools.md#current-standard-bundle).
- `ticket_create` / `ticket_update` / `ticket_transition` / `ticket_claim` / `ticket_comment` / `ticket_fix`: mutate that same ledger: file a draft, change fields atomically, move status, claim or release work, append a comment or note, and repair the store. Workspace-mutation class: pruned in plan mode, refused by a headless non-yolo gate. `ticket_fix` is in this half despite the name it shares with `ticket_check`: it moves and rewrites files, and `dry_run: true` is how you read the repairs before it makes them. Every mutation except create and fix requires `if_revision` from `ticket_get`, and a stale value refuses with the current revision named. Writes record terva's own actor identity (`agent:terva/<persona>`); nothing publishes, and changes land as files in the store for the user's next commit. `ticket_claim` also seeds the session task list, one task per acceptance criterion that is not checked yet, each carrying the ticket id and criterion index it came from; pass `seed_tasks: false` to claim without touching the list. Closing one of those tasks with evidence checks its criterion, and a move to `done`, `archived`, or `blocked` appends that ticket's share of the session worklog as a note. See [standard-tools.md](standard-tools.md#current-standard-bundle).
- `ticket_store`: select which store the other `ticket_*` tools work against. Present only where the user config key `ticket_stores` names at least one store that opens, so a user who configured none pays no schema cost. That key maps a short name to a path, it lives on the user layer alone, and a project's `.terva/config.json` cannot name a path at all. A store name is lower case and matches `[a-z0-9-]+`, because the same name is the `<store>` half of a `ticket:<store>/<id>` reference (see `.tickets/CONVENTIONS.md`); `git ticket refs` compares the identifier exactly, so a name in mixed case would split a qualified ref into two that no lookup joins. The same registry backs the qualified-ref lookup described above, and a session reads it whether or not this tool registers: a session that configured no store is precisely the one that needs to say which store a ref names and it does not have. Call the tool with no argument to read the configured stores and the active one, give `store` as a configured name to switch, and give `store` as `workspace` to return to the store of this repository. The selection holds for the rest of the session, every other ticket tool follows it, and the ticket context card names a store once the session moves off the workspace one. A path may name the directory that holds `.tickets` or the `.tickets` directory itself. Nothing here creates a store: run `git ticket init` in the directory you want one in. Read-only class, like `activate_tools`, because it changes which store the tools reach and grants no authority of its own; each write to the selected store still faces its own gate. `/status` lists the configured stores and any entry it refused. See [permissions.md](permissions.md#ticket-stores-outside-the-workspace).
- `ticket_init`: create the `.tickets/` store and write git-ticket's agent workflow block to `AGENTS.md`, the same work as `terva ticket init --instructions`. Present only on the *inverse* of the gate above, where no store governs the session cwd, so no session ever carries this tool and the store-conditional ones together. Workspace-mutation class, and pruned in plan mode: it writes `.tickets/`, `.gitattributes`, and `AGENTS.md` into the repository. On success it asks the host to re-resolve the tool set, so the others arrive on the model's next step instead of the next session; hosts that can do that are the TUI/web daemon, rpc, and ACP, and the result says which case this session is. A new store records a first actor, and git-ticket signs any later flag-less write with it, so the tool asks the user who that should be (suggesting a `human:` id built from `git config user.name`) and remembers the answer in the user config key `ticket_actor` for the next repository on the machine. `terva ticket init` shares that resolution, so an answer given to either one serves both. `--no-ticket` and `tickets: false` drop it with the rest. See [standard-tools.md](standard-tools.md#current-standard-bundle).
- `chat_send_image` / `chat_send_file`: send an image or file into the paired chat, while a chat bridge is connected and bound to this session, and only for the capabilities the connector advertises. See [connectors.md](connectors.md).
- `talkoot_send` / `talkoot_handoff` / `talkoot_roster` / `talkoot_note_write` / `talkoot_note_read` / `talkoot_propose`: the team tools of a native Talkoot member, present only in a session that holds a seat in a talkoot. `talkoot_send` sends a message, a note, or an answer to other members. A question for a person goes through `ask_user_question` instead, and it reaches the talkoot's inbox. `talkoot_handoff` passes work and refuses a call with no reference, because the work travels as a ticket, a branch, a commit, a path, or a note and not as a summary. `talkoot_roster` lists each member with its title, role, driver, and status. `talkoot_note_write` writes a note for the team into the talkoot's notes directory under `$TERVA_HOME`, and returns the `note:` reference to cite. `talkoot_note_read` reads a note by that reference, or lists every note. `talkoot_propose` proposes a change to the roster, which waits in the talkoot's inbox until a person approves or declines it; the tool never changes the roster itself. The session's seat names the sender and the note's author, so a member cannot speak or write as another. A Claude Code or `terva:portable` member reaches `talkoot_send`, `talkoot_handoff`, `talkoot_roster`, `talkoot_propose`, and `ask_user_question` through the Talkoot MCP bridge, `terva mcp-talkoot-bridge`, which its worker runs. The worker's socket names the member there. Its question opens a card in the talkoot's inbox, as a native member's does, and a Claude Code member's own `AskUserQuestion` is turned off. The router refuses a `path:` reference that is absolute or leaves the home checkout, and a `note:` reference to a note that does not exist. Plan mode keeps all six. A member in plan posture only plans, and its plan reaches the team as an envelope. The user's rules still apply to `talkoot_send` and `talkoot_handoff`, and the router's guards bound what each send spends. The Talkoot proposal holds the design.
- `talkoot_wake`: set one later turn for the member that calls it, with a delay in minutes and a reason of one line. Present in a native member's session only on a daemon whose user configuration sets `talkoot_wakes`. See [talkoot.md](talkoot.md#let-a-member-check-back-later). A worker member has it through the Talkoot MCP bridge, and the daemon refuses its call while that key is off. See [talkoot.md](talkoot.md#a-wake-of-a-worker-member). The session of a routine's run has it too, while the routine's card allows a follow-up. There it sets one more run of the routine, and no turn. See [talkoot.md](talkoot.md#a-follow-up).
- `talkoot_routine`: ask the person for a routine, which is work on a schedule with no person present: a kind, a schedule, and a prompt or a command. The tool only files the request as a card in the talkoot's inbox, and a person's approval stores the routine. An approved task or brief then runs at each of its times in a session of its own, and ends in a report to the member that asked. A watcher does not run in this version. Present only in a native member's session, on a daemon whose user configuration sets `talkoot_routines`. See [talkoot.md](talkoot.md#approve-work-on-a-schedule).
- `watch`: set a watcher of this session, which runs a shell command on a schedule with no model and starts a turn here when the output changes. Present only while the user configuration sets `session_watchers`, in a session that holds no talkoot seat. Each call asks for approval in every mode except `yolo`, and no session grant, saved rule, or approval classifier answers it. A plain terminal with no daemon refuses it. See [watchers.md](watchers.md).
- `watchers`: list this session's watchers, or cancel one. Read-only class, so it runs unasked and plan mode keeps it. See [watchers.md](watchers.md#see-and-cancel-the-watchers).
- `talkoot_teams`: list every talkoot on the daemon, with the members of each one it runs. Present only in the Talkoot team manager session, which `talkoot.manager` opens. That session also holds a `talkoot_roster` and a `talkoot_propose` that each name the talkoot. The manager may propose to remove a member, and a person still decides each proposal. It also holds `talkoot_templates`, which lists the team templates or returns one, and `talkoot_draft`, which saves a new team as a draft. A draft writes no roster, and only the person's Create in the builder makes the team. See [talkoot.md](talkoot.md).
- `terva_restart`: re-exec the running binary in place, so a session picks up a newly installed build without being torn down. Present only when self-restart is on (`--allow-restart`), in the TUI as well as web; web mode additionally refuses to enable it on an unauthenticated non-loopback listener. Deliberately left unclassified in the permission table so it prompts in every *gating* mode (`ask`, `auto-edit`, `workspace`). **`--approval yolo` bypasses the gate for every tool, this one included**, so running yolo with `--allow-restart` means the agent can re-exec the daemon without asking.

When the sandbox is on (see `/jail` in [tui.md](tui.md)), the file, command, and search tools (`read`, `write`, `edit`, `bash`, `grep`, `glob`) refuse paths outside the session cwd. `grep`/`glob` also skip symlinks so a walk can't follow a link out of the tree. `terva_status` touches no paths.

### terva_status

`terva_status` lets the model introspect its own session. None of this is otherwise visible to it: the system prompt carries only the date and cwd, and context usage is computed by the harness after each turn and never surfaced. With the tool, the model can check how full its context is, and decide to summarize or wrap up, or report which model and provider it's actually running as.

A call returns the provider, model, auth method, working directory, session identity, reasoning effort, the context window and how much of it the last turn used (as a percentage), and the cumulative session token/cost totals. Context usage reflects the **most recent completed turn**, so it approximates the current size rather than giving an exact mid-turn count.

Under the totals, the report says how much of the spend went to sub-agents, and how much sub-agents that are still at work have spent so far. When the session spent on more than one route, it also adds one line for each role and route under `spend by role and route:`. A route is a provider, a model, and a thinking effort. The roles are:

| Role | What it covers |
|---|---|
| `host` | The session's own turns. A session that changed model has one line for each model. |
| `sub-agent` | The sub-agents the session started. The line counts them. |
| `internal` | A call terva made for the session outside its turns, such as a compaction or a generated title. |
| `advisor` | A call to an advisor model. |

Each line gives the price and the tokens, the count of requests or of sub-agents, and the largest single prompt on that route. The effort is part of the route, so a call on the session's own model at another effort has its own line. A line with no effort is a request that chose none, which runs at the model's default. The `sub-agent` lines sum to the delegated total, and all the lines sum to the session total. A session that spent on one route prints no such line, because the totals already say it. A session that resumes from a record written before this report existed has no route for its earlier spend. That spend shows on one line that says `no route recorded`, and it still counts toward the session total. A line that says `an unknown route` is another case: a caller booked that spend under a role and named no model. An embedding host that calls `RecordDelegatedUsage` gets such a line, and so does a sub-agent on a backend that reports no model. An unknown route counts as a route of its own.

The structured `Details` carry the same rows under `spend_by_route`. Each row has a `role`, a `provider`, a `model`, an `effort`, a `count`, a `usage`, and `max_prompt_tokens`. The rows are there for a session on one route too.

The `Details` also carry `delegated_in_flight`, the spend of sub-agents that no recap has booked yet, and `sub_agents_at_work`, the count of sub-agents whose task runs now. A sub-agent that has reported no usage yet is at work with nothing in flight, so a program that waits for a session to settle reads both. `swarm_default_tier` is the tier that a spawn with no tier resolves, and it is empty when no default applies. `swarm_step_up` is true while a sub-agent that fails steps to the next rung of its ladder (see [models](models.md)). `advisor` is the route of the session's advisor model, with empty fields when the session has none, and `advisor_errors` counts the advisor calls of the conversation that returned an error. The control-plane verb `status.get` returns the same text and the same `Details` with no model call (see [controllers](controllers.md)).

It also reports the running binary's build identity: semantic version, commit hash, and build timestamp (the same triple `terva --version` prints, but read from the process actually serving the session rather than from whichever binary a shell would resolve). The text line abbreviates the commit; the structured `Details` (`version`, `commit`, `build_date`) carries the full hash. This is what to ask for in a bug report, when checking extension/documentation compatibility, or to confirm a `terva_restart` loaded the build you expected. A dev build with no VCS stamp omits the commit/date; an SDK embedder that never recorded a build omits the line entirely.

The session identity is the transcript file the conversation persists to: the id is the file basename `--resume` accepts, plus the absolute path. This is the ground truth for debugging headless runs (bot daemons, print/json) where nothing else surfaces it. Ask the agent for its session id and you can `terva --resume <id>` from that cwd or read the `.jsonl` directly. Conversations that don't persist (`--no-session`, bot-mode group chats) say so explicitly rather than inventing an id.

If a turn fails (the provider errors, a stream drops), the failure is recorded in an error sidecar next to the transcript, `<session-id>.errors.jsonl`, one JSON line per error with a timestamp and the provider/model in play. The transcript itself stays clean (its record vocabulary is a contract for replay/resume/compaction); the sidecar is where a red-X-with-no-detail becomes recoverable after the fact. It is created only if an error actually occurs, so a clean session leaves none.

The model is nudged toward the tool by a one-line hint in the default system prompt; the hint (and the tool) are omitted when `--no-tools`, or a `--tools` allowlist that excludes `terva_status`, is in effect.

## Modes

- **Interactive** (default): chat TUI with streaming output, spinner, cost meter, slash commands.
- **Print**: `terva -p "prompt"` runs the agent to completion and writes only the final assistant text to stdout.
- **JSON**: `terva --json "prompt"` emits one JSON object per agent event to stdout, newline-delimited. The schema is documented in [docs/rpc.md](rpc.md).
- **RPC**: `terva rpc` runs as a long-lived child process; commands in on stdin, events and responses out on stdout, both as NDJSON. Designed for embedding terva in third-party apps written in any language. See [docs/rpc.md](rpc.md) for the wire schema and `examples/rpc/{python,node,shell,go}` for working clients.
- **ACP**: `terva acp` (or `--acp`) speaks the Agent Client Protocol: editor↔agent JSON-RPC 2.0 over stdio, for Zed and other ACP clients. An opt-in build (`-tags terva_acp`); a binary built without the tag routes here and exits saying so. The model menu offers each model of a provider you are logged in to, and its values are `provider/id`, so two providers that list one model ID stay two choices. See [Naming a model in a setting](models.md#naming-a-model-in-a-setting).
- **Web**: `terva web` (or `--web`) serves the browser control panel, a local HTTP server speaking ctrlproto over a WebSocket to a self-hosted workspace (chat, sessions, models, raati board), plus, behind `--web-stage`, the opt-in **Stage** immersive chat/play surface at `/stage/`. Loopback and no-auth by default; see the web-mode flags above and [web.md](web.md). Also an opt-in build (`-tags terva_web`).
- **Serve**: `terva serve` (or `--serve`) runs the multi-tenant supervisor: one `terva web` daemon per signed-in person, each with its own `TERVA_HOME`, behind single sign-on or a forward-auth proxy. The supervisor runs no agent itself. It refuses to start without an identity source, serves one tenant unless `--containment systemd` is set, and never deletes an environment. Same build tag as web. See [serve.md](serve.md).
- **Attach**: `terva attach [url]` runs the interactive TUI as a **client** of a running `terva web` daemon instead of hosting the workspace in-process, with the same sessions and live stream as the browser panel, reattachable, resyncing from the daemon's snapshot on reconnect. With no URL it finds the daemon serving this `$TERVA_HOME` (published to `$TERVA_HOME/listen.json` by `terva web`), falling back to `ws://127.0.0.1:8730/ws`; a `unix:/path/to.sock` or a remote URL also work, and `--token` matches the daemon's `--web-token`. This is variant 3 in [Ways to run terva](#ways-to-run-terva). See [tui.md](tui.md#attaching-to-a-running-daemon-terva-attach).
- **Replay**: `terva replay <file>` (or `--replay <file>`) plays a recorded transcript back through the TUI as a deterministic scene. It backs the TUI with a read-only replay carrier instead of a live workspace, so it needs no credential and refuses prompts. A permission prompt or a question the session recorded plays back as it happened, held for as long as the person took (capped); then the cursor walks to the option they chose, a note they wrote is typed, and Enter answers, so a viewer sees the choice being made. `--speed 0.5` slows the whole scene to half pace, and the status bar shows the multiplier.
- **Raati**: `terva raati "question"` convenes a three-unit deliberation panel (YATA-1 truth / KUSANAGI-2 decisiveness / MAGATAMA-3 benevolence) over the swarm engine: a blind round, a cross-examination round, then a tallied verdict with the minority report; a 2–1 split is information, not failure. Flags: `--class advisory|gate|veto` (gate = unanimity, fails closed), `--veto-holder UNIT` (which seat may block under `--class veto`; defaults to MAGATAMA-3), `--evidence PATH` (repeatable), `--round-timeout DUR` (a late unit abstains), `--single-round` (blind ballots are final), and `--level 0|1|2` for the rigor ladder: 0 *kaiku* seats every unit on the invocation's provider/model (cheapest; correlated judgment, so pair with `--provider ollama --model <tag>` for a free local panel), 1 *kuoro* seats the provider's weak/medium/strong tier ladder (needs a full ladder: `terva models tiers`), 2 *käräjät* seats three providers from the user config's `raati.level2` (real error decorrelation, gate-grade). How the level's model pool maps onto seats is `--seat-order` (or user config `raati.seat_order`): `convene` (default) shuffles once per convening, `fixed` uses pool order (remappable via `raati.seat_map`, an index permutation), and `turn` reshuffles per voting round, so the seat persists while the weights behind it rotate, at the cost of respawning every seat cold for the final round (no cross-round cache reuse, evidence re-read per seat) in exchange for the least fixed model-to-prior bias. Agents can convene a panel themselves via the opt-in `raati_convene` tool (user config `raati.convene_tool`; every call passes the approval gate, and the run renders live on the web board). `--profile NAME` convenes under a named bundle: built-ins `triage`, `counsel`, `code-review`, `ethics`, overridden or extended via the user config's `raati.profiles`; the profile fills whatever flags you leave unsaid (explicit flags win). The full record persists under `$TERVA_HOME/raati/`; see `docs/raati.md` for the full guide.

Orthogonal to the output modes above are the **experience meta-modes** (`--chat`, `--play`) that reframe the harness away from coding (identity, tools, and TUI chrome) so a persona or [character card](personas.md#character-cards) can front a conversation or a roleplay. Any output mode can pair with either. See [personas.md](personas.md#chat-and-play-modes).

## Subcommands

Everything terva does besides run a session is a subcommand. Each has its
own detailed screen, at `terva <command> --help`.

| Command | What it does |
|---|---|
| `terva ext ...` | Install, list, update, and remove extensions (`--ext PATH` loads one for a single run). See [extensions.md](extensions.md). |
| `terva models ...` | Scaffold and edit custom model definitions in `$TERVA_HOME/models.json`; `terva models tiers` shows each provider's weak/medium/strong ladder plus its `cheap` cost tier. See [models.md](models.md) and [providers.md](providers.md). |
| `terva locale ...` | Manage UI languages and translations (or set `TERVA_LANG=<tag>` to run in one). See [localization.md](localization.md). |
| `terva persona ...` | Manage personas, the agent identities `--persona` selects. See [personas.md](personas.md). |
| `terva lore ...` | Manage lore entries, the keyed-context store that fires on keywords in the conversation. Unaffected by `--no-lore`, which only disables injection for a run. See [debugging-prompts.md](debugging-prompts.md). |
| `terva skills` | List every SKILL.md this workspace resolves: name, tier, file, and any name it shadows. Non-interactive and read-only, so it works in a pipe or a script. Resolves against the same trust verdict a session here would, and says so when an untrusted workspace is holding its project skills back. See [skills.md](skills.md). |
| `terva card ...` | Inspect character cards (`.json`/`.png`) before running one with `--card`. See [personas.md](personas.md#character-cards). |
| `terva bot ...` | Run a chat-bridge bot (Telegram, Discord, and other connectors); `terva bot run` daemonizes an agent onto a chat platform. See [connectors.md](connectors.md). |
| `terva raati "question"` | Convene the three-unit deliberation panel; prints the verdict and the dissent. Flags under Modes above; full guide in [raati.md](raati.md). |
| `terva workflow run <script.js>` | Run a workflow: a JavaScript script that orchestrates sub-agents deterministically, with a per-run journal so `--resume` replays completed agents instead of re-spending. Result JSON to stdout, narration to stderr. Needs a `terva_workflows` build (releases are). Full guide in [workflows.md](workflows.md). |
| `terva ticket ...` | Operate the repository's `.tickets/` work ledger. This embeds [git-ticket](https://github.com/terva-sh/git-ticket)'s whole command surface, so `terva ticket list` runs the same code as `git ticket list` **at the version terva pins** (`go.mod`, currently v0.24.0), and the exit statuses are git-ticket's own. A separately installed `git-ticket` on your `PATH` can be a different version, and then the two surfaces differ. One verb is terva's own and not git-ticket's: `terva ticket groom` reads the draft pool and reports which drafts are worth a person's attention, with reasons, and what is not ready with why. It is one weak-tier model call (the `swarm_tiers` ladder, falling back to the host model with a warning that names the cost), it never changes a status, and by default it writes nothing at all, which is what makes it safe to run from a systemd timer. `--note` records the report as a note on each candidate and on nothing else. A store with no drafts is answered before any model is resolved, so it needs no credential. The design is tier 5 of the `ticket-agent-workflow` proposal, which the development tree carries under `docs/proposals/`. `terva ticket init` starts a store in the current repository; add `--instructions` to also write the agent workflow block into `AGENTS.md`. A new store records a first actor, and git-ticket signs every later flag-less write with it, so `init` resolves one the same way the `ticket_init` tool does: an explicit `--actor` wins, then the answer you gave for an earlier store (user config key `ticket_actor`), then a question when stdin is a terminal. When you did not type `--actor`, the command names the actor it recorded. A run with no terminal and nothing remembered creates the store, never blocks on the question, and warns that the roster is empty. The store resolves from the current directory, with git-ticket's `--store PATH` for unusual layouts. Unaffected by `--no-ticket` and by `tickets: false`, which drop the model's tools and never the ledger. `terva ticket ui` opens the ledger as a full-screen terminal browser rather than printing: it needs a terminal on stdin and stdout, and refuses with `the TUI needs a terminal on stdin and stdout` when piped. The interactive TUI reaches the same UI with `/ticket` (see [tui.md](tui.md)). Both refuse a store whose `actors:` roster is empty, naming the lines to add, because git-ticket rejects every write to such a store. Since git-ticket v0.19.0 the repair is a command rather than an editor: `git ticket actor add ID --name NAME` appends a roster entry, and `--default` also makes it the actor a write with no `--actor` records. `terva ticket help` lists every command. |
| `terva web` | Serve the browser control panel (see Modes and [web.md](web.md)). |
| `terva serve` | Run the multi-tenant supervisor: one terva per person on one host. Needs `web_oidc` or `--web-auth-header`. See [serve.md](serve.md). |
| `terva attach [url]` | Attach the interactive TUI to a running `terva web` daemon as a client (no url = the daemon serving this `$TERVA_HOME`, else `ws://127.0.0.1:8730/ws`; a `unix:` socket or remote URL also work). See Modes, [tui.md](tui.md#attaching-to-a-running-daemon-terva-attach), and [web.md](web.md). |
| `terva trust` / `terva untrust` | Manage which directories may load project-local extensions, skills, hooks, MCP servers, and context files. `--trust` does it for one run without persisting. See `docs/plans/workspace-trust.md`. |
| `terva unjail` / `terva jail` | Record which directories run without the filesystem sandbox, so tools there may read and write outside the working directory. `--parent` covers descendants; `--list` shows the list. `--no-jail` does it for one run without persisting. Not the same as trust; see [permissions.md](permissions.md#unjailing-a-directory-for-good). |
| `terva member` | Join a fleet: dial a hub and serve this machine's workspace to it, so one browser reads many daemons (`--hub`, `--origin`, `--fleet-token-file`). Needs no build tag. See [fleet.md](fleet.md). |
| `terva doctor` | Print a read-only report of this process's effective privilege and deployment posture (uid, no-new-privs, sudo), and of terva state on disk: the size of each area under `$TERVA_HOME`, each sub-agent log and session transcript over 64 MiB, and leftover spill files. It deletes nothing, and each state line names what frees it. |
| `terva session locks` / `lock` / `unlock` | List this directory's sessions and which terva holds each, claim one so no terva opens it, or drop a claim. See [One writer per session](#one-writer-per-session). |
| `terva session inspect ID\|PATH` | Print what the `session_inspect` tool prints for the same arguments. See [Reading a session from the command line](#reading-a-session-from-the-command-line). |
| `terva session export ID\|PATH DEST` | Copy a session, or a sub-agent's state directory, into `DEST`. Regular files only, with a manifest. Off until `session_export_enabled` is set in user configuration. See [Reading a session from the command line](#reading-a-session-from-the-command-line). |
| `terva ctl VERB [PARAMS_JSON]` | Send one control-plane (ctrlproto) verb to a running terva and print the reply, over the same wire the TUI, `terva attach`, and the web client speak, for the verbs no surface has a button for yet. `--list` names every verb this build serves; `--select a,b.c` prints only those dotted paths; paths crossing the same array come back as **rows**, one object per element, so a field missing from some elements is a key that row lacks rather than a silently shorter array; `--shape` prints the reply's structure and byte sizes and **never its values**, which is the right first look at any list verb whose reply you have not seen. `--sess ID` addresses a session (`#workspace` for the workspace itself). A debugging and automation tool: it sends whatever verb you name, including destructive ones. |
| `terva project ...` | Project-scoped agents: data and extensions pinned to a directory (login and trust stay global). See [extensions.md](extensions.md#project-scoped-agents). |
| `terva secret ...` | Secret management: `init` generates an age key and encrypts `auth.json` plus the secrets in `config.json`; `status` reports encrypted-vs-plaintext without printing a value; `migrate` encrypts what a key already covers; `encrypt` seals one value read on stdin; `rotate` moves everything onto a fresh key; `list` names the stored scopes and key names; `grant`/`revoke` manage who may reach a scope; `forget` drops terva's record of a component; `web-token init\|rotate\|path` issues the bearer token for `terva web`. See [secrets.md](secrets.md). |
| `terva migrate` | Migrate a legacy install's data into the terva data directory. |
| `terva update` | Download and install the latest release. |

### Moving a ticket between stores

A ticket filed in one repository sometimes belongs in another. `terva ticket`
carries git-ticket's whole interchange surface, so the move is two commands and
no terva-specific tooling. Export in the sending repository, then import in the
receiving one:

```
terva ticket export TKT-... --out /tmp/move
terva ticket import /tmp/move --adopt
```

There are three ways to land it, and they differ in how much of the ticket
survives. Measured against v0.18.1 on one ticket that was `ready`, with two
acceptance criteria of which the first was ticked, and one note:

| | Identifier | Status | Criteria | Notes |
|---|---|---|---|---|
| `import --adopt` | a new one | `draft` | all boxes cleared | folded into one note that names the origin |
| `import --adopt --same-owner` | a new one | `draft` | ticks carried | folded into one note that names the origin |
| `git am` of the patch, then `terva ticket init` | **the original** | `ready` kept | ticks kept | kept as they were |

Pick by whether the identifier matters. `git am` is the high-fidelity move: the
patch lands the ticket file as it stood, the identifier does not change, and
every note, commit message and handoff that already names that ticket keeps
pointing at it. It works only when both stores use the same series, because a
store refuses an identifier from a series it does not declare. `terva ticket
init` in the receiving repository then adopts the file that arrived.

Use `--same-owner` when the identifier may change and the evidence is your own:
it carries the acceptance-criteria ticks, which a plain `--adopt` clears. Use a
plain `--adopt` for a ticket that came from somebody else, where their ticks are
their claim and not yours.

`--same-owner` does not carry the status. Only `done` and `archived` may arrive
directly, so a `ready` ticket lands as a `draft` in the receiving store and the
import says so as it runs.

Nothing here writes the sending store. `import` runs in the receiving
repository, and closing the origin is a separate act in a separate repository,
which is where two agents working at once would collide. The import prints the
two commands to run there, and a person runs them.

There is no `ticket_move` tool, and that is deliberate. The commands above
already work from any session that has a shell, while a tool would cost schema
in every session that has a store, to serve an operation most sessions never
reach for. See `TKT-01M2HVM03` for the full reasoning.

The interchange library is still not atomic. `ApplyImport` files tickets one at
a time, and a failure part-way leaves the ones already filed in the store. Since
git-ticket v0.19.0 it returns the partial result alongside the error, so a
caller can name exactly which tickets landed and what they were called in the
sending store. That closes the second objection this section used to raise: a
tool built on it could now tell a user what to clean up. The schema cost is the
reason that stands.

## Embedding

Two ways to drive terva from another program:

- **Go in-process**: import `terva.sh/terva/packages/agent/sdk`. One `Runtime` per project; `Prompt(ctx, text, images)` returns a channel of `Event`. Small example in `examples/sdk/`. Your `config.json` permission rules apply: a `deny` holds, and a call needing approval is refused unless the embedding supplies a `Confirmer` (`Config.Yolo` opts out). Extensions, MCP, hooks, and the audit log are not wired; the package doc says what the embedder owns.
- **Any language, out-of-process**: spawn `terva rpc` as a subprocess and exchange newline-delimited JSON over its stdin/stdout. Wire format and event schema in [docs/rpc.md](rpc.md). Reference clients live under `examples/rpc/`.

Both interfaces share the same event schema, so transcripts captured by one can be replayed through the other.
## Data directory

All data lives under `$TERVA_HOME`:

```
$TERVA_HOME/
├── config.json         # last-used provider/model/theme, saved automatically
├── auth.json           # api keys and oauth tokens (mode 0600; encrypted when a key exists)
├── secrets.json        # scoped secrets terva owns — bot tokens, grants (encrypted when a key exists)
├── secrets.key         # at-rest encryption key (age identity, mode 0600; auto-created on a new install)
├── secrets.keyring     # retired keys: they OPEN files not yet rewritten, never seal (mode 0600)
├── web-token           # bearer token for `terva web` (mode 0600; `terva secret web-token init`)
├── sessions/           # jsonl transcripts, one dir per cwd
├── models-cache.json   # live /v1/models discovery cache (6h ttl)
├── SYSTEM.md           # optional: replaces the default system prompt
├── skills/             # optional: user SKILL.md files
├── themes/             # optional: user theme JSON files
├── personas/           # optional: user personas (terva persona)
├── cards/              # optional: character-card library (Stage; cards.import)
├── backgrounds/        # optional: scene backdrops (Stage; backgrounds.import)
├── lore/               # optional: user lore entries (terva lore)
├── locales/            # optional: user translations (terva locale)
├── extensions/         # installed extensions, one dir per extension
├── ext-data/           # per-extension private data, one dir per extension name
├── tasks/              # the built-in task board, per session
├── raati/              # deliberation records, one per convening
├── talkoot/            # teams, one dir per team: roster, room, notes, routines
├── timers/             # the daemon's timers, one dir per directory a daemon runs in
└── logs/               # app log files
```

**`auth.json` is the exception to "all data lives under `$TERVA_HOME`."**
Credentials and trust verdicts resolve against the *global* home even when
`--project` pins everything else to a project-local one. That is what lets a
project-scoped agent inherit your login instead of re-authenticating per
directory, and it keeps the trust store out of the repo, so a project can
never trust itself. `secrets.key` follows the same rule: it lives in the
credential home, so a project-scoped run can decrypt the auth file it
inherits.

Drop a `SYSTEM.md` in `$TERVA_HOME` to replace the built-in identity and guidelines for every run. `--system-prompt` still wins per-invocation. Delete the file to revert to the default.

### One writer per session

A session is locked while a terva writes to it. A second terva that opens the
same session is refused with the holder, the reason, and the expiry, instead of
appending to a transcript another process is writing. The refusal is fatal in a
headless run, including `--continue`, because carrying on with nothing persisted
is the worst available answer to "another terva is writing this right now". The
resume picker marks a held session rather than hiding it.

The lock is released when the terva holding it stops, and you need no command
for that. A claim you make yourself has no process behind it, so it ends only
when you drop it or when it expires. Three commands manage claims, and all
three work in the current directory's sessions:

```
terva session locks                     # who holds what
terva session lock ID --reason "..."    # claim a session; --for 2h (default 12h, cap 168h)
terva session unlock ID                 # drop a claim
```

`--reason` is required and is shown to whoever is refused. A claim always
expires, so a machine that never comes back cannot hold a session for ever. A
stale claim is reported by `locks`, never quietly removed by it. Only an open
reclaims one, as a side effect of taking the lock.

### Reading a session from the command line

`terva session inspect` prints what the `session_inspect` tool prints. It runs
the tool itself, so the output has the same redaction, the same limits, and the
same refusals. It never starts the TUI, and a bad argument exits non-zero with
the usage text.

```
terva session inspect ID --stats                     # one summary of the whole session
terva session inspect ID --kinds tool_call --limit 12
terva session inspect ID --kinds message --expand -1 # the last message in full
terva session inspect ./copy/session.json            # a transcript file
```

An ID is a session of the current directory, a swarm sub-agent, or a session of
another project, and terva looks in that order. The flags are the tool's
arguments: `--stats`, `--kinds A,B`, `--tool NAME`, `--failures-only`,
`--limit N`, `--cursor N`, `--expand N`, and `--text-offset N`.

A swarm sub-agent also has an `events.jsonl` beside its transcript. For a
sub-agent, `--stats` reads that log too. It reports the task starts and ends,
how the newest task ended, the time of the last event, and the tool calls that
have no result. A newest task with no end is still running, or the sub-agent
died in it. `--kinds lifecycle` lists the task starts, the task ends, and the
stops in place. The transcript of a sub-agent that died mid-task just stops,
so only the log can show this.

The command exists for diagnosis on another host. `ssh host terva session
inspect ID` names an id and no path, so terva stays the only reader of its own
transcripts on that host.

`terva session export ID DEST` copies the evidence into `DEST/ID`. It is off
until you set `"session_export_enabled": true` in `$TERVA_HOME/config.json`,
because the copy is unredacted. A project's `.terva/config.json` cannot turn it
on, so a cloned repository cannot let an agent move raw transcripts into its
workspace. `inspect` needs no setting. For a session, export copies the
transcript and its sidecars. For a sub-agent, given by id or by the path of its
`session.json`, it copies the agent's state directory. It copies regular files only, so an inbox socket
stays behind, and so do lock files. It writes `export-manifest.json` with the
source, the host, the terva version, the time, the files it copied, and each
file it left out with the reason. It refuses a destination that already holds
that id.

### Secrets at rest, and the web bearer token

`terva secret` encrypts credentials at rest and mints the `terva web` bearer
token. Both moved to [secrets.md](secrets.md), which also carries the key-backup
warning that goes with them.

## Per-session thinking

The thinking level has two scopes, the same split models have.

The **global** level is `--thinking` (this run) or the `reasoning` setting in
the settings surface (persisted). It is the default every session starts at,
and un-overridden sessions follow it live when it changes.

A **session** can override it and keep that override:

```
/thinking max         # this session only
/thinking inherit     # drop the override, follow the global again
/thinking             # open the picker
```

The same control is in the web control panel (a button beside the model, or
`/reasoning`) and in Stage's scene header.

Four things worth knowing:

- **Switching models re-decides it.** The level is resolved per model, so moving
  a session from one model to another picks up the new model's
  `defaultReasoning` rather than carrying the old model's level across. That is
  what makes rung 2 worth setting: give each model the depth it should think at
  and switching between them stops being a two-step.
- **An override survives a change to the global.** Setting the global re-levels
  only the sessions that never chose for themselves. This mirrors models, where
  `models.set_default` leaves a switched session on the model it was switched
  to, because thinking harder in one conversation should not move every other one.
- **It persists.** The level is written to session meta, so a daemon restart
  brings the session back at the depth you set, not at the global default.
- **`off` is a rung, not an absence.** A session set to `off` is *overridden*
  and stays off; a session with no override is a different state, and only the
  second one follows the global. `inherit` is how you get back to the second,
  and it returns you to the CHAIN rather than to the global: a
  `defaultReasoning` you set for the model still outranks the global level when
  the override goes.

With no global level set either, an un-overridden session falls back to the
model's own `defaultReasoning` (see [Models](models.md)).

The full order, highest first:

1. `--thinking`, or a session override
2. `defaultReasoning` for that model **in your `models.json`**
3. the global level (`/settings` → Thinking, or `"reasoning"` in `config.json`)
4. the model's `defaultReasoning` **as shipped in terva's catalog**
5. off

Rungs 2 and 4 are the same field on opposite sides of the global level, and the
split is deliberate. A value *you* wrote is a decision about that model and
outranks a global default. A value terva ships is a fallback, because some endpoints
answer as an older model when a request carries no thinking at all, so the
catalog sets a level to stop that, and it yields the moment you choose one
yourself.
