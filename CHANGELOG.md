# Changelog

Every published version of terva, newest first.

Generated from the release history — the same commits behind the
release-page notes and the in-app changelog — so this file is not
edited by hand. Each heading links to its release page; a version
without one was tagged and installable but never given a page, and
its changes are listed here and nowhere else.

Versions before v0.104.0 predate this release flow and are not
itemised; v0.104.0 is the first curated release.

## [v0.144.3](https://github.com/terva-sh/terva/releases/tag/v0.144.3) — 2026-12-20

### Features

- doctor: report how much disk terva state uses
- models: refresh a provider's model list while terva runs
- stage: configurable output caps for the writing tools, as a default and per card
- stage: switch chats and pick who you are without leaving the scene
- swarm: sub-agent event logs stay cheap to start from

### Fixes

- core: send at most four tool_progress events a second per tool call
- deps: update klauspost/compress to v1.20.2
- provider: one output cap for an unknown model, and no stale cap after a swap

## [v0.144.2](https://github.com/terva-sh/terva/releases/tag/v0.144.2) — 2026-12-09

### Fixes

- swarm: sub-agent event logs no longer record tool progress
- tools: the bash spill file stops at 256 MiB, and the command runs on

## [v0.144.1](https://github.com/terva-sh/terva/releases/tag/v0.144.1) — 2026-12-04

### Features

- core: book every usage under a role and a route
- ctrlproto: status.get reads a session's status with no model call
- goal: goals that re-prompt a session until a check passes
- swarm: cheaper delegation to sub-agents
- talkoot: decide a grant from chat, from a verified device only
- tools: an advisor tool that lets a cheap host consult a strong model
- watch: session watchers that wake a session on a change

### Fixes

- ctrlproto-gen: the generated files keep LF on a Windows checkout
- the swarm sweep leaves the boot path, and smaller fixes

### Other

- one tool gate, tool permission metadata on the tool, and the TUI on ctrlproto

## [v0.143.0](https://github.com/terva-sh/terva/releases/tag/v0.143.0) — 2026-12-01

### Features

- cli: terva session inspect and terva session export
- read: mark text from an outside source
- swarm: change a running agent's model, also from /swarm
- talkoot: the operating system confines a watcher's command
- tools: session_inspect shows a sub-agent's lifecycle events

### Fixes

- swarm: sub-agents report, idle and book spend correctly

## [v0.142.3](https://github.com/terva-sh/terva/releases/tag/v0.142.3) — 2026-11-28

### Features

- tui: the rescue picker can retry the model that failed
- extension descriptions in the list, and the running version in settings

### Fixes

- mcp: a server that starts during shutdown no longer outlives terva
- provider: a Gemini prompt block ends the turn instead of retrying
- skills: a multi-line skill description stays on one line in the prompt
- talkoot: a team's room keeps working on Windows while something reads it
- tools: an edit to a file with CRLF line endings shows only the changed lines
- tools: read, edit, write and grep no longer hang on a named pipe
- tui: a suggested next step cannot draw terminal control sequences
- a next step or a side chat works after a tool call that never finished

## [v0.142.1](https://github.com/terva-sh/terva/releases/tag/v0.142.1) — 2026-11-19

### Breaking changes

- core: a queued message names what wrote it

### Features

- permissions: work that no person began never merges, and its review requests count
- provider: GPT-6.2, and a model catalog without the retired models
- talkoot: a member can check back later with a wake
- talkoot: reach a team from a chat connector
- talkoot: routines, work on a schedule that you approve
- tui: a share card shows where the file is, and o opens it under WSL
- tui: send a queued message now, ahead of the running turn
- workspace: a restart reports the sub-agents that it stopped

### Fixes

- extensions: a replacement process hears the session that is active
- provider: keep a model listing with one bad hint, and a tool call's final arguments
- tools: refuse a bash command past the bounds of the shell parser
- tui: keep a paste literal in a shell command, and report a clipboard failure
- windows: a write of terva's state waits for a reader of the old file

## [v0.141.7](https://github.com/terva-sh/terva/releases/tag/v0.141.7) — 2026-11-03

### Fixes

- web: take markdown-it 14.3.3 for two denial-of-service advisories
- build with Go 1.27.3 and update dependencies

### Other

- secrets: build the field format on terva.sh/seal

## [v0.141.5](https://github.com/terva-sh/terva/releases/tag/v0.141.5) — 2026-10-17

### Features

- desktop: a Talkoot window that remembers you and opens on your teams
- talkoot: a team manager that drafts and changes whole teams
- talkoot: build a team in the app, from six templates or member by member
- talkoot: notify you when a card waits
- web: one app switcher, shared deep links, and a session quick switcher

### Fixes

- install: install terva-min on musl systems such as Alpine

## [v0.141.4](https://github.com/terva-sh/terva/releases/tag/v0.141.4) — 2026-10-14

### Features

- release: ship terva desktop in the full build

## [v0.141.3](https://github.com/terva-sh/terva/releases/tag/v0.141.3) — 2026-10-11

### Features

- mcp: bound what MCP servers and extensions put in front of the model
- provider: add Claude Haiku 5.5 and bill long-context price tiers
- provider: discover Bedrock, DeepSeek, and local model metadata
- scripting: return structured tool results and typed declarations
- web: add the Talkoot app
- workspace: grant writes in additional directories

### Fixes

- correct Windows input, linked skills, and provider replies
- stop MCP servers, extensions, and connectors as whole process groups
- tell the model what happened to its tool calls and keep long output useful

## [v0.140.0](https://github.com/terva-sh/terva/releases/tag/v0.140.0) — 2026-10-02

### Breaking changes

- models: resolve models and their limits under the selected provider

### Features

- talkoot: let members move between the home checkout and a worktree

### Fixes

- tools: protect Git administration files from direct writes

## [v0.139.7](https://github.com/terva-sh/terva/releases/tag/v0.139.7) — 2026-10-02

### Features

- desktop: open an owned local server in a native window
- talkoot: give native team members their own worktrees
- tools: add an experimental in-process shell backend

### Fixes

- chat: inherit parent admission and ask again after a re-invite
- chat: keep thread commands scoped and owner controls available
- core: refresh the pinned tool set after a tool batch
- desktop: pin and verify Linux glibc interpreters
- web: avoid quadratic work in automatic link detection
- web: unify palette roles and guard text contrast

## [v0.139.5](https://github.com/terva-sh/terva/releases/tag/v0.139.5) — 2026-09-30

### Features

- provider: support GPT-6.1 Sol
- talkoot: member marks and the team mark
- talkoot: members have faces
- talkoot: presence, failed turns, and room signals
- talkoot: templates, a preview, and create from a template
- talkoot: worker members reach their team through an MCP bridge
- talkoot: worker members run on a worker of their own
- web: the Talkoot view, where a person watches and steers a team

### Fixes

- nextstep: a suggestion reads the conversation's cache
- rpc: run queued prompts in the order they arrived
- talkoot: the router counts a turn a person starts in a native session

## [v0.139.3](https://github.com/terva-sh/terva/releases/tag/v0.139.3) — 2026-09-26

### Features

- talkoot: Hautoja, a recruiter that proposes new members
- talkoot: a member gets only the tools its job needs
- talkoot: a member relays a person's answer with proof
- talkoot: a new member introduces itself, and a new team waits for a kickoff
- talkoot: members hand tickets to each other, and only a reviewer closes one
- talkoot: members propose roster changes, and a person decides from one inbox

### Fixes

- provider: a new session no longer picks a provider that is logged out
- talkoot: a room page reads the page, not the whole room
- talkoot: a write or spend on a team session needs steer

## [v0.139.2](https://github.com/terva-sh/terva/releases/tag/v0.139.2) — 2026-09-25

### Breaking changes

- the session store and the permission model leave the engine
- core: build an engine from options, a gate and components
- provider: the wire reads nothing from the machine, and takes its model catalog from the host

### Features

- api: a recorded promise for the stable packages, with migration notes
- talkoot: persistent teams of agents that talk to each other
- worker: stop a worker's turn without stopping the worker

### Fixes

- permissions: a project config that cannot be parsed no longer drops its rules in silence
- skills: keep carriage returns out of the builtin skills
- a revived worker keeps its approvals, and three smaller fixes

## [v0.138.2](https://github.com/terva-sh/terva/releases/tag/v0.138.2) — 2026-09-22

### Features

- provider: add Claude Opus 5.5 and make it the anthropic default
- provider: add GPT-6 Sol and Luna, and move OpenAI defaults and codex tiers onto them

## [v0.138.1](https://github.com/terva-sh/terva/releases/tag/v0.138.1) — 2026-09-21

### Features

- core: one writer per session, with a lock that says why and when it lapses
- core: record approvals and questions, and attribute what a side call spends
- ctrlproto: gate serve verbs per caller, and close two sharp edges
- tools: spend less of a turn on notes and suggestions

### Fixes

- filelock: let a session be written on Windows again
- provider: decide reasoning support by agreement on compatible endpoints

## [v0.137.0](https://github.com/terva-sh/terva/releases/tag/v0.137.0) — 2026-09-15

### Features

- authz: a caller is a principal, and a role says what it may spend
- fleet: the local workspace becomes an ordinary source
- serve: terva serve — one terva per person, on one host
- web: sign in with an identity provider, and be someone in particular

### Fixes

- provider: read every vendor's usage headers on both compatible wires
- web: the client can name the forbidden wire code

## [v0.136.0](https://github.com/terva-sh/terva/releases/tag/v0.136.0) — 2026-09-13

### Features

- provider: choose activation continuation per provider
- provider: talk to Anthropic-compatible endpoints

### Fixes

- core: a cache cliff says whether the cache recovered
- provider: end the wait that followed every completed reply
- tools: a bad tool argument names its field again
- tui: leaving the model editor returns to the model list

## [v0.135.1](https://github.com/terva-sh/terva/releases/tag/v0.135.1) — 2026-09-11

### Features

- codex: opt-in codex_cli_rs client identity, with a settings row
- fleet: a hub that reads its members, and a member that dials in
- swarm: retire finished sub-agents, and show where each one is homed
- tickets: reach a ticket store outside the workspace
- tickets: terva ticket groom, a surfacing pass over the draft pool
- tools: read and enumerate session transcripts

### Fixes

- provider: never send a temperature beside enabled thinking
- status: keep a long /status label off its own value

## [v0.135.0](https://github.com/terva-sh/terva/releases/tag/v0.135.0) — 2026-09-10

### Features

- ext: name pack registries in user configuration
- fleet: one session list across a fleet of daemons
- provider: claim the Claude Code version Anthropic expects
- tickets: guardrails on the ticket tools
- tui: recommended options, worker metadata, and a scrollable model form

### Fixes

- mcp: strip Authorization on the path that carries a token

## [v0.134.5](https://github.com/terva-sh/terva/releases/tag/v0.134.5) — 2026-09-08

### Features

- ext: an extension declares how its tool's cards are drawn
- rpc: opt-in structured question round trips
- web: attach a chat connector when the web server starts
- web: tool calls render as cards in the transcript

### Fixes

- tui: correct the memory header count and name each skill's source
- web: a shared file card no longer collapses in a long transcript

## [v0.134.4](https://github.com/terva-sh/terva/releases/tag/v0.134.4) — 2026-09-08

### Features

- memory: double the four memory caps
- swarm: hand a ticket to a sub-agent, and pin its thinking effort
- tickets: work the ledger from inside the session
- tui: /ticket opens the ledger without leaving the session

### Fixes

- provider: a Codex schema flag, and the opencode session header
- tui: attach a clipboard image where the terminal eats the chord
- web: keep a control reachable when its container runs out of room

## [v0.134.3](https://github.com/terva-sh/terva/releases/tag/v0.134.3) — 2026-09-07

### Features

- tools: the ticket tools reach the whole store

## [v0.134.2](https://github.com/terva-sh/terva/releases/tag/v0.134.2) — 2026-09-07

### Features

- core,tui,web: resume a turn that died without a reply
- tickets: terva ticket follows git-ticket v0.14.1
- tools: refuse a bash command that reads $? after a formatting pipe
- work a ticket ledger from inside the session

### Fixes

- tickets: the ticket tools and terva ticket work on Windows
- tui: the status bar's right edge lines up with the tool box
- web: allow re-authentication of active subscriptions

## [v0.133.1](https://github.com/terva-sh/terva/releases/tag/v0.133.1) — 2026-09-06

### Features

- tui: uncap the status bar by default

## [v0.133.0](https://github.com/terva-sh/terva/releases/tag/v0.133.0) — 2026-09-05

### Features

- models: add, edit and tell apart custom models from either frontend
- tui,web: group settings into panes and give the status line a layout

### Fixes

- runtime: close seven gaps a codebase review found
- tui: edit dialog text anywhere in the line, and move by word
- web: keep a draft until the server accepts it, and let a toast expire

## [v0.132.10](https://github.com/terva-sh/terva/releases/tag/v0.132.10) — 2026-09-01

### Features

- chat: the inbound queue counts what it drops, and /status reports it
- provider: add Claude Fable 5.1
- skills: pin a skill body into every prompt
- web: a light, dark and auto control the login page honours
- web: offer the next step when a turn goes idle
- web: the ask card asks one question at a time

### Fixes

- connsdk: a malformed or unknown command answers an error result
- provider: correct Claude cache pricing and the AU Bedrock rates

## [v0.132.9](https://github.com/terva-sh/terva/releases/tag/v0.132.9) — 2026-08-31

### Features

- chat: approving a group answers the message that raised the ask
- connproto: a typing stop signal, gated on a declared feature
- models: a per-model thinking default, and the level a session is on sticks
- tiers: see and edit every provider's sub-agent ladder, and a cheap tier for cost

### Fixes

- core: a session rename survives the session's next write
- sandbox: a managed worktree stays inside the jail it was made for
- tui: ctrl+s reaches the TUI on modern terminals, and the model picker holds its place
- web: a streaming row with no speech no longer draws an empty bubble

## [v0.132.8](https://github.com/terva-sh/terva/releases/tag/v0.132.8) — 2026-08-30

### Features

- i18n: translate the classifier, dialogs, clipboard and extension text

### Fixes

- tools: warn when a write doubles the working directory

## [v0.132.7](https://github.com/terva-sh/terva/releases/tag/v0.132.7) — 2026-08-30

### Features

- agent: a tool catalog a script can open on demand
- examples: a tier-1 tool-call validator hook
- models: hide models from the pickers, per provider
- permissions: an opt-in classifier that screens tool calls
- skills: grilling and house-style, two built-ins
- tui: copy any block of a reply, not just the whole thing
- tui: tell the terminal when a turn is busy
- record model thinking by default, and show it in the stage

### Fixes

- core: one salvage path for a malformed model reply
- provider: opencode-go limits from its own catalog key
- tools: repair ten frictions a smaller model runs into
- tui: generate the /help key list from the keymap

## [v0.132.5](https://github.com/terva-sh/terva/releases/tag/v0.132.5) — 2026-08-28

### Features

- acp: /reload-skills over ACP, with the half it cannot do stated
- cli: terva skills lists what this workspace resolves
- provider: let a model declare which reasoning efforts it accepts
- skills: /reload-skills makes a skill written this session visible
- tui: OSC 8 hyperlinks, and copy actions that bypass selection
- tui: ctrl+r expands thinking, and ctrl+o stops doing it
- tui,web: render the thinking that "Record thinking" records
- tui,web: thinking is a block that wraps, marks its boundary, and streams into it

### Fixes

- core: make "Record thinking" authoritative for providers that never asked
- provider: capture thinking from servers that name it `reasoning`
- provider: route the wire dump by wire, not by a list of provider ids
- skills: a rebuild orphaned the tool that /skills reloads into
- tui: show the session's thinking override in the status bar
- tui: wrap recorded thinking, and linkify it like any other prose

## [v0.132.4](https://github.com/terva-sh/terva/releases/tag/v0.132.4) — 2026-08-28

### Fixes

- providers: an endpoint named with a capital letter was unreachable

## [v0.132.3](https://github.com/terva-sh/terva/releases/tag/v0.132.3) — 2026-08-27

### Features

- context: the guard's position in the tail is expressible, and measured
- core: a tool contributes its own preview to the approval prompt
- swarm: a sub-agent that wrote nothing no longer leaves its worktree behind
- web: offer the working provider when the pinned one is dead

### Fixes

- context: the background guard forbade acting on the user's own instructions
- context: the host tail is six things, and only two of them wanted a guard
- core: the loop check could win the reply it was trying to fix
- lore: the reference header displaced the answer it was meant to frame
- tui: a lapsed login exited to a shell that has no /login
- tui: a lapsed pin switched providers without asking
- workspace: two of three doctors sent a prompt paragraph untranslated

## [v0.132.1](https://github.com/terva-sh/terva/releases/tag/v0.132.1) — 2026-08-18

### Features

- core: sessions carry a state sidecar, and a composer draft survives a restart
- swarm: tell a coordinator that its sub-agents work in their own trees
- tools: code_execution_mutating, with typed bindings and an AST pre-check
- tui: /nextstep asks for a suggestion instead of waiting for one

### Fixes

- connectors: each connector holds only its own sealed key
- core: edits and deletes could corrupt a transcript on reload
- ext: the SDK secret APIs were dead on arrival, and a disabled extension kept injecting
- permissions: policies and gates that set only some of their fields
- privfs: private stores are owner-only, and replaced atomically
- provider: images, reasoning and model identity across five wires
- security: four surfaces disclosed credentials or private sessions
- tui: the turn picker, the context gauge, and a dialog nothing could reach
- usage: delegated spend was invisible, and five gauges disagreed with the session
- web: dead panel tabs, doubled error prefixes, and a split streaming reply
- twenty-three defects across the wire, the CLI and the build

## [v0.131.10](https://github.com/terva-sh/terva/releases/tag/v0.131.10) — 2026-08-16

### Features

- debug: --dump-prompt=wire covers anthropic, in the auth mode it would send
- thinking: anthropic's thinking is captured, and only replayed where it came from
- thinking: the model's thinking is visible, per-model, and called one name
- tui: an un-accepted suggestion is dimmed, so it does not read as typed
- tui: right arrow accepts a suggestion, the way a shell does
- tui: the files an agent hands you are a thing you can open

### Fixes

- agent: bot mode swapped model without recording it
- provider: a reasoning-only turn survives replay
- provider: gemini's thought signature was dropped on a text-only turn
- provider: kimi speaks the anthropic wire, and the census could not see it
- provider: reasoning blocks were replayed to whichever provider came next
- tools: a missing argument names the keys it did not recognise
- tui: a hostile share name could not be saved on Windows, and said so loudly
- tui: a panel's background work raced the frame drawing it
- workspace: a dial that outlives its workspace keeps writing to the home

## [v0.131.8](https://github.com/terva-sh/terva/releases/tag/v0.131.8) — 2026-08-14

### Features

- cost: an image model bills its pictures at the image rate

### Fixes

- gemini: --reasoning stops being a silent no-op on the rolling aliases
- gemini: a generated image lands in the workspace
- gemini: a model swap does not strand a tool call without its signature
- gemini: a tool call carries its thought signature back
- gemini: a tool-returned image reaches the model
- gemini: an abnormal finish reason stops being a silent empty turn
- gemini: the api version prefix is not doubled onto a versioned base url
- gemini: the image/text token split reaches the bill
- gemini: tools stop being stripped from models that accept them
- models: the gemini image models are reachable at all
- models: the google default model is one that still exists
- tui: the usage round-trip stops dropping the fields that cost money

## [v0.131.7](https://github.com/terva-sh/terva/releases/tag/v0.131.7) — 2026-08-14

### Features

- core: a ! command's result can reach the model, off by default
- core: a prompt cancelled before anything happened goes back to the composer
- tui: a quiet composer is offered a next step, which Tab accepts

### Fixes

- core: the harness stops speaking in the user's voice
- tui: the shell prompt comes back below the transcript, not on top of it

## [v0.131.6](https://github.com/terva-sh/terva/releases/tag/v0.131.6) — 2026-08-08

### Features

- cards,web: the shelf opens on what you were last working on
- cli: terva ctl sends one control-plane verb, and can look before it reads
- handoff: a handoff parks the board it is leaving behind
- worlds: a World can set the default model its characters inherit
- worlds: a World gets a studio, and a doctor that reads the scenes played in it
- worlds,web: a card says which World made it, and portraits can be turned off

## [v0.131.5](https://github.com/terva-sh/terva/releases/tag/v0.131.5) — 2026-08-05

### Features

- cards,stage: duplicate a card, portrait and all
- codex: the session-id header, and the cache reads that were waiting on it
- compaction: a third strategy, where the provider does the compacting
- debug: a cache collapse says so on disk, and the wire can be diffed
- reasoning: a rung now says what this model actually receives
- reasoning: a session can choose its own thinking depth
- skills: the built-ins are listed where they can be invoked
- usage: how much of the output was thinking

### Fixes

- extproto: the published golden corpus keeps its line endings
- tui: a reflow above the viewport stops repainting the world
- web: the reasoning picker stops inventing token budgets

### Other

- ci: just ci runs the Playwright smokes, and refuses a stale bundle

## [v0.131.3](https://github.com/terva-sh/terva/releases/tag/v0.131.3) — 2026-08-04

### Features

- eval: a wording change to model-facing text is now measurable
- i18n: the model-facing text is measured prose, and a lint keeps it that way
- secrets: a component directory stays readable by earning it, per read
- secrets: a scoped secret store, with grants and a keyring from day one
- secrets: config files become safe to read — auth.json and config.json are encrypted at rest
- secrets: extensions store runtime secrets, and the posture is readable over the wire
- secrets: the shared-file envelope, so two parties can hold one secret
- skills: a shadowed skill keeps a name that reaches it
- skills: four standing-workflow builtins, and a flag that drops only them
- web: the at-rest posture gets a pane, where the daemon's own facts live

### Fixes

- agent: six sharp edges — private state, prompt dumps, and asks nobody saw
- cache: a miss is routed, priced, and survives compaction
- compact: the ledger says what a command did, and when it ran out of room
- connproto: the published golden corpus keeps its line endings
- mcp-bridge: a concurrent token save survives Windows' rename
- secrets: terva makes no POSIX permission claim on Windows

## [v0.131.1](https://github.com/terva-sh/terva/releases/tag/v0.131.1) — 2026-08-02

### Features

- ask: a question offers its choices, and an option set stays open
- cache: a cache cliff warns while it is still burning
- chat: a chat can answer a multi-select or written-in question
- chat: the agent can ask its user a question over a connector
- docs: the installed docs mirror ships the design and practices tiers
- models: the anthropic catalog knows Claude Opus 5
- raati: a convened verdict discloses a correlated panel
- raati: a fresh install can hold a gate on more than one provider
- raati: a panel can spare its convening session's provider
- raati: terva can seat a cross-provider panel from your logins
- session: a usage row now records when it was billed
- session: every codex dispatch records which connection it rode
- stage: the card doctor can now write alternate greetings
- tiers: a ladder rung can name a thinking level, not just a model
- tools: lazy tool visibility is on by default
- tui: a running raati shows its panel, not its newest line
- tui: one scroll implementation for every dialog that scrolls
- tui: the /context panel leads with the two numbers you opened it for
- usage: /usage reports the anthropic subscription windows
- worktree: /worktree can remove the worktrees nothing is using

### Fixes

- docs: the jail confines writes, not reads
- provider: a malformed tool call is repaired when possible and refused out loud when not
- raati: a panelist no longer leases a git worktree it cannot use
- session: a compacted session resumes on the transcript it actually has
- swarm: the worktree record retracts when the sub-agents stop
- tui: a dialog can no longer squeeze the transcript off the screen
- tui: esc sweeps the status lines without stealing the press
- web: the RAATI ticker no longer yanks the view back mid-deliberation
- workspace: the worktree note notices the trust grant it asked for

### Other

- tui: the cursor-follow policy is now named, not inherited

## [v0.130.1](https://github.com/terva-sh/terva/releases/tag/v0.130.1) — 2026-08-01

### Features

- ask: "mostly this, but —" is now a thing you can say
- ask: the model can declare a question multiple-choice
- core: a retry that works now leaves a trace
- core: the stuck-loop ladder stops dispatching, then stops the turn
- dialogs: the ask dialog stops keeping its keys a secret
- swarm: the dashboard now shows work done, not just what it is doing now
- swarm: the untrusted-workspace refusal now asks the person who can fix it

### Fixes

- core: a compaction that hits an overloaded provider now waits it out
- core: a failed compaction stops taking the turn down with it
- dialogs: drafts you cannot see are drafts you type twice
- dialogs: the two esc presses the ask dialog treated as one
- tasks: a task_update that changes nothing said "Updated" and meant it
- workspace: a message sent during compaction is no longer thrown away

## [v0.130.0](https://github.com/terva-sh/terva/releases/tag/v0.130.0) — 2026-07-31

### Features

- auth: refresh a subscription before it lapses, not after
- context: show what the prompt cache is actually doing
- extensions: retire the bundled extensions the harness now replaces
- memory: a second tier that costs nothing until you ask for it
- memory: durable memory the harness owns, not an extension beside it
- models: give a model the name you call it, not the one it shipped with
- swarm: tell the coordinator what its sub-agents are spending
- tools: cross-session search that can actually see the session
- tools: session_inspect can say what a session cost and what broke

### Fixes

- provider: name whoever answered, and retry what asked to be retried
- tools: say what went wrong, and stop reporting success as failure
- tui: four things the terminal drew wrong

## [v0.129.0](https://github.com/terva-sh/terva/releases/tag/v0.129.0) — 2026-07-29

### Features

- ask: a question is rarely alone, so ask_user_question can pose a set
- provider: kimi k3-256k, the K3 model behind a 256k window
- stage: a flat library says what is unfiled, and can be searched
- tui: ctrl+s sets a draft aside and returns it after you answer
- tui: recall remembers the commands, not just the prompts

### Fixes

- provider: a poll-family provider's usage warms itself
- tui: a newline chord that does not need the terminal's permission
- tui: the answer to a question is a text box, not a rune buffer

## [v0.128.1](https://github.com/terva-sh/terva/releases/tag/v0.128.1) — 2026-07-29

### Fixes

- acp,rpc: the editor and rpc hosts re-resolve from the model they are running
- build: a model named with its provider is not swapped for the default
- web: a model switch survives the next tool-set rebuild
- a re-derived per-turn tail keeps the model's live context cards

## [v0.128.0](https://github.com/terva-sh/terva/releases/tag/v0.128.0) — 2026-07-29

### Features

- acp: an ACP session tells extensions it exists

### Fixes

- permissions: a cancelled turn takes its approval question with it
- tasks: an rpc or editor session keeps the task board it opened

### Other

- model: a model swap is one event, and it reaches the dispatch tools
- session: binding a session is one event, in one order
- wiring: the permission gate does not depend on extensions

## [v0.127.1](https://github.com/terva-sh/terva/releases/tag/v0.127.1) — 2026-07-28

### Features

- web: drop any file on the composer, staged where a jailed agent can read it
- web: the agent can hand a file back, and the transcript shows it as a card
- web: the session list is grouped by what is actually in play

### Fixes

- build: an unrecognized run mode is granted nothing, not everything
- core: a cancelled turn runs no more tools
- core: an exported session carries every field it persists, and so does a fork
- trust: trusting a workspace from an editor reaches the session it was typed in
- windows: the embedded personas keep their line endings, and the mode checks skip where they cannot apply
- workspace: a chat outlives the persona it was made with, and a card with chats stays

### Other

- build: the container splits into the packages that own its questions
- core: the lorebook gets its own rows, and an edit costs one entry
- ctrlproto: dispatch becomes a table, and two guards become unnecessary

## [v0.126.19](https://github.com/terva-sh/terva/releases/tag/v0.126.19) — 2026-07-27

### Features

- permissions: the play tools stop paying for swarm_spawn's free pass
- sdk: a user's permission rules mean the same thing in an embedding
- trust,lore: a trusted repo's hooks run now, and /lore says what fired

### Fixes

- attach: the pre-TUI wait says what it is waiting for
- web: a daemon with no credentials says so generically, and can be fixed from the panel
- web: a surface that has not loaded stops claiming it is empty

### Other

- modes: the TUI's injection seam stops advertising capabilities nothing has

## [v0.126.18](https://github.com/terva-sh/terva/releases/tag/v0.126.18) — 2026-07-27

### Features

- extensions: terva ext config, so a setting can be changed without a browser
- web: a daemon publishes where it can be reached, so clients stop guessing

### Fixes

- extensions: a vendored extension can be configured, and from any client

## [v0.126.17](https://github.com/terva-sh/terva/releases/tag/v0.126.17) — 2026-07-27

### Features

- watch a workflow run from anywhere, and know whether it is alive

### Fixes

- state a session captured at startup now keeps up with the session

## [v0.126.16](https://github.com/terva-sh/terva/releases/tag/v0.126.16) — 2026-07-26

### Features

- build: a shadowed machine persona announces itself
- permissions: "always allow" on bash can save the command, not the whole tool
- workflow: a run's work is visible from the control panel, not just the terminal that started it

### Fixes

- agent: a background model refresh stops writing into another test's home
- egress: every config-driven escape now dials through the guard

## [v0.126.15](https://github.com/terva-sh/terva/releases/tag/v0.126.15) — 2026-07-26

### Features

- core,tui,web,acp: a blocked message says so, everywhere, and quotes what it blocked
- tools: terva_status names its extensions, and an update stops restating the roster

### Fixes

- build,persona,ctrlproto: three things that were quietly wrong

### Other

- modes,workspace: one swarm watcher, not two, and the survivor gets the fixes

## [v0.126.14](https://github.com/terva-sh/terva/releases/tag/v0.126.14) — 2026-07-26

### Features

- core: a loop that outlives its first nudge gets one firmer word
- web: the transcript says when each message arrived, and how long the silence was
- web: the usage pane fills in for poll-based providers, and dates its credits

### Fixes

- persona: the charter budget stops warning on personas terva itself ships
- tools: an optional tool argument's zero value no longer means something else

## [v0.126.13](https://github.com/terva-sh/terva/releases/tag/v0.126.13) — 2026-07-26

### Features

- provider: optionally keep the model's reasoning in the session record

### Fixes

- core: a stuck loop that crosses a turn boundary keeps its place
- tui: keep settings rows inside the dialog frame

## [v0.126.12](https://github.com/terva-sh/terva/releases/tag/v0.126.12) — 2026-07-25

### Features

- personas: a charter can build on the default one instead of forking it
- personas: the roster files onto shelves, and characters group in bulk
- stage: editing a message is a button, not a tap on the message
- stage: the suggest sheet quotes the line you are answering

### Fixes

- stage: a clean bill of health is not the end of the consultation
- web: the session group menu stays inside the board

## [v0.126.11](https://github.com/terva-sh/terva/releases/tag/v0.126.11) — 2026-07-24

### Features

- cards: a character keeps its earlier versions
- web: the control panel's right rail opens without a chat

### Fixes

- stage: wide content scrolls inside a message instead of out of it
- web: the installed app keeps character portraits

## [v0.126.10](https://github.com/terva-sh/terva/releases/tag/v0.126.10) — 2026-07-24

### Features

- sessions: archive a session instead of only deleting it
- stage: a character studio — one screen that owns making and editing
- stage: tell the card doctor what you want, including what to cut
- stage: the other half of the studio — who you play as

### Fixes

- providers: a named local endpoint works the moment you create it
- stage: a save from the card editor no longer closes it mid-consultation

## [v0.126.9](https://github.com/terva-sh/terva/releases/tag/v0.126.9) — 2026-07-23

### Features

- core: activate lazy tool groups on the next model step, not a natural stop
- persona: Mieli orients before multi-step work; drop the contradicting "Act first"
- privfs: create secret-bearing config dirs owner-only; doctor diagnoses a permissive root
- tools: sharpen the model/tool boundary for task state and session_inspect
- web: a way back to the landing once a session is open
- web: first-class planned-restart lifecycle

### Fixes

- ext: reap extension processes promptly instead of leaking zombies

## [v0.126.8](https://github.com/terva-sh/terva/releases/tag/v0.126.8) — 2026-07-23

### Features

- ext: a launcher can say it is still building, and a failure stays visible
- ext: a load-bearing tool stays advertised under lazy visibility
- ext: extensions load in the background, not before the session
- ext: the extension handshake deadline is configurable, and longer
- provider: kimi reports its subscription windows
- web: a session-focused landing for the control panel

### Fixes

- swarm: stream a sub-agent's transcript as it works
- tools: say what actually went wrong
- web: the panel no longer converges concurrent clients on one session

## [v0.126.7](https://github.com/terva-sh/terva/releases/tag/v0.126.7) — 2026-07-22

### Features

- provider: a per-model default reasoning level, and Kimi K3
- stage: a per-card default model
- stage: pick the model and open the character's card from the session header

### Fixes

- stage: keep the phone chat header readable
- stage: recover the safe-area insets on a cold PWA launch and behind Safari's toolbar
- web: show a newly logged-in provider's models without a refresh

## [v0.126.6](https://github.com/terva-sh/terva/releases/tag/v0.126.6) — 2026-07-22

### Features

- card: lint example dialogue missing <START>, and teach the doctor to fix it
- stage: sort the card library, and favorite cards to the top
- web: every button shows a press — a shared :active feedback

### Fixes

- stage: the edit-message action row wraps, and reads as one primary
- stage: the ⓘ hints work on touch, and the sort control gets room
- web: freeze the notch insets so a top bar survives a fixed overlay

## [v0.126.5](https://github.com/terva-sh/terva/releases/tag/v0.126.5) — 2026-07-22

### Features

- stage: filter the library by group — show-only, hide, and derived origins
- web: filter the session board by group, hiding Stage play by default

### Fixes

- stage: the "+ New" buttons follow the page style, not the OS default
- stage: the card and persona detail sheets get room on a wide screen

## [v0.126.4](https://github.com/terva-sh/terva/releases/tag/v0.126.4) — 2026-07-21

### Features

- stage: group cards into browsable buckets, apart from tags
- stage: group chats into buckets too, with an add-chats sheet
- web: session groups on the control panel — filter and file from the board

## [v0.126.3](https://github.com/terva-sh/terva/releases/tag/v0.126.3) — 2026-07-21

### Features

- stage: a default model per character, scoped to a World
- stage: every agentic surface names the model it will use, and lets you change it
- stage: the cartographer's door, world tools, and a jump-to-latest button
- stage: turn a cartographer conversation into a playable world

### Fixes

- stage: the phone composer wraps to two rows on a narrow screen

## [v0.126.2](https://github.com/terva-sh/terva/releases/tag/v0.126.2) — 2026-07-20

### Fixes

- stage: keep the top bar out from under the iPhone notch

### Other

- web: a shared design base — a 16px input floor, resets, and an enforced --ui-* token contract

## [v0.126.1](https://github.com/terva-sh/terva/releases/tag/v0.126.1) — 2026-07-20

### Features

- i18n: Stage joins localization, and the operator prose crosses the wire
- personas: Kartoittaja — the creator persona a seed pass chose
- stage: export a session as a story
- stage: the session doctor and the tools a played scene earns

### Fixes

- ctrlproto: a verb must be dispatched on an arm of its own
- permissions: the durable tool-allow grant, wired and deduplicated
- stage,web: the live bugs the shared layers were hiding

### Other

- web: a transport seam for the panel, and one fold for a session's events

## [v0.126.0](https://github.com/terva-sh/terva/releases/tag/v0.126.0) — 2026-07-19

### Features

- card: read CCv3 cards, survive oversized imports, and lint on the card sheet
- stage: Stage is an installable, offline-capable PWA at /stage/
- stage: Worlds — an ensemble stage with a roster, scoped lore, and a meta-narrator
- stage: directed authorship — draft and post a line as anyone, or direct the story
- stage: library upkeep — a persona editor, deletes that clean up, and titles that improve themselves
- stage: model choice per session and per generation, with provider and billing on every row
- stage: the immersive craft guards — six style levers for long scenes
- stage: turns you can trust — reconnects resubscribe, approvals render, and Stop stops
- stage: who you are reaches every prompt — gender and pronouns, pinned tense, side chats included
- CHANGELOG.md — the release history, rendered from the same commits that make the notes

### Fixes

- session: timestamp the settings timeline, and rescue year-one greetings at load
- workspace: every side-channel model call books its spend

## [v0.125.1](https://github.com/terva-sh/terva/releases/tag/v0.125.1) — 2026-07-19

### Features

- mcp: Streamable HTTP transport for remote MCP servers
- Stage — an immersive chat and play surface for character cards
- external agent workers — drive foreign coding agents as swarm workers
- git worktree management, in the TUI and on the web
- native image output — generated images inline from Codex
- the orchestration board — a live sessions board with a swarm lane
- the workflow engine — scriptable, multi-agent workflows

## [v0.124.2](https://github.com/terva-sh/terva/releases/tag/v0.124.2) — 2026-07-15

### Features

- read the attach bearer token from --token-file
- ship deploy examples in the binary

## [v0.124.1](https://github.com/terva-sh/terva/releases/tag/v0.124.1) — 2026-07-15

### Features

- --task to preload the prompt from a file
- reload terva in place on SIGHUP (systemctl reload)

### Fixes

- tui: repaint on a same-size SIGWINCH so a mux reattach isn't blank

## [v0.124.0](https://github.com/terva-sh/terva/releases/tag/v0.124.0) — 2026-07-15

### Features

- core: raise the compaction ledger cap so a long session's actions survive
- escalate a stuck agent to a stronger model, and show it happening

## [v0.123.3](https://github.com/terva-sh/terva/releases/tag/v0.123.3) — 2026-07-14

### Fixes

- provider: retry transient errors that arrive inside a stream
- web: show a named OpenAI-compatible endpoint's models in the picker

## [v0.123.2](https://github.com/terva-sh/terva/releases/tag/v0.123.2) — 2026-07-14

### Fixes

- web: a service worker cannot install what it is not allowed to fetch

## [v0.123.1](https://github.com/terva-sh/terva/releases/tag/v0.123.1) — 2026-07-14

### Features

- core: compaction stops paying for a cold read

### Fixes

- web: let the daemon answer a navigation, and keep the socket alive

## [v0.123.0](https://github.com/terva-sh/terva/releases/tag/v0.123.0) — 2026-07-14

### Features

- auth,tui,web: name an endpoint, and run several OpenAI-compatible servers
- provider: register claude-sonnet-5
- web: edit a model's settings from the picker

### Fixes

- core: a resumed session names the build that is actually writing it
- core,provider: keep max_tokens inside the model's output cap on a swap
- tui,web: stream text at an even rate, whatever the provider does

## [v0.122.0](https://github.com/terva-sh/terva/releases/tag/v0.122.0) — 2026-07-14

### Features

- auth: sign in to a provider without leaving terva
- cli: terva doctor — what terva can actually do here
- tools: let `write` set an explicit file mode
- transcript: compaction stops deleting your scrollback
- transcript: the panel stops downloading your whole conversation every turn

### Fixes

- web: stay signed in, and keep the token off the process table

## [v0.121.4](https://github.com/terva-sh/terva/releases/tag/v0.121.4) — 2026-07-13

### Features

- web,tui: set a model as the default, from the panel or over the wire

### Fixes

- codex: cache the reset-credit list, and drop it the moment one is spent
- codex: drop the phantom usage window, and name the durations OpenAI sends
- queue: announce the queue the agent loop drains out from under the host
- web: the mobile composer no longer zooms the page off its own send button

## [v0.121.3](https://github.com/terva-sh/terva/releases/tag/v0.121.3) — 2026-07-13

### Features

- jail: unjail a directory for good, the way trust already works
- web: sign in to the panel without putting the token in a URL

### Fixes

- docs: install every doc, not a hand-maintained subset
- provider: real context windows for models discovered at runtime
- web: explain the no-auth Host rejection instead of just refusing
- workspace: a tool rebuild no longer severs the ask channel

## [v0.121.1](https://github.com/terva-sh/terva/releases/tag/v0.121.1) — 2026-07-13

### Fixes

- a unix socket path that is not a socket is refused, not deleted
- an attached terminal no longer crashes on a session switch
- api-key login works on a headless host
- self-restart is offered only where it works, and refusing one no longer costs a turn

## [v0.121.0](https://github.com/terva-sh/terva/releases/tag/v0.121.0) — 2026-07-12

### Features

- @-file completion in both front ends, over the wire
- lazy tool groups — advertise less, activate on demand
- native task boards, session_inspect, and prompt-size attribution
- one settings surface, rendered by both front ends
- self-restart and an operator's view of the running build
- sessions you can find again — resume picker and generated titles
- terva attach — the TUI as a client of a running daemon

### Fixes

- isolation, lifecycle, and layout correctness

## [v0.120.1](https://github.com/terva-sh/terva/releases/tag/v0.120.1) — 2026-07-11

### Fixes

- test: make the usage-throttle refresh test robust on coarse (Windows) clocks

## [v0.120.0](https://github.com/terva-sh/terva/tree/v0.120.0) — 2026-07-11

Tagged and installable, but never given a release page; these
changes are itemised nowhere else.

### Features

- ext: terva ext doctor — diagnose extensions from the command line
- models: GPT-5.6 cache-write pricing and a model-max / working-window split
- provider: a native max thinking tier above maximum
- tui: grouped tool-display mode, a shared tool-run summary, and a "max" reasoning level
- tui,ext: cheap wins — wider tool-arg display, an extension submit frame, a live bash body
- usage: consumable rate-limit resets — list and redeem banked codex resets

### Fixes

- build: pin embedded i18n catalogs and builtin personas to LF for reproducible cross-platform builds
- raati: never overwrite a record written in the same clock tick
- reliability: a terminal RPC compact contract, headless-refusal coverage, and MCP tool withdrawal on server death
- security: private-state file modes, bounded HTTP response bodies, and extension-name validation
- usage: mid-turn meter refresh, bare-id provider pin, and snapshot carry-over across client rebuilds
- port upstream correctness fixes — image MIME sniffing, post-compaction fork, stdio MCP cwd, codex error payloads, host-routed tool refresh

### Other

- agent: sever the workspace->modes and build->tui layering and drop dead lint
- web: modularize the control-panel client into platform / features / ui, and regenerate the bundle

## [v0.119.3](https://github.com/terva-sh/terva/releases/tag/v0.119.3) — 2026-07-10

### Fixes

- raati: never overwrite a record written in the same clock tick

## [v0.119.2](https://github.com/terva-sh/terva/tree/v0.119.2) — 2026-07-10

Tagged and installable, but never given a release page; these
changes are itemised nowhere else.

### Fixes

- ci: pin the embedded builtin personas to LF

## [v0.119.1](https://github.com/terva-sh/terva/tree/v0.119.1) — 2026-07-10

Tagged and installable, but never given a release page; these
changes are itemised nowhere else.

### Fixes

- ci: pin the i18n reference catalogs to LF

## [v0.119.0](https://github.com/terva-sh/terva/tree/v0.119.0) — 2026-07-10

Tagged and installable, but never given a release page; these
changes are itemised nowhere else.

### Features

- core: context pressure managed across the whole turn lifecycle
- provider: GPT-5.6 tiers, per-request credentials, pinned prompt caching
- raati: deliberation councils — convene a panel, get a decision
- tui: the interactive TUI runs entirely on the daemon carrier
- workspace: the daemon owns the chat bridge

### Fixes

- provider: bounded streams, no stranded readers, ephemeral context on Responses
- swarm: scoped lifetimes, trust-gated spawn, truthful recaps
- tui: chat and sidechat input can never reach the host shell
- web: hardening bundle — MIME allowlist, CSP, escaping, no hub stalls
- wire: one bounded, recoverable frame reader on every line protocol

### Other

- agent: split the agent host into build, config, and workspace packages

## [v0.118.0](https://github.com/terva-sh/terva/releases/tag/v0.118.0) — 2026-07-06

### Features

- kinded notices with a prompt_rebuilt cache-break notification
- make the control-plane carrier the default interactive TUI backend

### Fixes

- announce terva web startup and print ready only after the socket binds
- close the carrier daemon's live-view gaps (shared with the web client)

## [v0.117.1](https://github.com/terva-sh/terva/releases/tag/v0.117.1) — 2026-07-05

### Fixes

- Windows-tolerant temp-dir cleanup in the session test suite

## [v0.117.0](https://github.com/terva-sh/terva/releases/tag/v0.117.0) — 2026-07-05

### Features

- --web-insecure-cidr for scoped no-auth access over a trusted overlay
- guild-scoped admissions — a kick revokes the whole guild
- image generation via a generate_image tool
- split the interactive TUI into its own translation catalog

### Fixes

- keep the interactive chat bridge DM-only
- order concurrent replay emits and keep the scrubber live
- re-subscribe on reconnect and carry the web token in the browser

## [v0.116.0](https://github.com/terva-sh/terva/releases/tag/v0.116.0) — 2026-07-05

### Features

- drive the interactive TUI through the control plane
- images on the control plane
- terva replay — play back a recorded session in the TUI

### Fixes

- rebind the status connector after a cross-provider model or credential swap

## [v0.115.1](https://github.com/terva-sh/terva/releases/tag/v0.115.1) — 2026-07-04

### Fixes

- deps: bump golang.org/x/image to v0.41.0

## [v0.115.0](https://github.com/terva-sh/terva/releases/tag/v0.115.0) — 2026-07-04

### Features

- internationalization — a translation foundation and fully localized UI
- split auto-swarm into tool-availability and proactive-nudge toggles
- terva web — a browser control panel for a self-hosted terva

## [v0.114.2](https://github.com/terva-sh/terva/releases/tag/v0.114.2) — 2026-07-02

### Fixes

- deps: bump golang.org/x/image to v0.38.0

## [v0.114.1](https://github.com/terva-sh/terva/releases/tag/v0.114.1) — 2026-07-02

### Fixes

- connlocal: tests hold the engine log open past cleanup on Windows

## [v0.114.0](https://github.com/terva-sh/terva/releases/tag/v0.114.0) — 2026-07-02

### Features

- bot: group admission, per-chat sessions, approvals over chat, typed chat events
- cli: capability scoping and model discovery — --extensions, --mcp, filterable --list-models
- connectors: connector protocol 2 — identity, capabilities, asks, speakers, threads, chat events
- discord: built-in Discord connector — buttons, speakers, threads, zero privileged intents
- ext: connector extensions — one process, both roles (experimental) + service-aware /connect
- release: multi-arch container image — ghcr.io/terva-sh/terva

### Fixes

- bot,core: durable bot transcripts, session identity in terva_status, per-conversation tool state, clean shutdown
- cards: pin JSON card fixtures to LF so Windows checkouts match their PNG twins
- provider: constant format strings for the go 1.24 vet printf check

## [v0.113.1](https://github.com/terva-sh/terva/releases/tag/v0.113.1) — 2026-07-02

### Fixes

- card fixtures parse identically on Windows checkouts

## [v0.113.0](https://github.com/terva-sh/terva/releases/tag/v0.113.0) — 2026-07-02

### Features

- character cards (CCv2) for chat and play
- lore — authored, keyword-triggered context
- play gains a cast — declared characters voiced by live actors
- prompt manifest and --dump-prompt
- status line v2 — segments, meters, git, scripts, daltonized themes
- tool display modes, grouped command menu, live tool progress

### Fixes

- streamed tool output could corrupt the TUI frame

## [v0.112.0](https://github.com/terva-sh/terva/releases/tag/v0.112.0) — 2026-06-30

### Features

- --chat, --play, and --no-workspace-tools modes
- bots are full agents — extensions, MCP, and a proactive idle nudge
- ext.Sequential() — keep order-sensitive extension tools in order
- immersive personas — a charter can own the agent's identity
- project-scoped agents — a self-contained agent per directory

## [v0.111.0](https://github.com/terva-sh/terva/releases/tag/v0.111.0) — 2026-06-30

### Features

- built-in profiling and a faster streaming render loop
- personas — a swappable agent identity with a specialist crew

## [v0.110.0](https://github.com/terva-sh/terva/releases/tag/v0.110.0) — 2026-06-25

### Features

- /usage — subscription credits, rate-limit windows, and a status-bar hint
- extensions — withdraw tools and swap context per session (protocol 4)
- skills — author, run, and live-reload from the TUI

### Fixes

- keep the prompt prefix stable for the whole turn
- read's paging hints and past-EOF errors speak lines, not bytes
- resolve the extension config dialog by manifest name

## [v0.109.1](https://github.com/terva-sh/terva/releases/tag/v0.109.1) — 2026-06-22

### Features

- canonical extension install names and pack-install migration
- extensions can publish configuration templates
- inspect why an extension or MCP server is off
- integrate the new management dialogs into the interactive shell
- manage MCP servers from the interactive TUI with /mcp
- paste images from the system clipboard

### Fixes

- DeepSeek V4 is text-only at the wire
- swarm sub-agents inherit and pin the host provider/model

## [v0.109.0](https://github.com/terva-sh/terva/releases/tag/v0.109.0) — 2026-06-21

### Features

- agent: recover from a provider rejecting an image, persisted
- agent: tool-call audit log + bash ergonomics
- model: two-level /model picker with cross-provider favorites
- provider: discover gateway models live + version the model cache
- provider: named OpenAI-compatible endpoints + a migration helper
- swarm: configurable per-provider weak/medium/strong tiers

### Fixes

- tui: live-agent /new & /sessions, a session-open crash, panel wrapping

## [v0.108.4](https://github.com/terva-sh/terva/releases/tag/v0.108.4) — 2026-06-21

### Features

- model: per-model temperature + a registry for scalar model params
- model: session-only /model switches + Ctrl+D promote to project/global default

### Fixes

- ext: show --ext session loads in /extensions
- tui: /context modal — wrap text, surface ext guidance, mark compaction
- tui: /new and /clear wipe the screen + scrollback
- tui: colour-preserving line wrap (WrapANSILineKeepStyle)

## [v0.108.3](https://github.com/terva-sh/terva/releases/tag/v0.108.3) — 2026-06-20

### Features

- ext: targeted `terva ext upgrade <name>...`
- provider: scoped --insecure TLS for a self-signed --base-url
- tools: dedup re-reads of an unchanged file still in context
- tui: /context becomes a tabbed modal — size breakdown + extension text

### Fixes

- core: treat "nothing to compact" as a benign no-op, not a failure
- ext: resolve ext subcommands by manifest name, not just the dir
- extensions: isolate subprocess process groups and reap them on teardown
- jail,tui: emit OSC 7 cwd, allow cd into subdirs, relative DisplayPath
- update: compare only the x.y.z core so dev builds aren't offered an older release

## [v0.108.2](https://github.com/terva-sh/terva/releases/tag/v0.108.2) — 2026-06-20

### Features

- agent: sampling temperature control (--temperature / config)
- tui: Shift+Enter newline, plus band-jump and resume-scroll fixes

### Fixes

- chat: correct telegram bot process checks on Windows

## [v0.108.1](https://github.com/terva-sh/terva/releases/tag/v0.108.1) — 2026-06-20

### Features

- extensions: bulk-install packs + first-run core pack
- extensions: observable event & hook surface
- jail: scoped read-only sandbox roots + local-data authority
- tui: manage extensions and edit model config in-session

### Fixes

- provider: GLM /v4 base path and Bedrock image handling

## [v0.108.0](https://github.com/terva-sh/terva/releases/tag/v0.108.0) — 2026-06-19

### Features

- agent: AST-based bash permission scopes
- agent: per-subagent model tier for sub-agent spawns
- ext: author-side SDK for protocol v3
- ext: extension protocol v3 — host tool calls, session reads, refreshable context

## [v0.107.0](https://github.com/terva-sh/terva/releases/tag/v0.107.0) — 2026-06-19

### Features

- SSRF/egress guard for outbound network safety
- expand the agent tool surface and permission model

### Other

- extract the extension wire into a dependency-light driver

## [v0.106.2](https://github.com/terva-sh/terva/releases/tag/v0.106.2) — 2026-06-15

### Fixes

- close MCP server log file handles on shutdown

## [v0.106.1](https://github.com/terva-sh/terva/releases/tag/v0.106.1) — 2026-06-15

### Features

- inspect local images with read — discoverable and vision-aware
- per-agent swarm worktree isolation + an extension SubmitSlash hook
- template-driven greeting and spinner flavor
- workspace trust — gate auto-acting project content behind explicit trust

## [v0.106.0](https://github.com/terva-sh/terva/releases/tag/v0.106.0) — 2026-06-14

### Features

- Agent Client Protocol (ACP) editor run mode
- ship a full and a lean release binary

### Fixes

- cross-platform path handling and Windows test cleanup
- mirror tool-output images into the conversation only when present

## [v0.105.3](https://github.com/terva-sh/terva/releases/tag/v0.105.3) — 2026-06-13

### Fixes

- make the extension data-layer guard and project key cross-platform

## [v0.105.2](https://github.com/terva-sh/terva/releases/tag/v0.105.2) — 2026-06-13

### Features

- extensions: protocol v2 — per-project data dirs, session cwd, read-only tools, config-disable

### Fixes

- core,sdk: model-swap safety, standard turn policy, reasoning wire, step cap

## [v0.105.1](https://github.com/terva-sh/terva/releases/tag/v0.105.1) — 2026-06-13

### Features

- extensions: context contributions — extensions can shape model context

### Fixes

- extensions: protocol robustness — oversized frames and headless session id

## [v0.105.0](https://github.com/terva-sh/terva/releases/tag/v0.105.0) — 2026-06-13

### Features

- core: a shared turn policy and a resilient swarm protocol
- extensibility: MCP tools, tool-use hooks, and extension protocol v2
- permissions: approval modes, a workspace default, and a jailed sandbox
- tools: edit gains replaceAll and whitespace-tolerant matching
- tui: grapheme-aware editing and bracketed-paste hardening

### Other

- decompose the interactive loop, unify registries, sync docs

## [v0.104.3](https://github.com/terva-sh/terva/releases/tag/v0.104.3) — 2026-06-11

### Fixes

- tests: two more platform bugs in the migration tests

## [v0.104.2](https://github.com/terva-sh/terva/releases/tag/v0.104.2) — 2026-06-11

### Fixes

- tests: first contact with windows CI — three platform bugs
- custom-endpoint models get a real context window
- go-install builds report their real version
- the install one-liners live at terva.sh
- zot migration skips dead sockets instead of failing

## [v0.104.0](https://github.com/terva-sh/terva/releases/tag/v0.104.0) — 2026-06-11

### Breaking changes

- terva — the renamed continuation of zot

### Features

- a layered model catalog with live discovery and capability tags
- agent and TUI growth across the fork era
- external chat connectors — bridge terva to any chat service
- session format v2 and a hardened agent loop
- ship from GitHub — release workflow, goreleaser config, installers
- terva migrate — the opt-in move off zot's locations
