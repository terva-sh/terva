# terva controllers: the control-plane protocol (`ctrlproto`)

`ctrlproto` is terva's **control-plane protocol**: the contract a frontend uses
to *drive and manage* a terva workspace: run turns, manage sessions, and
(additively) manage models, trust, lore, extensions, and templates. It is the
wire behind [`terva web`](web.md), and the substrate a future management plane
would use to command a fleet of terva instances.

It is the third of terva's three home-grown protocols, and deliberately shares
their shape:

| Protocol | Axis | Doc |
|---|---|---|
| **connproto** | host ↔ chat connector (Telegram, Discord, external) | [connectors.md](connectors.md) |
| **extproto** | host ↔ extension (subprocess, JSON-RPC) | [extensions.md](extensions.md) |
| **ctrlproto** | frontend ↔ workspace (drive & manage terva) | this doc |

The code lives in `packages/agent/ctrlproto` (always built, carrier-agnostic).
For the design rationale see the proposal:
`docs/proposals/control-plane-protocol.md`.

> **Status.** Out-of-process *programmatic* control **is available**. Three
> shipped commands are ctrlproto clients of a running terva: `terva attach`
> (`attach_mode.go`), `terva ctl` (`ctlcmd.go`) and `terva ext config`
> (`extconfigcmd.go`). They dial through `ctrlproto/ctrlclient` over the
> WebSocket carrier, over TCP **or a unix socket**, and authenticate with a token.
> `ctrlclient` is deliberately connection-count-agnostic and rendering-free, so
> a fleet or orchestration frontend can hold N of them.
>
> Still **not** built: the **stdio/pipe carrier** (a client connects to a
> daemon; it cannot `spawn` one and pipe it) and the **extension-tunnel
> carrier**. One daemon still serves one workspace; what exists above that is
> `terva serve`, a supervisor that proxies each signed-in person to their own
> daemon ([serve.md](serve.md)), and the fleet hub ([fleet.md](fleet.md)). The
> relay is design-of-record only. See
> [Carriers & current state](#carriers--current-state).
>
> **Authorization is all-or-nothing today.** Group negotiation gates which
> methods a client may *call*, but a valid token grants whatever groups that
> client declares, `control` (trust, restart, approval mode) included.
> Per-group *authority* gating is designed and unimplemented, and it is the
> prerequisite for handing a token to anything less trusted than yourself. See
> [Security & authority](#security--authority).

## Interface-first, wire-second

The artifact that matters is a **Go interface**, `ctrlproto.WorkspaceService`:
"everything a frontend needs to drive and manage terva." The wire (`Frame` +
`Encode`/`Decode`) is *one serialization* of that interface; `ServeConn` adapts
any frame carrier onto a `WorkspaceService`.

This is why "migrate the TUI onto the control plane" does not re-introduce a
serialization cost: the TUI would bind the interface **in-process** (direct
method calls, no JSON), while web/stdio/extension clients use the wire
serialization of the *same* interface. Driving the TUI through the interface is
the protocol's **completeness test**, not a performance regression.

The wire is intentionally the connproto/extproto meta-architecture, with a
richer, non-chat vocabulary: a wire spec, an SDK-style interface, pluggable
carriers, capability negotiation, and id-correlated commands beside
uncorrelated streamed events.

### Optional controllers and the forwarder's completeness

Capability verbs beyond the base `WorkspaceService` hang off **optional
controller interfaces** (`CardsController`, `BackgroundsController`,
`CastController`, `NoteController`, `UserController`, …) which `ServeConn`
type-asserts at dispatch and answers `unsupported` for when a carrier does not
implement them. Two things implement these: the real daemon-side `Workspace`,
and `ctrlclient.Service`, the **wire-client forwarder** that lets a Go client
(the TUI, `terva attach`) drive a *remote* daemon through the same interface,
turning each call into a frame.

The forwarder does not implement every controller. The Stage/play-immersion
controllers, meaning **cast, author's note, user persona, `turn.continue` and
replay**, are **web-only today**: no Go client drives them, so the forwarder deliberately
omits them (a future "TUI Stage" would add the relevant ones, cast most
plausibly, if it rides the swarm-spawn machinery). Which controllers the
forwarder serves is therefore a real decision, not an accident, and
[`forwarder_complete_test.go`](../packages/agent/ctrlproto/ctrlclient/forwarder_complete_test.go)
enforces it: it reads every `*Controller` interface from source and requires
each to be in exactly one bucket: **forwarded** (carrying the compile-time
`var _ ctrlproto.XController = (*Service)(nil)` assertion, which itself proves
the implementation) or on the test's **`notForwarded` allow-list with a
reason**. A newly-added controller fails the test until its author categorizes
it, which closes the silent gap where a forwarded-but-unasserted method, or a
never-forwarded one, would simply `unknown`/404 from a Go client with nothing
flagging it.

## Carriers & current state

The same `WorkspaceService` is bound to different transports:

| Carrier | Client | Status |
|---|---|---|
| **in-process** | the TUI / any embedding host, with direct interface calls and no serialization | **shipped, the only TUI backend**: the TUI binds `Workspace` through the `modes.Carrier` seam (PR #14; the legacy direct driver has since been removed, `--tui-legacy` is a deprecated no-op). The `AgentFor` crutch is **gone** (remediation plan 4.1, complete; see `modes/carrier.go`): the TUI holds no `*core.Agent`, and its whole control path is ctrlproto: prompt dispatch, the event stream, approvals/asks, transcript rendering, `/context`, `/permissions`, `/settings`, `/clear`, `/model`, login, side chat. Honest caveat: file-based session fork/tree/export stays local (out of wire scope v1) |
| **WebSocket** | [`terva web`](web.md) (browser-native), and the out-of-process Go clients `terva attach` / `terva ctl` / `terva ext config` via `ctrlclient`. Bidirectional, streaming; dialable over TCP or a unix socket | **shipped** |
| **stdio** | a CLI, scripts, or a fleet controller (one agent per child) | designed, **not built** |
| **ext-tunnel** | extensions, over extproto (the `chat_open`/`chat`/`chat_close` envelope trick connproto already uses) | designed, **not built** |

Adding a carrier is a binding, not new protocol work.

## Method groups

The surface is split into eight **capability-negotiated groups** with different
rates of change and audiences. A client declares which groups it speaks in its
hello; a minimal client (the mobile PWA) negotiates only the first two.

| Group | Carries | Authority |
|---|---|---|
| **conversation** | the event stream (out) + turn commands: prompt, queue, cancel, compact, clear, the transcript-revision verbs (edit/delete/retry/swipe), approve, answer, subscribe, plus the directed-authorship verbs (`post.line`, `direct.turn`, `turn.advance`) and variant cleanup, which mutate a turn or run one | frontend-driving |
| **session** | session lifecycle (list/create/resume/fork/rename/delete/archive/restore/export), usage (incl. snapshots and reset credits), context breakdown + tree nodes, side chat, surfaces, i18n catalog, the workspace file listing, the read-only provider-credential view, and the model-backed advisory verbs (suggest, the doctors, next scene, realize) | frontend-driving |
| **control** | host-reconfiguring management: models (incl. per-model overrides and defaults), trust, restart, reset-credit redemption, the content library (cards, personas, user personas, backgrounds, groups, Worlds), World lore and settings, plus (future) prompt/system overrides, templates, jail | **categorically higher**; see [Security & authority](#security--authority) |
| **auth** | MODEL-PROVIDER credential mutation: establish, repair, and revoke the credential terva uses to reach Anthropic / OpenAI / Kimi, plus forgetting a named endpoint | **categorically higher, and separate from control**; see below. **Optional**: off the base server hello; `terva web` advertises it only under `--web-allow-login`, and never on an unauthenticated listener |
| **secrets** | terva's **at-rest** encryption posture (what is sealed, what is still plaintext, which components hold a key) and the secret store's grant model | **categorically higher, and separate from auth**; see below. **Optional**: off the base server hello; `terva web` advertises it only under `--web-allow-secrets`, and never on an unauthenticated listener |
| **replay** | a recorded session's transport (`replay.control` / `replay.state`) and its `replay_state` broadcast | frontend-driving, but **optional**: it is off the base server hello, so only a carrier backing a `ReplayController` advertises it, so a client that negotiates it is guaranteed the group is served |
| **talkoot** | persistent agent teams: list, read, create, and edit a talkoot, post to it, page its room, pause and resume it, and the room's own address `#talkoot:<id>` | frontend-driving, and **optional**: off the base server hello, and `terva web` advertises it while `talkoot_enabled` is set. The verbs that change or wake a team also need the `steer` capability |
| **tenants** | the ENVIRONMENTS on a multi-tenant host (`terva serve`): who is enrolled, who is running, who is suspended, and who was refused one | **the operator's, and served by no workspace carrier at all**; see below |

`tenants` is the one group **nothing on this page serves**, and the absence is
the design. A `terva serve` supervisor proxies every tenant's connection to that
tenant's own workspace daemon; if it also served `tenants.*` on that connection
and merely *checked* for an admin role, tenant→admin escalation would be one bug
away, in the busiest code on the box. So the proxy carries an allowlist of
forwardable groups that this one is not on, there is **no dispatch entry** for
these verbs, and the supervisor answers them on its own connection with its own
loop. A tenant naming `tenants.list` gets `unknown method` from a daemon that
genuinely has none. Refusal is a check; non-existence is a boundary.

`auth` is its own group rather than a corner of `control` because **the group is
the unit of authority gating**. An extension granted `control` can switch models
and edit lore; it must not thereby be able to replace your Anthropic token.
Reading credential state grants no authority and is not here: `auth.providers`
sits in `session`, and nothing on this wire ever hands a secret back out.

Keeping the groups separable is what lets one protocol serve a focused mobile
client, a full desktop control panel, and a fleet controller without any of them
implementing surface they don't use.

### Three gates, and why the third exists

A command frame passes three checks before it reaches a handler, each answering
a different question:

1. **Group**: is this surface one the client negotiated? Refused with
   `unsupported`.
2. **Capability** (`WithAuthority`): may this caller *cause* this class of
   effect, meaning read, write, spend or steer? Refused with `forbidden`.
3. **Method set** (`WithMethods`): was this caller provisioned for this exact
   verb? Refused with `forbidden`.

The first two are the general mechanism and the third is deliberately not: it
names individuals, where a group is a surface and a capability is a class.

It exists because the first two provably cannot express an embedded consumer
that needs **one** spending verb and no others. `prompt` is `CapWrite|CapSpend`,
and so are `suggest.next_step`, `sidechat.ask` and `sessions.doctor`; a mask
admitting the first admits all of them, and the minimum such a consumer can hold
is the full set. Groups do not help either. All four live in `conversation` and
`session`, which it must negotiate to work at all. `suggest.next_step` is the
sharpest case, because it fires on its own while a user is idle.

Nothing advertises the restriction, and nothing can: negotiation is per group.
A restricted caller negotiates the whole group and then finds individual verbs
refused, which is how an unwired optional controller already behaves.

The default is permissive. A carrier that passes nothing serves everything the
first two gates allow, so the gate is additive and no existing client changes.
`terva web --web-methods` is the only thing that turns it on today, and it is
meant for a headless daemon driven by one known program, never a listener a
person drives by hand.

## The wire

### Frame envelope

One JSON object per message (a WebSocket message boundary; LF-delimited on a
stream carrier). A frame is a discriminated union over `kind`:

| `kind` | Direction | Purpose | Populated fields |
|---|---|---|---|
| `hello` | both, once | capability handshake | `hello` |
| `cmd` | client → server | a command | `id`, `sess?`, `method`, `params?` |
| `resp` | server → client | the response to a `cmd` | `id`, then exactly one of `result` / `error` |
| `event` | server → client | a streamed, uncorrelated event | `sess`, `event` |

`id` (a `uint64`) correlates a `cmd` with its `resp`; it is absent on events and
hellos. `sess` addresses the session a frame concerns, and **addressing rides
the envelope from day one**, so a mobile-subset client ("I speak conversation +
session for *this* session") and a future fleet controller ("I address N
agents") need no reframe. An empty `sess` means the workspace's default session.

### Handshake & capability negotiation

The client sends its hello first; the server replies with its own. The
**contract** is the intersection of the two: the groups and features both
sides speak, at `min(protocol)`:

```jsonc
// client → server
{"kind":"hello","hello":{
  "role":"client","protocol":1,"agent":"terva-web","version":"0.115.1",
  "groups":["conversation","session","control"],
  "features":["images","resolve-events"]}}

// server → client
{"kind":"hello","hello":{
  "role":"server","protocol":1,"agent":"terva","version":"0.115.1",
  "groups":["conversation","session","control"],
  "features":["images","resolve-events"],
  "locale":"en"}}
```

New capabilities land as **additive feature strings**, not protocol bumps, so an
old client simply never uses a feature a newer host advertises. `Protocol` bumps
only on a breaking envelope change, which negotiation is designed to avoid.

| Feature | Meaning |
|---|---|
| `images` | inbound image attachments on `prompt` |
| `image-data` | outbound image payloads: image blocks in snapshots and message / tool-result events keep raw `data` alongside `mime_type`+`bytes`, so the client renders real pixels. Without it the carrier strips `data` at the connection boundary (size-only blocks; inlined payloads are opt-in, not a default). In-process carriers bypass serialization and always see the full form |
| `history-window` | windowed snapshots: `Snapshot.messages` carries the last 80 messages rather than all of them, plus the `epoch`/`base`/`total` it was cut at, and the client pages backward with `conversation.history`. Cut at the connection boundary per contract, next to where `image-data` is stripped, so a client that does not negotiate it receives the whole transcript exactly as before, so there is no flag day. Worth having because a snapshot rides every `subscribe` **and the end of every turn**: free in-process (slices are shared), the entire conversation again over a phone's WebSocket. `(epoch, index)` is a message's stable identity, and `epoch` bumps only on a wholesale replace (compact, `/clear`), never on an append, so a windowed client MERGES a snapshot into what it holds instead of rebuilding, and treats a new epoch as the signal to rebuild |
| `resolve-events` | the `permission_resolved` / `ask_resolved` multi-client dismissal events |
| `context-tree` | `context.get` carries the hierarchical `ContextBreakdown.Tree` (section/turn/message outline), lazily expanded with `context.node`. A client that doesn't see it falls back to the flat message list |
| `restart` | the daemon will serve `control.restart` (advertised only under `--allow-restart`; `--web-allow-restart` is an accepted alias) |
| `stage` | the daemon serves the Stage immersive chat/play app at `/stage/` (advertised under `--web-stage` or the `web_stage` config knob); the web app switcher reads it to list Stage. See [web.md](web.md#stage-the-immersive-chatplay-surface) |
| `fleet-hub` | the daemon is a fleet hub (`--fleet-addr`), so every session ID it lists carries an origin. It gates no verb. The web app switcher reads it to leave out the Talkoot app, which a hub does not serve yet. See [fleet.md](fleet.md) |
| `operator-panel` | this person may open the operator panel at `/supervisor`. Only the supervisor under `terva serve` adds it, for a person whose grant includes the `tenants` group, and it strips one a tenant's daemon claims. The `tenants` group itself never reaches a tenant connection. See [serve.md](serve.md#the-operator-panel) |

The server also advertises its active UI language (`locale`, BCP-47) so a client
can fetch the matching string catalog (`i18n.catalog`); server-originated display
text on the wire is already localized to it.

### Commands

Every command is a `cmd` frame; the server answers with a `resp` (a bare ok, a
`result` payload, or an `error`). `sess` rides the envelope, not the params.

**conversation**

| Method | Params | Effect |
|---|---|---|
| `prompt` | `{text, images?}` | start a turn; returns when *accepted*, progress streams to subscribers (`busy` → `error`) |
| `queue` | `{text, source?}` | enqueue for the next safe boundary of the running turn (the interject / multi-device story); `source` names the writer of a text that no person typed, see [The source of a queued message](#the-source-of-a-queued-message) |
| `queue.set` | `{texts, sources?}` | replace the whole pending queue (edit/cancel queued messages); empty clears; `sources` says which entries stay, see [The source of a queued message](#the-source-of-a-queued-message) |
| `queue.send` | `{index, text?, all?}` | deliver queued messages now: stop the active turn and start the next one on the entry at `index` (from zero), or on the whole queue with `all`. The stopped turn's prompt stays in the transcript, and the entries that were not sent stay queued until the boundary after the new turn's first model call. `text` is the text the client saw at `index`, and a queue that holds another text there answers `conflict` and changes nothing. With no active turn the new turn starts at once, and a running compaction finishes first. A `cancel` that arrives before the stopped turn has ended gives up the send, and the queue then goes as it does on every interrupt |
| `cancel` | — | interrupt the active turn; no-op when idle |
| `compact` | — | summarize + replace the transcript; clients get a fresh snapshot |
| `clear` | — | wipe the transcript (no summary), same session |
| `message.edit` | `{epoch, index, text}` | replace the message at `index` with same-role text (edit in place); epoch-guarded, answering `conflict` if the transcript shifted under the client |
| `message.delete` | `{epoch, index}` | remove the message at `index` (later messages shift down); epoch-guarded |
| `turn.retry` | `{epoch, guidance?, ignore_prior?}` | regenerate the last response, keeping the current one as a swipeable take; starts a turn (`busy` if one is already running). `guidance` steers that one generation ("shorter", "have her refuse instead") and the daemon shows the model the take being replaced unless `ignore_prior` says not to; omit it and the verb behaves exactly as before. The guidance rides a request-scoped cue and is never persisted: a regenerate's takes all share the prefix they were generated from, so writing it into that prefix would put it in front of takes that never saw it |
| `turn.swipe` | `{epoch, variant}` | make take `variant` of the tail span active, swiping among a regenerated turn's alternatives or a card's pre-seeded greetings; epoch-guarded |
| `turn.continue` | `{epoch}` | extend the trailing assistant message as a provider prefill: the merged text replaces it in place (a replace amend), not a new message. Optional (a `ContinueController`): `unsupported` where unserved, `bad request` when there is no trailing assistant or the provider can't continue a prefill (only Anthropic today; `SessionInfo.supports_continue` advertises it). Starts a turn (`busy` if one runs) |
| `turn.resume` | `{epoch}` | run the agent loop against the transcript as it stands, for a session whose last turn died without producing a reply. It appends nothing (unlike `prompt`) and discards nothing (unlike `turn.retry`): the work is already recorded and only the next request is missing. The daemon routes on the transcript's shape rather than making the client name it. A trailing prompt or a trailing tool-results message runs an ordinary turn on any provider, while a reply the provider cut short (`WireMessage.incomplete`) is extended as a prefill and so needs a provider that can continue one. On the base service for that reason, not behind a controller. Epoch-guarded; starts a turn (`busy` if one runs); bad request when the session is not stuck, or when the cut-short shape meets a provider that cannot continue a prefill |
| `approve` | `{call_id, decision}` | resolve a `permission_request` (first client wins) |
| `answer` | `{ask_id, answer}` | resolve an `ask_request` (first client wins) |
| `post.line` | `{actor?, text}` | commit an APPROVED directed line into the transcript: the "post" half of Stage's suggest → review → edit → post loop. Appends an assistant message attributed to `actor` (empty posts a narrator beat) and **never runs the model**: the text was drafted and approved already, so the daemon only appends, persists, and broadcasts. Optional (a `DirectController`); `CodeBusy` while a turn is in flight, bad request on empty text |
| `direct.turn` | `{text}` | run ONE turn steered by an out-of-character direction: the "apply-as-direction" disposition. Unlike `post.line` this DOES run the model: the direction rides the transcript as a visible `[Direction]` message (the convention `cast.speak` uses) and the model writes the next beat following it. Chat or play; optional (a `DirectController`); `CodeBusy` while a turn runs |
| `turn.advance` | — | run one turn on the transcript exactly as it stands, which is Stage's "▶ Advance". No params: the point is that nothing is injected. It differs from `direct.turn` in what it PERSISTS (advance writes only the model's reply; its stage cue is request-scoped), and from `turn.continue` in what it PRODUCES (continue extends the trailing assistant in place on Anthropic only, advance writes the next beat as a new message on every provider). The natural next step after a run of `post.line` calls. Optional (a `DirectController`) |
| `variants.prune` | `{epoch, index}` | collapse the message-scoped variant at `index` to its active take and close the position (prune-to-latest): the swipe marker goes away and the other takes stop being switchable. Epoch-guarded like the other revision verbs; bad request when `index` has no variants. Optional (a `VariantsController`) |
| `variants.drop` | `{epoch, index, variant}` | remove ONE take from the variant at `index`, keeping the rest swipeable; the position closes when a single take remains. Same epoch semantics; bad request when `index` has no variants or `variant` is out of range. Optional (a `VariantsController`) |
| `subscribe` | — | stream events for `sess`; the server sends a `snapshot` first |
| `unsubscribe` | — | stop the stream |

**session**

| Method | Params → Result | Effect |
|---|---|---|
| `sessions.list` | → `{sessions:[SessionInfo]}` | list sessions, newest activity first. A live row carries `live`, `busy` when a turn is in flight, and `waiting` when it waits on a person: `approval` for a tool call, `question` for a question set. An approval wins when both are open. A client that is not subscribed to a session reads its waiting state here, because it hears neither request |
| `sessions.create` | `{…CreateOpts}` → `{session}` | mint a session. `CreateOpts` carries title/provider/model/persona and the immersive spec: `experience` (`chat`/`play`), `card`, `cast`, `greeting` and `background`, all persisted to session meta so a restart re-materializes what the session was. It cannot make a recruiter session, which `talkoot.recruit` does. A session's `info` carries `recruit` when it is one |
| `sessions.resume` | → `{session}` | load a persisted transcript |
| `sessions.fork` | `{from_index}` → `{session}` | branch the frame's session at `from_index` into a NEW parent-linked child: it keeps messages `0..from_index` and diverges after; the parent is untouched (the wire story for `session.BranchSession`) |
| `sessions.rename` | `{title}` | set the display nickname |
| `sessions.generate_title` | → `{title}` | regenerate the title from the transcript with a one-shot model call: the on-demand sibling of the automatic `auto_title` pass, and the backfill for old untitled sessions. **BLOCKS on the model** (the same synchronous posture as `compact`), and an explicit request overwrites whatever title exists, manual renames included. The caller updates its own row from the result; a live session's other clients converge via `session_updated` |
| `sessions.delete` | — | remove a session + transcript |
| `sessions.archive` | → `{ArchivedSessionInfo}` | compress the transcript into the directory's archive: the session leaves every listing without leaving the disk, the third thing you can do to one, between keeping it in the picker forever and destroying it. The session is closed first if it is live. Optional (a `SessionArchiveController`): a replay carrier has no directory to move anything into and answers `unsupported` |
| `sessions.archived` | → `{sessions:[ArchivedSessionInfo]}` | what is in this directory's archive, newest first. Rows carry the same descriptive fields a live one does (title, model, message count, preview) because an archive of opaque ids is one nobody restores from; `bytes`/`original` are the two facts that exist only once archived. Read-only |
| `sessions.restore` | `{id}` → `{SessionInfo}` | decompress an archived transcript back into the sessions directory, where every listing sees it again. The id travels in **params, not the frame's `sess`**: `sess` is a live handle that subscriptions and turn routing key on, and an id resolving to no live session has no business being addressed as one |
| `sessions.discard_draft` | — | reclaim an unpromoted draft the moment the user navigates away without sending. A fresh Stage chat defers its greeting, so a character opened only for preview stays a meta-only draft. Closes its live session (and any extension subprocesses it holds) rather than waiting for shutdown or the next boot-prune. A guarded **no-op** on anything that is not an unpromoted draft, so it can never discard real work. Optional (a `DraftController`) |
| `sessions.state` | → `{composer?:ComposerDraft}` | the session's durable **client** state, which the daemon keeps beside the transcript at `<session>.state.json`. Today one tenant reaches a client: `composer`, the message the user typed and did not send. The file also holds a record of the daemon's own, `swarm_batch`, which names the sub-agents that have not reported, and no verb returns it. Serving it here rather than in each front end is what makes it ONE draft: the TUI and the web panel see the same unsent text instead of each keeping a private copy. A session with no state file is not an error, it is an empty result. Read-only; optional (a `SessionStateController`) |
| `sessions.set_composer` | `{text, source?}` | write the composer tenant, leaving every other tenant untouched. Blank `text` **clears** it. `source` is `user` (the default) or `suggestion`, and it decides how the text comes back: the user's own words are restored into the composer, the model's are offered as a ghost to accept. A draft over the 64 KiB cap is **refused**, so nothing is written, so a client can say the draft was not kept rather than store a prefix of it that looks whole. There is deliberately no `sessions.set_state`: a whole-document setter lets a client that names only the tenants it knows delete the ones it does not |
| `sessions.export` | `{format?}` → `{SessionExport}` | serialize the session for something outside terva. `markdown` (the default) renders the played scene as a readable story: YAML front matter, each turn under its speaker, lossy on purpose: no tool calls, no reasoning, no unchosen variants. `tervasession` is the lossless raw-JSONL round-trip. One verb with a format discriminator rather than a verb per format, matching `cards.export`: different audiences for the same act, not different acts. Unknown formats are refused rather than defaulted. Optional (an `ExportController`) |
| `usage.get` | → `{usage}` | cumulative tokens / cost |
| `status.get` | → `{text, details?}` | what the `terva_status` tool reports for the session, read with no model call. The daemon runs the session's own tool and returns its result whole: `text` is what the model reads, and `details` holds the structured figures, such as `cumulative`, `delegated`, `delegated_in_flight`, `sub_agents_at_work` and `spend_by_route`. A program that drives a daemon with no person attached reads a session's spend and its sub-agents through it. A session that is not live, or one with no `terva_status` tool, is an error. |
| `usage.snapshot` | `{refresh?}` → `{usage}` | the provider's usage windows / credits; `refresh` pulls from the provider's usage endpoint and blocks on the fetch |
| `usage.resets.list` | → `{supported, resets?}` | the consumable usage-reset credits and their status, read-only (redeeming one is `usage.resets.consume`, in **control**) |
| `context.get` | → `{breakdown}` | the `/context` size view (prompt, tools, ext context, transcript vs window), plus `breakdown.cache`, the prompt-cache reading in provider-counted tokens: session and last-request hit rate, what caching saved (signed), and a per-request tail. Absent from a server that predates it, so key off presence, not zeroes |
| `context.node` | `{id, op?}` → `{node}` | resolve one context-tree node by its opaque id: expand it a level deep, or run a node-named reveal (feature `context-tree`) |
| `conversation.history` | `{before, limit?, epoch?}` → `{epoch, base, total, messages}` | page BACKWARD through the live transcript, the part a windowed snapshot (feature `history-window`) did not carry. `before` is the client's current `base`, so paging up is "give me what is above what I have"; `base: 0` in the reply means it has reached the top. Served from memory (the effective transcript is in the agent). `epoch` is the snapshot's `epoch`: a stale one gets `conflict`, because an index only names a message within the transcript it was taken from, and a compaction replaces that transcript. Distinct from `conversation.reveal`, which goes BEHIND a compaction to turns the model no longer has |
| `conversation.reveal` | `{ordinal}` → `{ordinal, prev_ordinal, total, messages}` | the turns a compaction summarized away, so the scrollback can keep them above the divider instead of losing them. `ordinal` is 0-based among the session's checkpoints; negative means the latest. The span EXCLUDES the tail the checkpoint kept, so it never overlaps the live transcript: a client prepends it, and never merges. Follow `prev_ordinal` to walk further back (`-1` = the beginning). `CodeNotFound` for an ephemeral session (no file to read). Read-only; in **session** because it grants no authority: it is the same transcript a subscriber already streams, only older |
| `sidechat.open` | → `{id}` | freeze a snapshot of the session for an off-transcript side chat (the `/btw` overlay) |
| `sidechat.ask` | `{id, prior?, question}` → `{text}` | one tool-less completion against the frozen snapshot; the client carries the prior turns, so the daemon holds no per-turn state |
| `sidechat.close` | `{id}` | release the snapshot (closing an unknown id is not an error) |
| `surfaces.list` | → `{surfaces}` | auxiliary panes (context, usage, extension panels) |
| `surface.get` | `{id}` → `{surface}` | one pane's content. A `settings` item is an `enum` or a `bool`. An `enum` may carry `input {min, max, unit?}`: its options are then suggestions, and a client may also take a typed whole number from `min` to `max`. A client that ignores `input` shows the options alone, and the setter validates every value |
| `surface.action` | `{id, action, args?}` | act on a pane (e.g. forward a keypress; `extensions`/`mcp` `toggle` takes `{name, enabled, scope: global\|project}`; `tasks` takes `spawn {task, model?, provider?, persona?}` / `stop`/`remove`/`resume` `{id}` / `send {id, text}` / `model {id, model, provider?, reasoning?}` (restarts the agent on that model; an empty provider or reasoning keeps the agent's own); actions return no payload, so a spawned agent's id arrives via the next `tasks` fetch) |
| `tools.display` | → `{tools}` | the rendering hints the session's extensions declared for their own tools (`register_tool display`), keyed by tool name. Each is `{subject?, body?, redact?}`: a template over the call's top-level argument keys written as `{key}`, a renderer name from the closed set `text`/`json`/`diff`/`table`, and argument keys the card masks. **Data, never code**: a client substitutes the template as text and picks a renderer it already has, so an extension can never supply rendering code that runs in the browser. Only tools that declared a hint appear, so `{}` is the usual answer and means every card renders generically. Fetched once per connect rather than carried per call: the hint belongs to the tool, not to the call, and a fix to one applies to cards already on screen. A replay serves nothing here (no extensions run). Read-only, presentation-only, and safely ignored by any client that does not know it |
| `i18n.catalog` | `{lang?}` → `{catalog}` | the effective web string catalog (session-independent) |
| `files.list` | `{dir?, recursive?, respect_gitignore?}` → `{files, truncated?}` | workspace files for a client's @-file picker, walked daemon-side under the working directory with the picker's usual semantics (gitignore filtering, `.git` pruning, entry/depth caps). `dir` selects a subdirectory in flat mode (`""` = the cwd; `..` escapes are rejected) and is ignored when `recursive` is set, because a recursive listing always covers the whole tree. `truncated` reports a walk that stopped at the caps: still usable, just not exhaustive. Session-independent |
| `auth.providers` | → `{providers, can_login?}` | the workspace's **model-provider** credential state: who terva can log into, who it is logged into, and how, plus each provider's offered methods, an OAuth token's expiry and whether it has expired, and setup notes for providers terva stores no credential for at all. **Nothing it returns is a secret**: not a key, not a token, not a prefix of either; it is built to be safe on a screen someone else can see. In **session** rather than **control** because it grants no authority: a client that can read your transcripts already learns which provider you use from the first usage event. `can_login` reports whether this daemon serves the `auth` group, so a pane knows whether to offer a way in or only report what it finds. Not the panel's own bearer-token login, which answers "may YOU talk to this daemon"; this answers "may this daemon talk to Anthropic". Session-independent |
| `suggest.reply` | `{note?, history?, target?, target_name?, target_voice?, target_card?, provider?, model?}` → `{draft}` | draft the player's next message in their voice from the session transcript and user persona: a composer aid that **never touches the transcript** (the user still sends it). `history` carries the prior Note→Draft rounds so the daemon holds no per-request state. `target` selects whose line to draft: `""`/`user` fills the composer, while `actor` (in a named character's voice) and `narrator` produce a line meant to be committed with `post.line` rather than typed. `target_card` voices a library card instead of a typed walk-on, superseding `target_voice`. Optional (a `SuggestController`) |
| `suggest.next_step` | `{on_demand?}` → `{line}` | one ephemeral completion on the session's own prefix, offering a single line the user might type next while they sit idle. **Records nothing**, neither the ask nor the answer, in memory or on disk, and the answer reaches the calling client alone, so unlike `shell.result` it arms nothing for a later turn. Reasoning is turned off explicitly, which is what makes the small output cap safe rather than a cap the model spends thinking. The exception is a wire whose thinking settings are part of the cached prompt, as on Anthropic. There an aligned call sends the reasoning level of the session's last turn, because any other level misses the cache, and the cap rises to 4,096 tokens. On a Claude model that thinks to a fixed budget, the client raises the cap further, to that level's budget plus 1,024 tokens. An empty `line` is an ordinary answer, not a failure. `on_demand` says the user ASKED for the suggestion (the TUI's `/nextstep`) rather than terva volunteering it while they sat idle: it selects a prompt variant, because the idle framing tells the model as a fact that the user "has not asked you for anything", which on that path is false. Omitting it means the original caller, the idle trigger. An unasked call runs only where it reads the conversation's cached prefix: the session has dispatched a turn to the same model, and the tool ban keeps that cache on this connection, which today means an Anthropic client, or an OpenAI-format client serving a model other than Claude. Elsewhere it returns an empty `line` and calls no model. An asked call runs on every provider. Optional (a `NextStepController`) |
| `sessions.doctor` | `{decisions?, focus?, promote?, provider?, model?}` → `{proposals, note?}` | run the session doctor (the Dramaturgi persona) over a live immersive session, returning **typed** proposals (`lore_entry`, `open_thread`, `cast_promotion`, `scene_state`, `lore_retire`, `scene_break`), each of which applies through a verb that already exists, so nothing is applied unless the author accepts it. `decisions` carries the verdicts on a prior round (empty on the first pass) so the doctor can revise or withdraw in light of a decline reason. `focus` narrows the run to what one message establishes; `promote` drafts exactly one cast promotion for a named walk-on; the two are mutually exclusive. Optional (a `DoctorController`) |
| `sessions.next_scene` | `{commit?, title?, summary?, opening?, world?, provider?, model?}` → `{title?, summary?, opening?, note?, session?, world_id?, world_name?}` | start the next scene of a played session. **Two phases, one verb**: `commit:false` (the default) PROPOSES a draft title, story-so-far recap, and cold-open beat with one bounded model call and creates nothing; `commit:true` CREATES the scene from those fields as the author edited them and spends nothing. The new session carries this one's live World state (roster, lore including the pinned scene-state card, coordination, backdrop, user persona), with the recap as always-on lore and the cold open standing in for the card greeting. `world_id` empty on a propose means the scenes would be grouped by nothing unless the author names one, which is what `world` on the commit is for. Optional (a `DoctorController`) |
| `sessions.realize` | `{commit?, proposal?, provider?, model?}` → `{proposal?, session?}` | turn a cartographer conversation into a playable world. The `next_scene` shape: PROPOSE re-reads the converged planning chat with one bounded Kartoittaja call and returns the finished structure (World, protagonist, NPC roster, lore, cold open) plus an attribution ledger of what the author gave versus what the model invented, creating nothing; COMMIT imports the roster as cards and seeds a play session with the protagonist as the bound **user persona** (not a roster card) and the cold open standing in for the greeting, spending nothing. A commit does not persist a library World; that stays the explicit `worlds.save` act. Optional (a `DoctorController`) |
| `workflows.list` | → `{runs:[WorkflowRunInfo]}` | every workflow run on the host, newest first: status (`incomplete`\|`running`\|`crashed`\|`done`\|`failed`, the first two earned by the heartbeat a running process restamps on its record), completed-of-total agents, in-flight count, cost, and whether resuming would replay real work (a `running` run is not resumable; a `failed` one can be). Session-independent; optional, served only by a `WorkflowsController` |
| `workflows.get` | `{id}` → `{run, script?, args?, results?}` | one run opened: the record, **the script as it ran** (recorded at launch, not re-read from disk), and each journaled result with its label and byte size. The id is path-validated, because it names a directory under the run root and arrives from a network client |
| `timers.list` | → `{timers:[TimerInfo], problem?}` | the daemon's timers, the soonest first. Each row carries the owner, the id, a label, the schedule as text (`every 15m`, `weekdays 07:30`), `recurs` for a schedule that fires more than one time, `next`, `last_fired`, and a `problem` when the timer waits on something, such as an owner that this daemon does not run. The top-level `problem` says why no timer can fire: a second daemon in the same directory, or a timers file that does not read or write. Read-only. An owner inside the daemon sets and cancels its timers, and no verb does. Session-independent; optional, served only by a `TimersController`. See [the timer service](scheduled-jobs.md#the-daemons-timer-service) |
| `goal.start` | `{objective, ticket?, check?, check_timeout?, max_time?, max_cost_usd?}` → `{goal:GoalView}` | start a goal on the session: terva re-prompts it after each turn until the goal is met, the model reports it is blocked, or a budget runs out. `check` is a command, or `@name` for a `goal_checks` preset in the user configuration; without it the goal ends on the model's own claim. `ticket` is a ticket ID or a unique prefix, with `objective` empty: the objective comes from the ticket, terva seeds a task for each unchecked criterion, and the goal is met when every criterion is checked and, with `check`, the check passes. A ticket with no unchecked criteria answers `bad_request`. The durations are Go duration text such as `20m`. `check_timeout` defaults to `goal_check_timeout` or `10m`, and `max_time` to `8h`. Write and spend. A session that a talkoot drives and a swarm sub-agent's session answer `forbidden`, even for a caller with steer, because a goal needs a person at each turn. A session that has an open goal answers `conflict`. Optional, served only by a `GoalController`. See [goals](goals.md) |
| `goal.stop` | → `{goal:GoalView}` | end the open goal as stopped. It cancels the goal's running turn, check, or wait. A turn that runs while the goal is paused belongs to a person and goes on. Write |
| `goal.resume` | → `{goal:GoalView}` | resume a paused goal. The resumed goal starts the nudge ladder again at rung 1. A goal whose wall clock or cost cap ran out while it was paused ends, and the call answers `conflict` with the reason and the ended goal. Write and spend, refused as `goal.start` is |
| `goal.get` | → `{goal:GoalView\|null}` | the session's goal, or `null` when it never had one. A session that is not loaded answers `null`, and its goal comes back paused once the session loads. Read-only |
| `shared.list` | → `{files:[SharedFileEntry]}` | the files this session's agent handed to the user with `share_file`, newest first: the record the transcript already carries (id, name, kind, mime, size, caption, expiry) plus `path`, where the bytes sit on the **daemon's** disk. A session that shared nothing returns an empty list, not an error. `path` is host-local and is what lets a client on the daemon's own machine open the file in a system viewer or put a real path on the clipboard; a client elsewhere must ignore it and `shared.fetch` instead, because a path from another machine names nothing it can reach. Optional (a `SharedFilesController`) |
| `shared.fetch` | `{id}` → `{id, name, mime?, data?}` | one shared file's bytes, so a client can preview it, save it, or hand it to a viewer, and the only way a **remote** client reaches the content at all. Bounded by `MaxSharedFetchBytes` (8 MiB): the store holds files far larger, which are fine to list and fine over the web route's range requests but not fine inlined in a control frame both ends read whole. Past that bound a caller has `path` (same host) or the web `/shared/` route (any host). Read-only, and the id resolves only within the frame's own session |

**control**

| Method | Params | Effect |
|---|---|---|
| `models.list` | → `{models, reasoning_ladders?, providers?}` | models the workspace can switch to. `providers` is every provider this machine can **reach**, in picker order, which is the set `models.add` accepts. It is a superset of the providers named in `models`, and that gap is the only reason it crosses: a provider the user is logged into that has no models yet contributes no row, so a client deriving the list from `models` would drop exactly the provider an add form is most needed for. Deriving it from `auth.providers` is wrong for the opposite reason, since that view is built from the credential store and omits every keyless backend (ollama, the shared `openai-compatible` / `anthropic-compatible` slots, named endpoints) |
| `models.switch` | `{model, provider?}` | switch the model backing `sess`, live, for the next turn (emits `session_updated`); `provider` qualifies ids that exist under several providers |
| `models.favorite` | `{provider, model, on}` | pin/unpin a favorite (persisted to config) |
| `models.hide` | `{provider, model, on}` | hide a model from the pickers, or bring it back (persisted to config). The lowering counterpart to `models.favorite`'s raising, and needed for the same catalogue that made favorites necessary: pinning six models does nothing about the three hundred you still scroll past. It names **one model**, never a rule: the stored form is an ordered pattern list (`hidden_models`, last match wins), and a client that could send patterns would hide hundreds of models in a call that reads like it hides one. The daemon owns that translation, which is also what lets un-hiding rescue a model from a broad pattern the client never knew about. Hiding changes what the pickers **offer** and nothing else: the catalog is untouched, so a hidden model keeps its context window and cost data, a session already running on one carries on, and `models.list` still **sends** it (flagged `hidden`, with `hidden_by` naming the rule) so a client can offer "show hidden" and act on the row |
| `models.reasoning` | `{level}` | set the thinking depth backing `sess`, live, for the next turn, persisted to session meta so a daemon restart brings it back (emits `session_updated`). `level` is a ladder rung as the user types it (`off`, `minimum`, `low`, `medium`, `high`, `maximum`, `max`) or `inherit` (equivalently `""`) to drop the override and follow the global setting again. Raw rather than normalized: `off` and "no override" are different states, and which one a session is in decides whether a later change to the global setting moves it. Stands to the settings `reasoning` control exactly as `models.switch` stands to `models.set_default`: one live session, no config written |
| `models.set_default` | `{provider, model, scope}` | persist a model as the default for **new** sessions. Distinct from `models.switch`, which changes one live session and touches no config: this writes to disk and outlives the daemon, which is why it sits here rather than in **session**. `scope` is `global` (the user's config, the default in every workspace) or `project` (the workspace's project config, which takes effect only while that workspace is trusted) |
| `models.params` | `{provider, model}` → `{provider, model, has_override?, params}` | one model's editable overrides from `models.json` (context window, max tokens, temperature), each spec carrying its key, label, kind hint, rendered default, current override, bounds, and help. **The daemon describes the form and the client renders it**: nothing on the wire names `contextWindow` or `maxTokens`, so a provider that gains a knob costs a daemon change and nothing in either frontend. `has_override` is whether "reset to defaults" would actually do anything. `provider` is required, because the same id can exist under an api-key provider and a subscription one, and editing "the other one" silently is the bug `models.switch`'s qualification already guards. Optional (a `ModelParamsController`) |
| `models.params.set` | `{provider, model, values}` | write the overrides. **Send every field the descriptor listed, not just the changed ones**: a blank value CLEARS that override, so a partial map would be ambiguous: "absent" and "cleared" would look the same, and a client omitting an untouched field would silently wipe it. Values cross as strings and the daemon parses; `""` and `"0"` are different answers, which a typed zero could not express |
| `models.params.reset` | `{provider, model}` | remove the model's `models.json` entry outright, back to inherited defaults |
| `models.add` | `{provider, model, values}` | create a `models.json` entry for a model no lower layer knows about, so a user can reach one the catalog has not shipped yet. Same whole-form rule as `models.params.set`, and the same registry does the parsing, so a refusal names the setting rather than the request. **Separate from `models.params.set` because the guards are inverses**: that method requires the id to resolve, and this one requires that it does not. A create flag on the one method would have to switch off the check that stops an edit landing on the wrong provider's copy of a shared id, which is the check worth keeping. An id that already answers is refused as `bad_request` and the caller is told to edit it instead, rather than `conflict`. Nothing moved under them, they asked for the wrong verb. `provider` must be one the user can actually **reach**, asked of the same `build.LoggedInProviders` predicate both pickers filter on: an entry under a provider with no credential writes correctly and then never appears, which reads as a failed save with nothing to explain it. That refusal is `no_credential`, not `bad_request`, because the remedy is a login and a host with a login flow keys on that code to offer one. There is no `clone_from`, though the interface driving this is a clone: the client seeds its form from another model's `models.params` and sends the resulting values, so naming the source would be a second account the daemon could only disagree with. A client seeds from each spec's `default`, **not** its `value`, because `value` is the `models.json` pin and is empty for any source without an entry, so seeding from it would create a model with no context window |
| `models.refresh` | `{provider?}` → `{providers: [{provider, models, added?, removed?, error?}], cache_error?}` | ask a provider for its model list now, and replace what the catalog and `models-cache.json` hold for it. An empty `provider` asks every provider that the daemon can reach and that has a model list. It ignores the six-hour cache, because the reason to call it is a proxy whose model set changed while the daemon runs. `added` and `removed` compare the provider's catalog rows before and after, so a model that the built-in catalog or `models.json` still holds is not in `removed`. A discovery that fails sets `error` on that row, and the provider keeps the models it had: a failed list is no evidence that the models went away. A `provider` with no model list, or with no credential that reaches it, is `bad_request`. `cache_error` is set when the catalog took the new lists and `models-cache.json` could not be written: the running daemon serves them, and the next launch starts from the old file. On success the daemon broadcasts `surface_updated` for `models`, so every open picker re-reads. It is a write and not a spend: it asks a list endpoint, and no model. Optional (a `ModelsRefreshController`) |
| `models.tiers` | `{provider}` → `{provider, has_override?, rungs}` | one provider's **sub-agent tier ladder**: which model `swarm_spawn`'s `tier: weak` / `medium` / `strong` resolves to today, its display label, any thinking level pinned to the rung, and a `source` of `override` (the operator pinned it) or `built-in` (a family rule found it). **The resolved pick is the payload**, not the override: an empty `swarm_tiers` is the normal case and says nothing about whether the ladder is right. That distinction is not academic: google's medium and strong rungs once resolved to image-generation models while config was empty and every guard passed, and a client rendering only what config held would have shown three blank rungs. Optional (a `ModelTiersController`) |
| `models.tiers.set` | `{provider, rung, model?, reasoning?}` | pin one rung. **One rung per call**, unlike `models.params.set`'s whole-form rule, because a rung is addressed by name, so "absent" cannot be confused with "cleared". Either field may be empty: a rung naming only `reasoning` means *the built-in model for this rung, but think this hard*, which is the cheapest way to build a ladder on a provider whose families terva already knows, and it stops a repeated id drifting from the built-in one. Both empty is a reset. `model` must exist in that provider's catalog, because an unknown id would otherwise resolve to nothing and the sub-agent would quietly inherit the host model |
| `models.tiers.reset` | `{provider, rung?}` | drop one rung's pin, or the provider's whole entry when `rung` is omitted. An entry left with no rungs is removed rather than kept as an empty object, so `has_override` keeps answering "would a reset do anything" |
| `models.default_for` | `{card?, world?}` → `{provider, model, source, max_tokens?, max_tokens_source?, user_persona?, suggest_provider?, suggest_model?, suggest_source?}` | resolve the effective default model for a context, walking **Card → World → Workspace**. The single authority every "what's the default here?" surface consults, so a card's default propagates to the card doctor, the session seed, and any picker's fallback row identically; `source` names the rung that won, letting a card-scoped surface tell "this card has its own" from "inheriting". With neither field it is just the workspace default. `world` is accepted but has no rung yet, reserved so callers need no change the day one exists. With `card`, it also returns the answer room that card's lines get and where it came from: `card` (the card's own cap), `stage` (the `stage_output_caps` default) or `builtin`. `user_persona` is the ref of the saved persona the card's new chats open as, when it names one that still exists. `suggest_model` is the model a Suggest draft uses when the sheet picks none, and `suggest_source` names its pin: `card` (the card's own) or `stage` (the Stage-wide `stage_suggest_model`). All three are empty when Suggest uses the session model. Optional (a `CardModelController`) |
| `cardmodel.set` | `{card, provider?, model?}` | write a card's default model, or **clear it when both are empty** (fall back to the workspace default). A card's default is terva-owned metadata kept outside the card, like a group: a seed for a session started from it, not something stored on the card. Clearing a card that had none is not an error |
| `cardmodel.set_max_tokens` | `{card, max_tokens}` | write a card's output cap: the answer room, in output tokens, for that character's voiced lines and for Suggest when it drafts that character. `0` clears it, and the card inherits the Stage default again. A value outside 64 to 131072 is refused. The card's model is left alone, which is why this is its own verb |
| `cardmodel.set_user_persona` | `{card, ref?}` | name the saved user persona (a `userpersonas.*` ref) that a new chat started from the card opens as. An empty `ref` clears it. A ref that names no saved persona is refused. At creation the persona carried from the previous scene wins, then the card's, then the global default from `userpersonas.set_default`. A card whose persona was deleted since falls through to the global default. The card's model and cap are left alone |
| `cardmodel.set_suggest_model` | `{card, provider?, model?}` | pin the model Suggest drafts with in the card's chats: the player's line, a character's line and a narrator beat. Both fields empty clear it. The model is resolved against the catalog first, and an unknown one is refused. A draft uses the sheet's own pick first, then this pin, then the Stage-wide pin, then the session model, and a pin with no usable credential falls through to the next. The card's other fields are left alone |
| `models.set_suggest_default` | `{provider?, model?}` | pin the Stage-wide Suggest model, `stage_suggest_model` in the user configuration, for every chat whose card pins none. Both fields empty clear it. The model is resolved against the catalog first. A project configuration cannot set it |
| `control.trust` | `{parent?}` | grant Workspace Trust to the cwd; brings project extensions/lore/permission rules live across open sessions |
| `control.untrust` | — | revoke it, tearing project content back down |
| `control.jail` | `{always?}` → `{jailed, cwd?, roots?}` | lock the workspace filesystem sandbox to its roots and optionally remove a stored unjail exception for the cwd. Optional (a `SandboxController`) |
| `control.unjail` | `{always?}` → `{jailed, cwd?}` | unlock the workspace filesystem sandbox and optionally save an unjail exception for the cwd. Optional (a `SandboxController`) |
| `skills.list` | — → `{skills?}` | list the session's active skill catalog from memory without scanning disk. Optional (a `SkillsController`) |
| `skills.reload` | — → `{skills?}` | scan disk and replace the session's live skill catalog without rebuilding the system prompt. Optional (a `SkillsController`) |
| `skills.reload_prompt` | — → `{available, added?, removed?, prompt_rebuilt?}` | scan disk, replace the live skill catalog, and rebuild the system prompt when the skill manifest changes. Optional (a `SkillsController`) |
| `logs.tail` | `{kind, name}` → `{lines?}` | read the tail of an extension (`ext`) or MCP server (`mcp`) stderr log file on the daemon host. Optional (a `LogTailController`) |
| `extensions.invoke` | `{name, args?}` → `{action?, owner?, display?, insert?, prompt?, error?, open_panel?}` | run an extension slash command on the session and return its response; mounts returned panels on their `ext:` surface. Optional (an `ExtensionsHostController`) |
| `extensions.reload` | — → `{stopped, loaded, ready, errors?}` | stop and restart the session's extensions and return reload counts and errors. Optional (an `ExtensionsHostController`) |
| `control.restart` | — | Tier-1 self-restart (re-exec into the installed binary); `unsupported` unless `restart` was advertised |
| `usage.resets.consume` | `{id}` → `{reset, windows_reset?}` | redeem a usage-reset credit. Irreversible and it spends a scarce provider grant, so it sits here rather than beside the read-only `usage.resets.list`; the host confirms with the user before issuing it |
| `cards.list` / `cards.get` | → `{cards}` / `{CardView}` | the character-card library, optional, served only by a `CardsController` |
| `cards.import` | `{bytes\|path\|url}` → `{CardView}` | import a CCv2 card (PNG or JSON) by upload, server path, or remote URL (fetched through the SSRF-guarded `egress` client); the avatar pixels are retained for the `/media/` route |
| `cards.edit` | `{id, fields}` → `{CardView}` | mutate a card's own fields and re-serialize (unknown `extensions` round-trip losslessly); a card stays untrusted **data**, and an edit never widens what it can do |
| `cards.duplicate` | `{id, name}` → `{CardView}` | copy a card under a new name, portrait included, as a card of its own, so a design can be iterated on without overwriting the version that works. `name` is required and must differ from the original's: an id is a stem of the name plus a hash of the contents, so an unchanged name over unchanged contents names the card you copied, not a second one. A name that would land back on the original, or on any card already holding these exact contents, is **refused**, because the alternative is a write that reports success and creates nothing. The copy starts with an empty revision history; the caller picks the free name (Stage proposes `<name> (copy)` and counts upward) |
| `cards.delete` | `{id}` | remove a library card |
| `cards.export` | `{id, format?}` → `{CardExport}` | serialize a card for download: a CCv2 PNG (the current JSON embedded in the retained avatar via `card.WritePNG`) when it has one, else CCv2 JSON; `format` forces `png`/`json`, `""` auto-picks. Bytes ride base64 |
| `cards.lint` | `{id}` → `{findings}` | run the **deterministic** card lint over a stored card: each finding carries its rule, a severity (`warn` for a real problem, `info` for a fact worth surfacing), the offending field, and the offending snippet. No model runs; this is the static pass `cards.doctor` reads before proposing anything |
| `cards.favorite` | `{id, favorite}` | pin/unpin a card in the library browser |
| `cards.history` | `{id}` → `{revisions}` | the card's retained earlier revisions, newest first. Each entry carries an opaque `ref`, when it was saved, its size, the card's name **at that revision** (so the list still reads correctly after a rename), the CCv2 fields it differs from the saved card in (what restoring it would change) and whether restoring would also change the portrait (which lives outside the card document, so a revision that replaced only the image would otherwise read as identical). A card never edited has an empty list, which is a normal state |
| `cards.restore` | `{id, ref}` → `{CardView}` | put an earlier revision back. The restore itself snapshots the outgoing card first, so it is undoable in turn |
| `cards.revision` | `{id, ref}` → `{CardRevisionView}` | one revision's stored document in full, `raw` being the normalized card JSON in the shape `cards.get` returns, so a client diffs two documents of one shape |
| `cards.doctor` | `{id, decisions?, session?, steer?, provider?, model?}` → `{proposals, note?}` | the **LLM** card doctor: reads the card plus its deterministic lint and proposes concrete per-field edits, each with a severity, a rationale, the before/after text, and a `remove` flag for a proposal that CLEARS a field (which has to be said rather than inferred, since an empty `after` on its own is indistinguishable from a model with nothing to offer). `decisions` carries the user's verdicts on the prior round so the doctor can revise or withdraw in light of a decline reason, which is the negotiation. `steer` is the author's standing instruction for the pass ("make her wearier", "cut the war backstory"), re-sent on each revise and taking priority over lint findings; distinct from a decision's `reason`, which answers one proposal after the fact. `session` switches to EDITOR mode, grounding proposals in a named immersive session's scene and World lore, promotion from play, rather than card-craft lint alone. Optional (a `DoctorController`) |
| `personas.list` / `personas.get` | → `{personas}` / `{PersonaView}` | the persona library, optional, served only by a `PersonasController` |
| `personas.create` / `personas.edit` | `{…}` → `{PersonaView}` | write a persona, **trusted-tier gated** (a charter shapes identity in the cached prefix), unlike the ungated card edits above |
| `personas.delete` | `{name}` | remove a persona from the user library |
| `userpersonas.list` | → `{personas, line_length?, line_length_inherited?}` | the saved **user** personas (name-sorted), one marked default if the user set one: the reusable "who I am in the story" identities (name, description, gender, pronouns). Distinct from `personas.*`, which shape a CHARACTER: a saved user persona is benign data with no charter and no authority, so these verbs are **ungated** beyond the workspace's own auth. `line_length` is your own Suggest line length (0 when unset), and `line_length_inherited` is the room an unset value gives now. Optional (a `UserPersonasController`) |
| `userpersonas.save` | `{ref?, name, description?, …}` → `{UserPersonaView}` | upsert a saved user persona by a slug of its name, preserving its default status. `ref` identifies **which** persona is being edited: send it and a changed `name` renames that persona; omit it and the name alone decides, which makes a rename indistinguishable from a create. A rename onto a name already taken is refused |
| `userpersonas.delete` | `{ref}` | remove a saved user persona; a missing one is a no-op |
| `userpersonas.set_default` | `{ref}` | mark one persona the default a new immersive session pre-fills, clearing the others, so a chat no longer opens as the literal "User". An **empty ref clears** the default entirely |
| `userpersonas.set_line_length` | `{max_tokens}` | set the room for a Suggest draft of your own line, the `suggest_user` key of `stage_output_caps`. `0` clears it, and an unset value inherits the `suggest` default, then the built-in 1200. A value outside 64 to 131072 is refused. The Stage settings group shows the same value as "Suggest your line" |
| `backgrounds.list` | → `{backgrounds}` | scene backdrops, optional, served only by a `BackgroundsController` |
| `backgrounds.import` | `{bytes\|path}` → `{BackgroundView}` | add a backdrop image |
| `backgrounds.delete` | `{id}` | remove a backdrop |
| `backgrounds.bind` | `{id}` | bind a backdrop to the frame's session (per-session, written to meta) |
| `backgrounds.generate` | `{prompt, negative_prompt?, size?, backend?}` → `{BackgroundView}` | paint a scene from a prompt via the session's image backend (the same registry `generate_image` uses), store it, and bind it to the session in one step; a bad request when no image backend is configured |
| `note.set` | `{text}` | set/clear the session's author's note: a live steering string injected into the uncached per-turn tail (no cache bust); optional, served only by a `NoteController` |
| `shell.result` | `{command, output}` | offer the result of a `!` shell escape the CLIENT ran to the session's next request; it rides the uncached per-turn tail once and is not written to the transcript. `output` is the raw merged text, never the client's ANSI-styled block. An empty `command` disarms. Optional, served only by a `ShellResultController`; in the conversation group because it grants strictly less than `prompt`, which is already there |
| `user.bind` | `{name?, description?, ref?}` | bind the session's **user persona**: who the user is *in the story* (distinct from `persona`, who the agent is). The description rides the free per-turn tail; a changed name re-bakes the `{{user}}` macro into the cached prefix (a deliberate rebuild). `ref` (a saved user-persona) is reserved and rejected for now. Optional, served only by a `UserController` |
| `cast.add` | `{name, ref}` | add/update a **play** session's cast member (actor name → persona name or card path); the ref is validated, then the `actor_spawn` tool + cast addendum rebuild. Optional, served only by a `CastController`; a bad request on a chat/coding session |
| `cast.remove` | `{name}` | drop a cast member and retire its warm actor; rebuilds as above |
| `cast.speak` | `{actor}` | user-directs ("pick who speaks"): direct the narrator to bring a cast member into the scene now, running a normal turn (the narrator stays the source of truth and voices the actor via `actor_spawn`), so it returns once the turn is accepted, `CodeBusy` if one is running |
| `world.lore.put` | `{entry, replace?}` | add or update one **World lore** entry: authored keyed context every character on stage can see. An entry carries trigger `keys` (it injects when one appears in recent messages), `constant` (injects every turn instead; an entry needs one or the other, else it could never activate), `content`, and an `audience` naming who knows it (empty = everyone on stage; a named character's generation sees only what they are cleared for, while the narrator sees everything). Like the author's note, entries ride the **uncached per-turn tail**, so an edit takes effect next turn with no cache bust. Upserts by `entry.name`; `replace` names the entry this supersedes, so a rename edits in place. The `model` and `learned` fields are read-only on the wire, because a user edit takes ownership and clears the model badge. State reads ride `SessionInfo.world_lore`; there is no list verb, matching how note and cast travel. Optional (a `WorldController`) |
| `world.lore.delete` | `{name}` | remove a World lore entry |
| `world.set` | `{coordination}` | the World's settings, today the meta-narrator's coordination mode: `""` (auto, where the meta-narrator picks who answers), `off` (the bound character always answers), or `focus:<roster name>` (that character always does). Takes effect on the next turn; state reads ride `SessionInfo.coordination` |
| `worlds.list` | → `{worlds}` | the saved-World library, each with its roster, lorebook, per-character model pins, cover URL, and **member-session count resolved** so a shelf renders without N extra calls |
| `worlds.save` | `{name?, description?}` → `{WorldView}` | promote or update: lift the frame session's live World state (roster, pins, lore, coordination) into the library. A session not yet in a World creates one (`name` required) and is stamped a member; a member session updates its World in place (last-wins, `name` optionally renaming). **Explicit save-back, never live sync** |
| `worlds.delete` | `{id}` | remove a saved World. Member sessions keep their embedded copies and lose only the grouping |
| `worlds.update` | `{id, name?, description, cover?, remove_cover?}` → `{WorldView}` | edit a saved World's metadata without a session. The id never changes, so member-session grouping survives a rename; `name` empty keeps the current one (a World always has one). `description` is applied **verbatim**, because the sheet editing it holds the full view, so it sends the current text back when leaving it unchanged, and `""` clears it. Setting both `cover` (PNG bytes, base64) and `remove_cover` is a bad request |
| `worlds.set_character_model` | `{id, character, provider?, model?}` | pin one roster character's World-scoped default model: the seed a new session in this World gives that actor. Empty `provider` AND `model` clears the pin (the character inherits again); the character must be on the roster. Sessionless, like `worlds.update` |
| `worlds.set_model` | `{id, provider?, model?}` | set the World's OWN default model: the `world` rung of the `card → world → workspace` ladder `models.default_for` resolves. Distinct from `worlds.set_character_model`, which pins one actor's voice: this is the floor a scene started here, a `worlds.doctor` run, and any unpinned character fall back to. Empty `provider` AND `model` clears it. The pick is catalog-validated, because an unresolvable default degrades silently down the ladder |
| `worlds.export` | `{id}` → `{WorldExport}` | bundle a saved World for download: one JSON carrying the World document, every roster character's card in its ordinary export form, and the cover image. Same download shape as `cards.export` (filename, MIME, base64 bytes) |
| `worlds.doctor` | `{id, sessions?, decisions?, steer?, provider?, model?}` → `{card_proposals, world_proposals, note?}` | the **ensemble** doctor (SD6): Dramaturgi reads every roster character's card *together* with the World's lorebook and proposes character edits beside world edits. Runs on a **saved World by id, with no session anywhere**, because the World studio is a Library screen, and a doctor that demanded an open scene could not be reached from it. Two proposal families, kept apart because they apply through different verbs: `card_proposals` are per-field card edits applying through **`worlds.edit_character`**, which FORKS rather than rewriting the shared library card, so an accepted proposal cannot change a character another World is playing; `world_proposals` are typed entries applying through `worlds.lore.put`/`delete`, plus the kind only this doctor has: **`character_new`**, a character the cast is missing, seeded through `cards.import` + `worlds.add_character`. `sessions` names the scenes to read as evidence, **chosen** rather than implied: a World's evidence is its whole history of play, and which nights matter is a judgement. They share one budget pool divided by water-filling, so one long night cannot crowd out three short ones, and the server caps how many it will read at all. `steer` is the author's standing instruction and is **load-bearing here rather than decorative**, because a World of one character is thin evidence, and "grow me a cast" is the question rather than a refinement of it. Every refusal is pre-spend, and the spend is booked to the workspace usage ledger (`$TERVA_HOME/usage.jsonl`) since there is no session file to hold the row. Optional (a `DoctorController`) |
| `worlds.import` | `{bytes\|path}` → `{WorldView}` | ingest a World bundle: each embedded card lands in the card library (idempotent by content), the roster is remapped to the ids **this** library assigned, and a **fresh World id is minted**, so a bundle never collides with a local World. `bytes` (an upload) wins over `path` (a file on the daemon's disk); one must be present |
| `worlds.lore.put` | `{id, entry, replace?}` → `{WorldView}` | add or update one lore entry on a **saved** World: the sessionless twin of `world.lore.put`, taking the World's id where that one takes the session from the frame. Both share one upsert rule in the workspace, deliberately: a session seeds its book from the save and `worlds.save` writes it back, so two rules would mean promoting a book could reshape it. Unlike the session path it does **not** date the scene-state pin, because that stamp measures staleness against a transcript, and a saved World has none |
| `worlds.lore.delete` | `{id, name}` → `{WorldView}` | remove one lore entry from a saved World. Refuses when no entry answers to the name, rather than reporting success for a no-op |
| `worlds.set` | `{id, coordination}` → `{WorldView}` | a saved World's coordination mode (W3), same three shapes as `world.set` and validated against the **saved** roster, the roster a new session in this World would actually start with |
| `worlds.add_character` | `{id, name, ref}` → `{WorldView}` | put a character on a saved World's roster: the sessionless `cast.add`. `ref` must resolve in the card library, because a roster entry pointing at nothing is a part that cannot be cast, so it is refused before it is written rather than failing later at session build. Re-adding an existing name re-points it (how a swap is spelled); the model pin is keyed by roster **name**, so it survives a re-point |
| `worlds.remove_character` | `{id, name}` → `{WorldView}` | take a character off the roster, clearing their model pin with them, because pins key by name, so a left-behind one would silently re-apply to whoever next took it. A `focus:` coordination naming the removed character falls back to auto, since focusing an uncastable part would route every turn nowhere. A World-scoped variant's origin record goes too, so the card returns to the shelf as an ordinary card rather than a hidden orphan |
| `worlds.edit_character` | `{id, character, card, also_library?}` → `{world, card_id, forked}` | edit a roster character's card **without the change escaping this World**. A roster holds a plain card ref and `cards.edit` rewrites a card IN PLACE (the content hash is minted at import and never re-derived), so one library card is shared by every World, every session, and the shelf, so an edit accepted in one World would rewrite the character every other World is still playing. Instead the card is **forked** and the roster re-pointed; the original is never opened for writing. Content-addressing carries the scheme: an edit that changes the bytes mints a new id, and an edit that changes nothing resolves to the same one and is a no-op (`forked: false`), so a speculative apply cannot litter the library with a twin. `also_library` opts into the old behaviour explicitly, for a fix that belongs to the character everywhere rather than to this World's take on them; it is off by default because the surface driving this proposes edits to characters the author may be playing elsewhere |
| `worlds.create_character` | `{id, name, card}` | import a NEW card and roster it into this World in one operation, recording that the character was born here. One verb rather than `cards.import` + `worlds.add_character`: the pair can half-apply (card in the library, roster untouched), and provenance written by a client is provenance a client can forget. Distinct from `worlds.add_character`, which borrows an EXISTING card and deliberately claims no provenance. The origin record carries no `forked_from`, which is what keeps the card ON the shelf (badged) rather than hidden like a variant |
| `cardgroups.list` | → `{groups}` | the card groups, each with its **live** members (refs whose card still exists; stale ids are filtered out, so a count is just the member-list length). A group is a terva-owned membership bucket the library browses by, distinct from a card's embedded CCv2 tags (author labels inside the card) and from a World (which seeds sessions and carries roster/lore). These verbs only move ids between buckets and never touch a card, so they are ungated like `cards.*`. Optional (a `CardGroupsController`) |
| `cardgroups.save` | `{id?, name, color?}` → `{GroupView}` | create a group (empty `id`) or rename/recolour one (existing `id`), leaving its members untouched |
| `cardgroups.delete` | `{id}` | remove a group. Its member cards are untouched, because a group is a view, not a container |
| `cardgroups.set_members` | `{id, members}` → `{GroupView}` | replace the member list; unknown refs are dropped. **The sole membership mutation**: adding or removing one card means sending the group's new full list |
| `sessiongroups.list` | → `{groups}` | the same membership bucket over **session ids**, reusing the `GroupView` shape; members are the live set. Distinct from a World, which also groups sessions but carries roster, lore, and coordination, where a group is only a name and a member list. Unlike card groups these appear on both the Stage library and the control panel, but the verbs are identical. Optional (a `SessionGroupsController`) |
| `sessiongroups.save` | `{id?, name, color?}` → `{GroupView}` | create (empty `id`) or rename/recolour (existing `id`); members ride `set_members` |
| `sessiongroups.delete` | `{id}` | remove a group; its member sessions are untouched |
| `sessiongroups.set_members` | `{id, members}` → `{GroupView}` | replace the member list (session ids); unknown ids are dropped |

**auth** (optional, served only by a carrier backing an `AuthController`, which
advertises the group in its hello; otherwise `unsupported`. `terva web`
advertises it only under `--web-allow-login`, and refuses to on an
unauthenticated listener)

These CHANGE the credential terva uses to reach a model provider, which is why
they are not in **session** with the read-only `auth.providers`. **No verb here
returns a secret**, not now and not behind a flag. A credential goes in and never
comes back out: a client can see *that* Anthropic is logged in, and can replace
or revoke it, but nothing on this wire hands the token back.

| Method | Params → Result | Effect |
|---|---|---|
| `auth.login.start` | `{provider, method, local?}` → `{AuthFlowStep}` | begin a flow and return **what to put in front of the user**. `method` is `apikey` or `oauth`; the client does *not* choose the concrete OAuth variant, because only the daemon knows which can actually complete over this carrier: a browser on a phone can never reach the daemon's loopback, so those flows are not offered over the wire at all. `local` states that the caller's browser is on the daemon's own host (true only for an in-process carrier); it is a statement of fact, not a preference, and a remote client must never set it. The step's `kind` says what to render: `form` (collect `fields`, then submit), `display` (show the `url` and `user_code` and wait; the daemon is polling and completion arrives as an `auth_state` event), or `info` (read-only prose). `url` is **displayed, never auto-opened**: the daemon's browser is not the user's, and on a headless host there is none. The daemon owns field order, labels, and validation; the client owns only presentation, and one descriptor ends the drift where the browser form and the TUI dialog ordered the same four fields differently |
| `auth.login.submit` | `{flow, values}` | complete a form step, `values` keyed by field name. **The one frame in ctrlproto that carries a secret, and it goes one way: in.** `flow` is required because a login is not a pure function of its inputs: the manual OAuth flow leaves a PKCE verifier on the daemon, and the code the user pastes back is only meaningful against the flow that minted it. With one user at one keyboard that is invisible; with a daemon serving a phone and a laptop, two logins started at once would exchange each other's codes. A submit against a superseded handle is refused (`CodeBusy`), not mis-exchanged |
| `auth.login.cancel` | `{flow}` | abandon a flow in progress |
| `auth.logout` | `{provider}` | clear a stored credential; `all` clears every one. `openai` and `openai-codex` are separate logins sharing one slot on disk (a platform API key and a ChatGPT subscription), and clearing one leaves the other standing |
| `auth.endpoint.remove` | `{id}` | forget a named endpoint (OpenAI- or Anthropic-compatible): its entry in config.json's `endpoints`, and any key stored under that id. **Deliberately not a logout.** A logout forgets a secret and the provider is still there to sign back into; this forgets the operator's *definition* of a server: which host, which port, which context window. Making "sign out" do that silently would be a trap, so the two verbs stay apart even though the same pane offers both |

**secrets** (optional, served only by a carrier backing a `SecretsController`,
which advertises the group in its hello; otherwise `unsupported`. `terva web`
advertises it only under `--web-allow-secrets`, and refuses to on an
unauthenticated listener. The in-process TUI serves it unconditionally: the flag
exists to keep a *remote* peer from enumerating the host, and a user at that
terminal already has `terva secret status`)

terva's **at-rest** posture (what is encrypted, what is still plaintext, which
components hold a key) and the secret store's grant model. Separate from
**auth** by the argument that separated **auth** from **control**, one rung
further: `auth` writes the credential terva uses to reach a model provider,
while this reports on the key that opens *everything*, including material `auth`
never touches.

**No verb here returns a secret value**, and two things are deliberately absent.
**Rotation**, in either mode: `terva secret rotate` supersedes the key and
`--revoke` destroys it, so a bug in a client, or a hostile one, bricks the
install; it is rare and operator-initiated, so it stays on the CLI. And **`init`
/ `migrate`**, for a weaker form of the same reason: both rewrite every
secret-bearing file in the home, and a fresh install now seals itself, so the
on-ramp needs no wire verb. Both are trivial to add later and impossible to
un-ship.

| Method | Params → Result | Effect |
|---|---|---|
| `secrets.status` | → `{SecretsStatus}` | the whole posture as a struct: key state and permissions, the public recipient, retired-key count, per-file encrypted/plaintext state, the store's scopes and counts, config.json's secret locations, the registered components, the per-component **read verdicts** (`reads`), and the grants. **Shape only**: paths, modes, counts, names, states and reasons; no value anywhere, so it is safe to paste into an issue. `key.state` distinguishes `absent` (encryption was never on, so `terva secret init` is right) from `missing` (ciphertext exists that this key was meant to open, and minting a new one would strand it permanently), which is the one field a reader can act on wrongly. A component with `registered: false` holds sealed values that no registry entry claims a recipient for, so a rotation cannot re-seal it. `reads` is a **different axis**: whether the agent's own tools may read inside each component's directory, which a component earns by being verifiably free of plaintext secrets. A `reads` row with `enforced: false` is a verdict that is reported but not yet applied: a declaration requirement still in its grace period, surfaced so the change is visible before it bites. `grants[].expired` is computed by the **daemon**, because a client's clock is not the daemon's. This is the same struct `terva secret status` renders, so there is one producer and a pane and a terminal cannot disagree about what is encrypted |
| `secrets.list` | → `{scopes: [{scope, keys}]}` | the store's scopes and the **key names** under each. A key name is schema, not material: `bot_token` says what a slot is for and nothing about what is in it, which is the line that lets `list` exist while a `get` never will |
| `secrets.grant` | `{principal, scope, mode, ttl?}` | authorize `principal` against `scope`. `mode` is `use` (may ask the host to act with the secret, may not receive the material) or `read`. `ttl` is a **duration** (`720h`), not a timestamp: the daemon computes the deadline against its own clock, because a caller supplying an absolute time would be asserting agreement about *now* with a machine it may share neither a timezone nor an accurate clock with. Default is deny: there is no ambient tier a component reads without being named |
| `secrets.revoke` | `{principal, scope}` | withdraw one grant. Both halves are required: a principal may hold grants on several scopes, and dropping all of them because one was named would be a surprise in the direction that matters |
| `secrets.forget` | `{scope, purge?}` → `{component?, grants?, values?, remaining?}` | drop terva's record of a component: its registry entry and every grant naming it. **Never automatic**, because "not seen for N days" is indistinguishable from a seasonal connector, and it has teeth beyond tidying: an uninstalled component never acks a new generation, so it pins every retired key in the ring open forever, and this is the unblock. `purge` additionally **deletes the values it stored**; without it they are left in place and counted in `remaining`, because a user unblocking a rotation would be badly surprised to lose a still-installed component's credential. The result says what was actually removed, so a forget against a typo'd scope does not read the same as one that worked |

**replay** (optional, served only by a carrier backing a `ReplayController`,
which advertises the group in its hello; otherwise `unsupported`)

| Method | Params → Result | Effect |
|---|---|---|
| `replay.control` | `{action, position?, multiplier?, unit?}` → `{state}` | drive a recorded session's transport: `play` / `pause` / `step` / `seek` / `turn` / `speed`. Only the field the action needs is read |
| `replay.state` | → `{state}` | the current transport state: `{playing, position, total, speed, mode}` (`mode` = `effective` \| `raw`) |

**talkoot** (optional, served only by a carrier backing a `TalkootController`,
which advertises the group in its hello; otherwise `unsupported`)

A talkoot is a team of agents with a roster, a sealed room, and a router that
wakes each member with its envelopes; see
[talkoot.md](talkoot.md). The id travels in params, because
a talkoot is not a session. `by` names the person a room line records. The
connection carries a capability mask and no identity, so the caller states `by`,
and it attributes a change without authorizing one. The `steer` capability
authorizes, and every role except `viewer` holds it. A member's session and a
recruiter's session belong to the team, so a verb that writes to one or spends
on it needs `steer` as well as its own class. That covers `approve` and
`answer` on an inbox card's `session`, and `approve` on a talkoot's address,
where a worker member's approval waits. Reads stay open
([permissions.md](permissions.md#steering-a-talkoot)).

| Method | Params → Result | Effect |
|---|---|---|
| `talkoot.list` | → `{talkoots:[{id, home?, running, problem?, name?, title?, color?, own_color?, state?, chat?}]}` | every talkoot on the host. `running` is true for a talkoot this daemon runs; a talkoot runs in the daemon of its `home` directory. `problem` says why one that should run does not. `name` and `title` come from the roster, and `color` is the team mark's colour with the default filled in. A roster that cannot be read leaves all three empty. `own_color` is the colour the roster sets. `state` is the team's combined state for a talkoot this daemon runs, as of its last `talkoot_status` event. A state change sends `talkoots_changed`, so a list that reads again on it follows the state. A talkoot that has just started may have no state yet. `chat` is the chat bridge bound to the talkoot, when user configuration set one: its `state` (`connecting`, `connected`, or `error`), its `connector`, the `username` it connected as, the `paired_id` of the account that may write through it, and the `error` of a failed dial. It names the team in `talkoot`. `outbound` is what the bridge holds back from the chat: `held`, the messages that wait, oldest first, each with `from`, `text`, `at`, and a `reason` (`finished`, `decision`, or `watch`, and none for an update that waits for the brief); `more`, the count of held messages that the full queue dropped; `quiet`, set inside quiet hours, with `quiet_ends`; `next_brief`, the time of the next brief; and `brief_on_reply`, set when no brief time is configured, so the brief goes out when the person next writes. A change to the bridge sends `talkoots_changed` too. Read-only |
| `talkoot.get` | `{id}` → `{TalkootView}` | a running talkoot: its roster fields, the `text` of its `talkoot.md`, each member with its roster entry (a narrowed member carries `tools`), its `mark` (`shape` and `color`, with the defaults from its persona and its id filled in) and `own_mark` when the roster sets one, its session once it has one, and its `status` (`presence`, the member's one state: `idle`, `working`, `waiting`, `paused`, or `offline`; `working`, the `tool` its turn runs now, `paused`, the joined reasons of every pause that holds it, `pauses`, their kinds: `person`, `spend`, `turns`, `team`, `cost`, `guard`, `room`, or `failed`; `idle`, a worker stopped for idleness; today's `spend_usd` and `turns`; `expression`, the pose the member's face holds, empty for the default pose of its presence, with `intensity` 1 for the strong form of the pose, and `expression_cause`, the signals behind it, for debugging and not for drawing), and `held`, the members with a delivery that waits. The view also carries the team mark: `color`, with the default filled in, `own_color`, the colour the roster sets, and `state`, the team's combined state. The state is `offline` when every member is offline. Otherwise it is `needs-you` when any member waits on a person or stopped on a failure, then `busy` when any member works. It is `paused` when every member that listens is paused, and `online` for any other mix. `chat` is the same bridge state `talkoot.list` gives. `wakes` is the state of member wakes: `on`, the person's caps `per_member` and `max_delay` (a duration such as `24h`), a `problem` when the `talkoot_wakes` key is set and wakes are still off, and `open`, each wake that has not reached its member as `{id, member, chain?, reason, set?, due, routine?, held?}`. `routine` is set for the follow-up of a routine's run, which starts one more run of that routine and gives the member no turn. `held` is set for a wake that came due while a pause or a limit held its member. Such a wake waits in the room, its `due` is the time that it fired, and it has no `set`. The wakes that wait are first, in the order that they fired, and the others follow, the soonest first. It is unset when the person set no policy and the team has no open wake. `routines` is the state of routines: `on`, the person's cap `max`, a `problem` when the `talkoot_routines` key is set and routines are still off, `reviews_counted` when that key names the commands that ask for a review, and `routines`, every routine of the team, the paused ones included, oldest first. Each is `{id, member, kind, schedule, prompt?, command?, fields, ends_at?, status, approved_by?, approved_at?, changed_by?, reason?, runs?, spent_today_usd?, reviews_today?, run_session?, next?, problem?}`. `kind` is `watcher`, `brief`, or `task`. `status` is `active`, `paused`, or `ended`, and an ended routine reached the end that its approval gave it. `changed_by` is absent when the daemon paused or ended the routine, and `reason` then gives the cause. `runs` counts the runs that the routine started, `spent_today_usd` is what its runs spent today, `reviews_today` is how many reviews its work asked for today, and `run_session` is the session of a run that is at work now. Nothing counts a review while `reviews_counted` is unset, and `reviews_per_day` then binds nothing. `fields` holds the six limits as the approval froze them: `end_after_runs`, `end_after_days`, `spend_usd_per_day`, `reviews_per_day`, `follow_ups`, and `catch_up`. `next` is the routine's next time, and `problem` says why it does not run at that time. It is unset when the person set no policy and the team has no routine. Read-only |
| `talkoot.room` | `{id, before?, limit?}` → `{lines, next?, total}` | a page of the room, oldest line first, read backward from `before` (zero is the newest page). `next` is the `before` of the page before this one. A line keeps its type: `envelope`, `turn`, `guard`, `resume`, `delivery`, `read`, `seat`, `roster`, `answer`, `intro`, `wake`, `routine`, `review`, a signal, or `damaged` for a line that did not parse. A `review` line records the review requests of one tool call in work that a routine began: `member` made the call, `chain` is its chain, `ref` is `routine:` and the routine's id, and `count` is the number of requests. The `turn` line of a run carries the same `ref`. A signal records what happened to `member`, for the expression engine to replay. A `tool_error` line names the failed `tool`, its call id in `ref`, and its error in `reason`. A native member's call that a person refused at its card writes no `tool_error` line, because the `card_close` line records the refusal. A `retry` line counts the failed `attempt` from 1, with the provider's error in `reason`. A `card_open` line and a `card_close` line name the `card`, `permission` or `question`, with its id in `ref`. A permission card's `card_open` names its `tool`. A roster line that changed the team colour holds `color_before` and `color_after`, each with the default filled in. A `card_close` line says its `outcome`: `approved`, `denied`, `answered`, `expired`, or `cancelled`. An envelope of kind `proposal` records a roster proposal, and it is addressed to no member. An envelope of kind `intro` asks one member to introduce itself, in the name of the person who approved its add or ran the kickoff, and its body is the daemon's instruction. An `intro` line is a member's plain introduction card in `text`, built from its roster entry, for a member that took no introduction turn. An `answer` line records a person's answer to the questions `member` asked: `ref` is its id, and `answers` holds each `question` with the options `chosen`, a `note`, or `declined`, and `omitted` counts the choices past the line's bound. A text cut to the line's bound ends in an ellipsis. An envelope whose `refs` hold `answer:<id>` carries each cited answer in `cites`, as `{answer, asker, at, answers}`. An envelope cites at most four answers. A `wake` line records a member's wake: `action` is `set`, `cancelled`, or `dropped`, `ref` is the wake's id, `text` is the reason the member gave, and `due` is the time the wake fires. A wake that fires is an envelope of kind `wake` from the member to itself, with the wake's id as its own. A `routine` line records one step of a routine: `action` is `approved`, `paused`, `resumed`, `deleted`, `skipped`, or `ended`, `ref` is the routine's id with no prefix, `by` names the person, and `reason` holds what the person gave or the daemon's cause. A step that the daemon took has no `by`: a time that started no run, the routine's end, and a pause after a failed run. An approved line also names the request in `proposal` and the member in `proposer`, and it holds the whole routine in `routine`, with every limit's value, the ones the card hid included. Its seal stays in the room. Read-only |
| `talkoot.inbox` | `{id}` → `{cards:[{session, member, kind, id, at, permission?, ask?, proposal?, kickoff?}]}` | every question, approval, proposal, and kickoff that waits for a person, oldest first. A proposal is a roster change or a member's request for a routine. `kind` is `permission`, `ask`, `proposal`, or `kickoff`. A permission or an ask card holds the same request the member's session shows, and you answer it with `approve` or `answer` on its `session`: one answer resolves it in both places. A worker member has no session of its own, so its approval card names the talkoot's address, `#talkoot:<id>`, as its `session`, and `approve` there answers the worker. A proposal card has no session, and you decide it with `talkoot.decide`. A kickoff card waits on a new team, with the id `kickoff` and no session: you run or skip it with `talkoot.kickoff`. Read-only |
| `talkoot.trace` | `{id, member}` → `{member, seed, entries:[{at, signal, expression?, intensity?, beat?, toward?, cause?}]}` | the member's expression trace, oldest entry first, to debug a face. Each entry is a signal the expression engine read, and what the signal made the face show. The daemon keeps the last 64 entries for each member in memory, and a restart rebuilds them from the room. `seed` is the engine's seed, which follows from the talkoot's id. It is 64 bits, sent as a decimal string. A member with no signal has no entries. Read-only |
| `talkoot.proposals` | `{id, all?}` → `{proposals}` | the talkoot's roster proposals that wait for a person, oldest first, or with `all` every proposal and its decision. A `proposer` is a member id, `human:` and a name, or `recruiter:` and the id of a recruiter session. A member's request for a routine is a proposal with no `ops` and a `routine`: the `kind`, the `schedule`, the `prompt` or the `command`, the six limits in `fields` as an approval would store them now, and in `differs` each limit that is not the default of its kind, as `{field, value, default?}`. Its `digest` names what the card shows: the proposal, the proposer, the request, and `fields`. While `talkoot_routines` is off the daemon holds no defaults: `defaults_unknown` is set, `fields` and `digest` are absent, and `differs` lists each limit that the member set, with no `default`. `reviews_counted` is set as it is on `routines`, so the card can say whether the review limit binds. A recruiter's proposal can carry `persona`, `{name, text}`: a new persona file shown whole. An approval writes it to the persona library, byte for byte, before the roster changes, and only when the operations that apply still name it. It never replaces a persona, and it needs a trusted workspace, as a persona write does. Read-only |
| `talkoot.propose` | `{id, by, ops?, undo?, why?}` → `{TalkootProposal}` | propose a roster change as a person. It waits in the inbox, as a member's `talkoot_propose` does. `ops` is a list of `{op, member, set?}`: `add` a member, `edit` its fields, `remove` it, or `look`, which sets look fields only. A `team` op names no member, and its `set` takes the team's `title`, `color`, `charter`, or `budget_usd_per_day`. No op sets `team_budget_waived`. Only a person or the team manager proposes a `team` op. In `set`, a null or empty value removes a field. `undo` names an approved proposal, and proposes its inverse instead. It refuses a proposal that stored a routine, because a person deletes a routine from its list. The daemon applies the batch to a copy and checks it against every roster rule first, so a batch that fails makes no card. Spend and steer, like `talkoot.update`: the card names `by` as its author, and only a caller that could make the change itself may claim a person's name |
| `talkoot.decide` | `{id, by, proposal, decision, ops?, reason?, digest?}` → `{TalkootProposal}` | `approve` or `decline` a proposal. Only an approval writes `talkoot.md`, and it refuses with `conflict` when the roster changed after the proposal was made: the card keeps the reason in `problem` until a person declines it or approves `ops` edited against the roster as it is now. An approval writes a `roster` line that names the proposal, its proposer, `by`, and each member before and after. The line carries `edited` when the person replaced the proposal's operations, so the proposer is not read as the author of the change. The proposal then keeps the proposer's `ops`, and holds the person's in `applied`. An empty `ops` list is no edit. The proposal records the approval before the roster changes, so a record that cannot be saved changes nothing, and a roster change that fails leaves the proposal waiting. A proposal whose record does not read stays on its card with that `problem`, and only a decline clears it. It can release held deliveries, as `talkoot.update` can. An approval of a request for a routine writes no roster. It stores the routine, sets its timer, and writes a `routine` line that holds every limit. It needs `digest`, the value that `routine.digest` of the proposal gave. The daemon refuses an approval whose request, or a default it takes, changed after that card was read, so a client reads the proposal again and the person approves again. It refuses `ops`, and it refuses with the reason in `problem` while `talkoot_routines` is off, when the team holds its limit of routines, and when the proposer left the roster. Spend and steer |
| `talkoot.templates` | → `{templates:[{name, title?, description?, source, members, problem?}]}` | the templates a talkoot can be created from. `source` is `user` (`$TERVA_HOME/talkoot-templates/`), `ext:<extension>` (a global extension's `talkoot-templates/`), `builtin`, or `repo` (`.terva/talkoot/` in this daemon's checkout). A higher tier shadows a lower one of the same name in that order. A repository template's name starts with `repo:`, so it never shadows the others. A template that cannot be read is listed with its `problem`. Read-only |
| `talkoot.preview` | `{template \| text, id, home?, budget_usd_per_day?, drop?}` → `{template, id, home, budget_usd_per_day, members, text, problems?, digest}` | the roster a template would become, and nothing is written. `text` is a roster a person composed, in place of a template. It is read as a template, so it may not set `home` or waive the team budget, and its `template.source` is `composed`. Create it with `talkoot.create` `text`, sending the preview's `text` back. Send `template` or `text`, not both. An empty `home` is this daemon's directory, and a zero budget keeps the template's suggestion. `drop` leaves members out. Each member shows its driver, posture and workspace after the defaults, its budget, turns, and tools, and `available: false` with a `problem` when this machine cannot run it, such as a driver that is not installed. `problems` lists every roster rule the result breaks here. `text` is the `talkoot.md` that create would write, and `digest`, a hash of the id and `text`, is what create needs back. Read-only |
| `talkoot.save_template` | `{id, name, description?}` → `{TalkootTemplate}` | save a running talkoot's roster as a template in `$TERVA_HOME/talkoot-templates/<name>.md`. The template keeps the members, the budget, and the charter. It drops `home`, `color`, and `team_budget_waived`, because those belong to one team. `name` is lower case letters, digits, and dashes, starting with a letter. A name the user tier holds already answers `conflict`. A storage failure answers `internal`. A user template shadows an extension or built-in template of the same name in every workspace on this home, so a save decides what that name creates next. Write and steer |
| `talkoot.ref` | `{id, ref}` → `{ref, text, size, truncated?, binary?}` | the file a `path:` or `note:` reference names, for a view to show in place. A `path:` resolves in the roster's home checkout and a `note:` in the talkoot's notes, and neither follows a link out. `text` holds at most 256 KiB, and `truncated` is set when the file is longer. A file that is not UTF-8 text sets `binary` and returns no `text`. It needs the write capability, because it returns a file's contents. Any other kind of reference is refused |
| `talkoot.notes` | `{id}` → `{notes:[{ref, member, name, size, at}]}` | the notes the members wrote for the team, newest first: each note's `note:` reference, its author, its name, its size in bytes, and when it last changed. It never returns a note's text. Open one with `talkoot.ref`. Read-only |
| `talkoot.worker` | `{id, member}` → `{TaskInfo}` | the swarm agent a worker member is seated on, as the tasks pane shows it: its `status`, `activity`, `turns`, `tool_calls`, `cost_usd`, `error`, and transcript `tail`. The tasks pane cannot show it, because that list is scoped to the session asking and a talkoot's workers belong to its address, `#talkoot:<id>`. A native member answers `bad_request`, because it has a session to open instead. A worker member with no worker yet, or one the swarm no longer holds, answers `not_found`. It needs the write capability, because the tail holds tool output such as a file's contents |
| `talkoot.create` | `{id, text}` → `{TalkootView}` | write a new talkoot from the whole `talkoot.md` and start it. Its `home` must be this daemon's workspace. It wakes nobody: a kickoff card waits in the inbox. Write and steer |
| `talkoot.create` (template) | `{id, template, home?, budget_usd_per_day?, drop?, digest}` → `{TalkootView}` | create a talkoot from a template. The daemon recomputes the preview and refuses unless `digest` matches it, so a client must ask for the preview, and a template that changed after the preview is refused. The digest does not prove a person read the preview. A `repo:` template needs a trusted workspace, and in an untrusted one it is listed with that `problem`. It refuses while a member is unavailable: drop it, preview again, and create with the new digest. Write and steer |
| `talkoot.kickoff` | `{id, by, skip?}` → `{state, by, members:[{member, model?, estimate_usd?, plain?}], estimate_usd, unpriced_turns?}` | run a team's introductions in the name of `by`, and return once they start. Each member introduces itself in roster order with a note that wakes nobody. A native member's introduction turn is a delivery-started turn, so its final prose also appears in the room as a reply to `by` when it differs from what the member already sent. That reply wakes nobody and takes no hop. After their turns end, the coordinator says who does what and asks the person the first question. A member with no process yet, or one a cap or a person paused, gets a plain card from its roster entry instead, with no model call. With `skip` every member gets a plain card, and the reply reports each at no cost. A team has one kickoff, so a second answers `conflict`. A kickoff that a stop or a restart cut short may run again, and so may one with an introduction that failed. Members it already introduced then introduce themselves again. A team made before kickoffs has no record, and runs one. While the kickoff waits, a member added to the roster waits for it too, and gets no introduction of its own. While the kickoff runs, a member added to the roster introduces itself with notes alone, and the coordinator waits for its turn too. A member removed while the kickoff runs is owed no introduction. A join that cannot read the kickoff's record gives the member a plain card. The estimate assumes one turn of a fixed size per member, priced from its model, and a model with no price counts in `unpriced_turns`. `state` is `running`, `skipped`, and later `done`. Spend and steer |
| `talkoot.update` | `{id, by, text?, ops?, color?, team_budget_waived?}` → `{TalkootView}` | replace a running talkoot's roster with `text`, apply `ops`, set the team mark's `color`, or change `team_budget_waived`. The request takes exactly one form. `team_budget_waived: true` waives only the team daily cost cap until a person restores it with `false`. Member limits still apply, and restoring the cap counts today's spend at once. The daemon preserves the configured cap and records the change in the room. A `color` is a `#RRGGBB` value, and an empty string returns the team to its default colour. It edits only that key in `talkoot.md`, and it refuses a colour the team shows already, whether the roster sets it or the default gives it. A reset of a set colour always applies, because it removes the key. `ops` has the form `talkoot.propose` takes, and it applies at once to the roster as it is now, so an edit made meanwhile to another field survives. It passes every roster rule, and a batch that changes nothing is refused. Either form writes a `roster` line in the name of `by`. The id and the home cannot change. A member that leaves loses its seat and keeps its session. The router releases what the old roster held, so this can wake a member. A member that joins gets one introduction turn in the name of `by`: a note to the others and a message to the coordinator. A native member's final prose from that turn also appears in the room as a reply to `by` when it differs from what it already sent. A member with no process, or one a cap or a person paused, gets a plain card instead. Spend and steer |
| `talkoot.post` | `{id, by, to?, body, refs?, thread?}` → `{TalkootEnvelope}` | post a person's message. An empty `to` reaches the coordinator. A `refs` entry `answer:<id>` must name an `answer` line in this talkoot's room, or the post is refused. Spend and steer |
| `talkoot.pause` | `{id, by, member?, chain?, reason?}` | pause one member, one chain, or with neither the whole talkoot. A delivery waits until a resume. Write and steer |
| `talkoot.resume` | `{id, by, member?, chain?}` | lift a pause, a person's or a guard's, and release what it held. Spend and steer |
| `talkoot.wake_cancel` | `{id, by, wake}` | cancel one open wake, so its member gets no turn from it. `wake` is an id from `wakes.open` in `talkoot.get`. The room records a `wake` line with the action `cancelled` and the person's name. A wake that came due and waits behind a pause is still open, and the cancel takes its message out of what the pause holds. A wake that reached its member, or that is not open, answers `not_found`. Write and steer |
| `talkoot.routine_set` | `{id, by, routine, action, reason?}` → `{on, max?, problem?, reviews_counted?, routines?}` | `pause`, `resume`, or `delete` one routine in the name of `by`, and return the routines as they then are. `routine` is an id from `routines.routines` in `talkoot.get`. A pause removes the routine's timer and keeps the routine. A resume sets the timer again, and it refuses while `talkoot_routines` is off, after the routine's end, for a routine that started all of its runs, for a member that left the roster, and for a routine that the room holds no approval of or records as deleted. A routine with the status `ended` refuses a pause and a resume. A delete removes the routine, and it also clears a record that does not read. A pause or a delete stops the next run, and not a run at work. The room records a `routine` line with the action, the person's name and `reason`. A pause and a delete change the routine's file first. When the timer or the room then fails, the error says to make the call again, and the second call writes the line that the first one could not. An id that names no routine answers `not_found`. A routine is stored only by `talkoot.decide`, from the card of a member's `talkoot_routine`. Spend and steer |
| `talkoot.recruit` | `{id, persona?}` → `{session}` | create a recruiter session for the talkoot. It runs the `hautoja` persona unless `persona` names another, opens on a static greeting with no model call, and holds no seat. Its `talkoot_roster` reads each member's job, the installed drivers, and the persona library. Its `talkoot_propose` proposes add, edit, or look operations with an optional new persona file. A recruiter files roster proposals, so the verb needs steer, which `sessions.create` does not. It cannot combine with the immersive spec or an immersive persona. `terva attach --recruit ID` calls it. Write and steer |
| `talkoot.manager` | `{}` → `{session}` | return the workspace's team manager session, and create it the first time. `$TERVA_HOME/talkoot/manager.json` names one session for each workspace directory, so every client and every restart opens the same conversation. A session store belongs to one workspace, so two workspaces keep two managers. It runs the `hautoja` persona, opens on a static greeting with no model call, and holds no seat. Its `talkoot_teams` lists every team, its `talkoot_roster` reads one team, and its `talkoot_propose` proposes add, edit, remove, look, or team operations to any team. A person decides each proposal. A session's `info` carries `manager` when it is the manager. Write and steer |
| `talkoot.drafts` | `{}` → `{drafts:[{id, text, why, at, problem?}]}` | list the team manager's drafts of new teams for this workspace, newest first. The manager's `talkoot_draft` saves one under `$TERVA_HOME/talkoot-drafts/<workspace hash>/`, so each workspace has its own ids and its own cap of 20. A draft whose file does not read lists with `problem`, and a client can only discard it. A draft is no team. `text` is the roster with no home, so a client previews it with `talkoot.preview{id, text}`, and only `talkoot.create` makes the team. A create removes the draft of its id. Read-only |
| `talkoot.discard_draft` | `{id}` → `{}` | remove one draft of this workspace. A draft of another workspace reads as missing. Write and steer |

**tenants** (served **only** by the `terva serve` supervisor, on its own
connection, never by a `WorkspaceService` carrier, and never across the
tenant proxy; see the group note above)

| Method | Params → Result | Effect |
|---|---|---|
| `tenants.list` | → `{tenants, containment, refusals?, roles?}` | every enrolled environment with its durable record (id, subject, display, enrolled/last-seen, `suspended`, `unentitled_since`) and whether it is **running right now**. `running: false` is the normal state, not a fault: an idle environment is stopped and restarts on its owner's next request with its data untouched. `home` is set **only** while running, because the containment decides where a home actually goes and printing the path the supervisor merely *asked* for would be a path an operator could `ls` and find empty. `containment` says what this host actually separates: `isolates: false` means it carries exactly **one** tenant and a second is refused, which a list of five enrolments needs beside it. `refusals` are the authenticated callers turned away since startup, the case an enrolment record cannot cover, because a person whose claims were never mapped has no record to hang an observation on, and creating one would be enrolling them by the back door. In-memory and diagnostic: it does not survive a restart, on purpose |
| `tenants.suspend` | `{id}` | stop the environment and refuse to start it again. **Destroys nothing**, since the home, its sessions and the enrolment all stay, and it takes effect immediately: a running child is stopped, because a suspension that waits for the next idle reap is not a suspension. Separate verbs rather than one `{id, suspended}` toggle, so a payload that lost its boolean cannot silently mean *resume* |
| `tenants.resume` | `{id}` | let it start again on the owner's next request |

There is deliberately **no `tenants.delete`**, and no quota. Deprovisioning is
two-phase (suspend, grace, delete, with a human inside it and the uid reclaimed
only after the home is verifiably gone), and a wire verb that removed an
environment would be the fastest way to lose someone's work to a mis-click.
Trivial to add later, impossible to un-ship. **Per-tenant usage is absent too**,
and for a structural reason rather than an unfinished one: a tenant's usage
lives inside that tenant's home, and under the containment that makes the
supervisor safe it cannot read that home. Asking a *running* child would make a
person's spend drop to zero when their laptop closed, which reads as "spent
nothing" and is worse than absent.

Implementations may return `unsupported` for control methods they don't yet
serve: jail, prompt/system overrides, and templates are shaped in the interface
but not implemented. (Lore CRUD was on that list until `world.lore.put` /
`world.lore.delete` shipped; the session's lorebook is live surface now.)

Note that `unsupported` covers two different things. Most of the verbs above are
**optional by controller**: `ServeConn` type-asserts the interface at dispatch
and answers `unsupported` when a carrier does not implement it. A replay
carrier has no card library; a test fake has no live session. That is a
permanent property of the carrier, not a build gap, and it is why the rows say
which controller backs them.

Example: a model switch and its broadcast:

```jsonc
{"kind":"cmd","id":12,"sess":"20260704-231713","method":"models.switch",
 "params":{"model":"deepseek-v4-pro"}}
{"kind":"resp","id":12}                                   // bare ok
{"kind":"event","sess":"20260704-231713",
 "event":{"type":"session_updated","info":{ /* fresh title/model/cost */ }}}
```

### Events

Events are `event` frames addressed to a `sess`, uncorrelated with any command.

The **conversation stream** reuses core's canonical `WireEvent` vocabulary
*verbatim*: text deltas, tool-use start/args/end, tool calls & results,
progress, usage, turn boundaries, errors, compaction. Its JSON is byte-identical
to what every other terva surface emits; see the wire schema in
[docs/rpc.md](rpc.md). ctrlproto adds only the **control-plane events** a client
must render and answer:

| Event `type` | Payload | Meaning |
|---|---|---|
| `permission_request` | `permission:{call_id, tool, preview?}` | approve a tool call (resolve with `approve`) |
| `ask_request` | `ask:{ask_id, question, options?, allow_custom?}` | a mid-turn question (resolve with `answer`) |
| `permission_resolved` | `resolved:{call_id}` | another client / a remembered decision answered it, so dismiss the dialog (feature `resolve-events`) |
| `ask_resolved` | `resolved:{ask_id}` | the question was answered |
| `snapshot` | `snapshot:{…}` | sent only to a **new subscriber**: transcript, pending permissions/asks, queue, skills, `busy`, and the tail span's variant metadata (`tail:{span_start, variants, active}`, so a reconnecting client redraws the swipe arrows); render history before the live stream |
| `session_updated` | `info:{SessionInfo}` | metadata changed (title, model, cost, `trusted`); refresh headers & the session list |
| `queue_updated` | `queued:[…]`, `queued_sources?:[…]` | the pending queue changed (absent = cleared); `queued_sources` names the writer of each text by position |
| `goal` | `goal:{GoalView}` | the session's goal changed: a start, an attempt, a pause, a resume, or the end. `GoalView` carries the objective, `kind` (`plain` or `ticket`), `ticket` with `criteria_checked` and `criteria_total` for a ticket goal (as of its last attempt), `check_kind` (`command` or `self`), `check` (`@name` for a preset, else the command), `tier` (what a met goal ends as: `verified` or `self-checked`), `state`, `outcome`, `reason`, `rev` (it rises with each change; of two views of one goal, keep the higher), `attempts`, `rung`, `started`, `deadline`, `ended`, `max_cost_usd`, `cost_at_start`, `spent_usd`, and the tail of the last check output. The event at the end lists `changed`, the files the goal changed with test files first, or sets `changed_unknown` when terva could not track them. Label a goal that ended `self-checked` as self-checked, never as verified |
| `surface_updated` | `surface_id` | a pane's content changed; re-fetch with `surface.get` |
| `surfaces_changed` | — | the set of panes changed; re-list |
| `sessions_changed` | — | the set of sessions changed (a create, a rename, a delete, a cold session that went live), or a session started or stopped waiting on a person. Re-run `sessions.list`. On the workspace address |
| `locale_changed` | `locale` | the daemon's UI language changed; re-fetch catalogs & re-render |
| `notice` | `notice:{level, text, ext?, kind?, data?}` | a one-shot, ephemeral message (not persisted, not replayed) |
| `replay_state` | `replay:{playing, position, total, speed, mode?}` | a recorded session's transport moved (play/pause/seek/speed), so every client's scrubber re-syncs (group `replay`) |
| `talkoot_envelope` | `talkoot:{id, line}` | a new envelope in a talkoot's room, on the room's address `#talkoot:<id>` (group `talkoot`) |
| `talkoot_intro` | `talkoot:{id, line}` | a member's plain introduction card, a line of type `intro` with the card in `text` and no envelope, on the room's address |
| `talkoot_answer` | `talkoot:{id, line}` | a person answered a member's question; `line` is the `answer` line, with the answer's id in `ref`, on the room's address |
| `talkoot_wake` | `talkoot:{id, line}` | a `wake` line, on the room's address: a member set a wake, a person cancelled one, or one came due and was dropped. `action` is `set`, `cancelled`, or `dropped`. `ref` is the wake's id, `text` is the reason the member gave, and `due` is the time the wake fires. A dropped line gives the cause in `reason`, and a cancelled line names the person in `by`. A wake that fires is an envelope of kind `wake`, and it arrives as `talkoot_envelope` |
| `talkoot_routine` | `talkoot:{id, line}` | a `routine` line, on the room's address: a person approved, paused, resumed, or deleted a routine, or the daemon paused one, ended one, or started no run at one of its times. `action` is `approved`, `paused`, `resumed`, `deleted`, `skipped`, or `ended`. `ref` is the routine's id, and `by` names the person. `by` is absent when the daemon wrote the line: a pause after a failed run, a `skipped` line, and an `ended` line, each with the cause in `reason`. An approved line holds the routine in `routine`. A client reads the routines again with `talkoot.get`. A run is an envelope of kind `run` from `routine:` and the routine's id, to no member, and its line names the member in `member` and the run's session in `ref`. A run's report is an envelope of kind `report` from the same sender to the member. A run that failed, or that ended at a question nobody answered, sends an envelope of kind `note` in its place, which starts no turn. Both arrive as `talkoot_envelope` |
| `talkoot_status` | `talkoot:{id, members, state}` | a member's status changed; `members` holds every member's status, in roster order, and `state` is the team's combined state from them. On the room's address |
| `talkoot_beat` | `talkoot:{id, beat}` | a member's face plays a beat once: `beat` holds the `member`, the `beat` (`happy`, `glance`, `slow-blink`, or `fast-blink`), `toward`, the member id a glance goes to, the `cause`, and `at`. A beat comes after the event of its line when the room sends one, as for the envelope behind a glance. A card, read, or delivery line has no event, so the `cause` names it. A beat is live only, and a reconnect replays none. On the room's address |
| `talkoot_roster` | `talkoot:{id, line}` | the roster changed; the line names the person in `by`, each member before and after in `changes`, each team field before and after in `team`, and, for an approved proposal, the `proposal` and its `proposer`. A line from before `changes` has only `by` and `ref`. Re-read with `talkoot.get` |
| `talkoot_inbox` | `talkoot:{id, card}` | a card opened in the inbox: a question, an approval, a proposal, or a new team's kickoff, or a proposal whose approval was refused, now with its `problem`; `card` is a `talkoot.inbox` card, on the room's address |
| `talkoot_inbox_resolved` | `talkoot:{id, card}` | a card left the inbox, because a person answered or decided it, or the member's turn ended first; `card` names the `session`, `member`, `kind`, and `id`, and holds no request |
| `talkoots_changed` | none | the talkoot list changed: a talkoot started on this daemon, its roster changed, its team state changed, or its chat bridge changed state. Re-list with `talkoot.list`. On `#workspace`, and only to a client that negotiated the `talkoot` group |

`TalkootView.team_budget_waived` reports the persistent aggregate cost waiver.
An absent value is false. A roster line's `reason` records whether the person
named in `by` enabled or restored it. Member limits do not change.

A `TalkootMember` keeps its requested `model` or `tier` and adds
`resolved_provider`, `resolved_model`, `model_source`, and `model_problem`.
For a native member, `model_source` is `session` when an existing session
supplies the model, otherwise `model`, `tier`, or `default`, matching the
roster's choice. A resolution failure sets `model_problem`. Reading these
fields creates no session and spends nothing. An external backend leaves the
resolved fields and source empty because its roster setting is a request,
not a live model report.

The room's address, `#talkoot:<id>`, needs the `talkoot` group. A connection
provisioned with an exact verb set (`--web-methods`) also needs `talkoot.room`
in that set, because the room streams what that verb reads. The room sends
the inbox events only to a connection that also holds `talkoot.inbox`, since
a card carries the member's tool call and its preview. A subscription
there sends no snapshot: read the talkoot with `talkoot.get` and
page the room with `talkoot.room` and the inbox with `talkoot.inbox`. Its events are lossy for every subscriber,
because the router's caller sends them and a slow client must not stall a
team. A client that misses one re-reads, and loses nothing, since the room
holds every line.

**Kinded notices.** A notice may carry a machine-readable `kind` plus a
string-map `data` payload. `text` always stands alone, so a client that
doesn't recognize a kind renders the text and loses nothing; a kind-aware
client can filter, route, or re-render. A single-user surface shows the
notice inline; a fleet control plane might aggregate the same kind across
many daemons. Kinds are additive protocol surface, documented on their
constants in `ctrlproto/event.go`. Current kinds:

| kind | data keys | meaning |
|---|---|---|
| `prompt_rebuilt` | `scope` (system \| tools \| both), `reason` (approval-mode \| auto-swarm \| extension-reload \| mcp-toggle \| trust \| tool-withdrawal \| extension-context \| skill-reload \| chat-connect \| chat-disconnect), `context_tokens?` | the session's pinned prompt prefix changed, so the provider prompt cache is invalidated and the next turn re-reads ~`context_tokens` tokens uncached. Emitted only on a real diff, so an identical rebuild is silent. The extension-driven reasons (`tool-withdrawal`, `extension-context`) are suppressed to a host log when they fire before the first turn, because a startup policy assertion invalidates no cache. `skill-reload` is user-initiated (`/reload-skills`) and so notifies even pre-turn; it fires only when the reload changed the skill *manifest*, so editing a skill body costs nothing. Informational, never blocking: the run loop pins the prefix per turn, so the change lands at the next turn regardless. |

Example: a tool-approval round-trip:

```jsonc
{"kind":"event","sess":"s1","event":{"type":"permission_request",
 "permission":{"call_id":"call_01","tool":"bash","preview":"rm -rf build/"}}}
{"kind":"cmd","id":20,"sess":"s1","method":"approve",
 "params":{"call_id":"call_01","decision":{"allow":true}}}
{"kind":"resp","id":20}
{"kind":"event","sess":"s1","event":{"type":"permission_resolved",
 "resolved":{"call_id":"call_01"}}}    // other clients dismiss their dialog
```

### The source of a queued message

A queued text is a person's words unless it says otherwise. terva also queues
texts of its own: the report on a batch of sub-agents, and a message that a
team's room delivers to a member. Each of those carries a source, so that no
client shows it as something the person typed.

A source is one short word in the form `area:kind`. terva uses three:

| Source | The text |
|---|---|
| `swarm:recap` | the report on the sub-agents that the session started |
| `talkoot:delivery` | a message that a team's room delivered to this member, or a wake that the member set for itself |
| `goal:nudge` | the goal driver's message: the goal's first message, and the next nudge after a turn that did not meet the goal |

The source appears in three places:

- **`queue` takes it.** A client that sends what a person typed leaves
  `source` out. A value must be at most 64 bytes of lower-case letters,
  digits, `:`, `.`, `_` and `-`, and any other value fails the call with
  `bad_request`. `stage:directed` and `stage:routed` fail too, because they
  mark an authored line on an assistant message.
- **The queue view carries it.** `queued` stays a list of texts, in
  `queue_updated` and in the snapshot. `queued_sources` is a second list of
  the same length, and an empty value in it means a person's text. The second
  list is absent when no queued text has a source, so a client that reads
  `queued` alone still shows the whole queue.
- **The message carries it.** The user message that a queued text becomes has
  `source` set (see [rpc.md](rpc.md#message-shape)), in the live event and in
  every snapshot after it.

Show a text with a source as a note from terva, with the source as its label,
and show a value you do not know the same way. Do not offer to edit it as the
person's draft.

Send `sources` with `queue.set`: the source of each text you keep, by
position, as `queue_updated` gave it, and `""` for a text that the person
typed or changed. The list has the length of `texts`. It says which entries
stay. A person can type a text that equals a queued report, and the texts
alone cannot say which of the two was removed.

`queue.set` confirms a source and cannot give one. A text keeps a source only
when the queue holds an entry with that text and that source. Every other
text becomes the person's own, and a text that the person changed is one of
those.

A session that runs no turn can hold a queued text. terva restarts with a
batch of sub-agents not yet reported, and the report then waits in the queue
of the session that started them. It starts no turn, because nobody asked for
one. The session's next turn takes it, whoever starts that turn. A snapshot of
an idle session can therefore carry `queued`, and a client shows it as it
shows any other queued text. A person can remove it with `queue.set`, and
terva then does not report that batch again.

A client that sends no `sources` is an older one. The session then matches by
text alone: a text that is still in the queue keeps the source it had, and
when two queued entries have the same text, the first in the queue gives its
source. That can be the wrong one of the two.

A source is a label and gives no authority. The session's `user_message`
guard judges a queued text whatever its source says, because the value comes
from a client.

### Error codes

A failed command returns a `resp` with an `error:{code, message}`. Codes are
stable wire strings (not localized):

| Code | When |
|---|---|
| `busy` | a turn is already running on the session |
| `no_session` | the addressed session does not exist |
| `not_found` | a named resource (model, surface) does not exist |
| `bad_request` | malformed params |
| `unsupported` | the method isn't served (an unimplemented control call, or an un-negotiated group) |
| `unauthorized` | the auth gate rejected the caller |
| `internal` | an unexpected server-side failure |

## Multi-client fan-out

A session's event stream fans out to **every** subscriber. The permission and
ask requests are *broadcast*, and the **first client to answer wins**. A late
answer for an already-resolved call is ignored, and the `*_resolved` events tell
the other clients to dismiss the dialog they were showing. This is the
multi-device story: your phone and your laptop both watch the same turn, either
can approve a tool call, and the other's prompt clears. A client that
(re)subscribes mid-turn gets a `snapshot` that restores the parked dialogs and
queue, so a suspended tab reconnecting doesn't leave a turn invisible.

## Security & authority

The conversation and session groups are frontend-driving. The **control group is
host-reconfiguring**, switching your model, editing your trust, restarting the
process, which is a categorically higher authority than a bounded chat tunnel. Two layers
apply:

- **Group negotiation** gates *presence*: `ServeConn` rejects any method whose
  group the client did not negotiate (`unsupported`). This is what lets a host
  hand a mobile client a conversation+session-only capability set.
- **The carrier's auth gate** is the security *boundary*. For `terva web` that
  is: a loopback bind with no auth by default (plus a `Host`-header check that
  defeats DNS rebinding), or a bearer token, or a trusted forward-auth header
  from a reverse proxy (Authentik), honored only from a loopback peer. See
  [web.md](web.md). `control.restart` is additionally gated behind
  `--allow-restart` (the `restart` feature; `--web-allow-restart` is an accepted
  alias; the capability is not web-only).

**Per-group *authority* gating is a future requirement for the ext-tunnel
carrier.** When ctrlproto is tunneled over extproto, an extension that speaks the
conversation group must **not** thereby be allowed to reconfigure the host: the
control group has to hook terva's authority classes (`local-read` /
`local-data` / `workspace-mutation` / `process-execution` / `network-read` /
`external-mutation`). The group structure exists now so this slots in additively
rather than being bolted on under pressure, but it is not implemented.

The consequence today is that **a token is all-or-nothing**: it grants whatever
groups the client declares. The shipped out-of-process clients (`terva attach`,
`terva ctl`, `terva ext config`) are safe because *you* run them and they carry
your own authority. Per-group authority gating is what would remove that
assumption, and it is the prerequisite for handing a token to a tunneled
extension or a third-party orchestrator, neither of which is you.

## The management-plane horizon

Everything above is single-workspace today, but the design points at a
**management plane for multiple terva instances**, which is the reason
addressing is in the envelope from the start:

- A **fleet controller** is a control plane that holds many carriers (or one
  carrier multiplexing many agents), addressing each instance by the envelope's
  `sess`/agent id. No reframe is required, because the id is already there.
- This ties into the existing swarm / agent-dispatch work, which already spawns
  terva agents as subprocesses. ctrlproto is the clean way to *observe and
  manage* them (versus fire-and-collect): one vocabulary to drive a whole fleet.
- Getting there is **carrier work, not protocol work**: the stdio carrier (a
  CLI / controller driving one agent per child) and the ext-tunnel carrier, plus
  the per-group authority gating above. Out-of-process control itself already
  works, because `terva attach` / `terva ctl` / `terva ext config` drive a running terva
  over the WebSocket carrier, and `ctrlclient` is built to be held N-at-a-time.
  What is missing for a *fleet* is those two carriers, the per-group authority
  gating that makes a token safe to delegate, and multi-workspace addressing:
  one daemon still serves one workspace.

See the platform vision in ticket `TKT-01M1RRT6N`, in the development
repository's ticket store.

## See also

- [web.md](web.md): `terva web`, the browser control panel (the first ctrlproto carrier)
- [connector-protocol.md](connector-protocol.md): connproto, the chat-connector wire (the meta-architecture ctrlproto reuses)
- [extension-protocol.md](extension-protocol.md): extproto, the host-to-extension wire (a future ctrlproto carrier)
- [rpc.md](rpc.md): the `core.WireEvent` JSON stream that ctrlproto's conversation events *are*
- `docs/proposals/control-plane-protocol.md`: the full design rationale and roadmap
- `packages/agent/ctrlproto`: the implementation (`doc.go`, `wire.go`, `methods.go`, `event.go`, `hello.go`, `service.go`, `serve.go`)
