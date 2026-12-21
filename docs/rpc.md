# terva RPC

`terva rpc` runs the agent runtime as a subprocess that speaks newline-delimited JSON on stdin and stdout. Use it from any language that can spawn a process and read/write its pipes: Go, TypeScript, Python, Rust, shell, anything.

For a Go program embedding the runtime in-process, use the `packages/agent/sdk` SDK instead, or the engine itself when terva's conventions are not the ones you want; [embedding.md](embedding.md) compares the three. The wire format below IS the SDK's type set: the **event stream** on every surface (`terva --json`, this RPC stream, the SDK's `Event`, swarm event logs) is generated from one serializer (`core.WireEvent`), so consumers can share parsing code. The RPC layer adds a few frames of its own on top of that stream (the `response` command acks, `hello`, the `get_*` result payloads, and `compact_done`), which are RPC-specific, not `core.WireEvent`.

## Quick start

```bash
# spawn terva rpc; talk to it from a shell
( echo '{"id":"1","type":"prompt","message":"hello"}'; sleep 5 ) \
  | terva rpc --provider anthropic
```

You'll see one JSON object per line on stdout: a response acknowledging the prompt, a stream of events (`text_delta`, `tool_call`, `tool_result`, `usage`), then `done`.

## Process model

- One `terva rpc` process serves **one cwd, one model, one session**.
- For multiple projects, spawn multiple processes.
- Concurrency: at most one prompt or compact in flight at a time. Others queue until it finishes and then run in the order they arrived, also after a turn that failed. Aborting fires immediately.
- The process exits when stdin closes.

## Flags

`terva rpc` accepts the same flags as the other modes: `--provider`, `--model`, `--cwd`, `--api-key`, `--base-url`, `--system-prompt`, `--append-system-prompt`, `--thinking`, `--max-steps`, `--no-tools`, `--tools`, `--session <path>` (opt into a durable, resumable session; see below).

[Extensions](extensions.md) and [MCP servers](mcp.md) load on the same lifecycle as every other mode, with the same flags: `--ext DIR` (repeatable), `--extensions a,b` (allowlist), `--no-ext`; `--mcp git,jira` (restrict-only), `--no-mcp`. Their tools join the registry like any other, and an extension's notes surface on the stream as the `ext_notify` / `ext_display` / `ext_clear_notes` events (the RPC loop has no editor, so an extension's `submit`/`insert` are no-ops).

Tool calls run unconfirmed by default (headless is yolo). `--no-yolo`, or `--approval MODE`, installs the [permission](permissions.md) gate, but RPC has no interactive prompt, so a call that would need confirmation is **refused** with a model-readable reason rather than asked (`plan` still runs read-only tools; explicit `allow`/`deny` rules apply as written). A gate that will refuse says so in a one-line note on stderr at startup.

To **confirm** instead of refuse, opt into an approval carrier that fills the gate out-of-band:

- `--rpc-approvals`: answer prompts over this JSON-RPC wire. A tool needing confirmation arrives as a request the driver replies to over the same connection; a driver that never answers keeps the safe refuse-by-default rather than hanging.
- `--approval-socket <path>`: route the gate through a local MCP approval bridge at a Unix socket (terva's own MCP client). The transport-opaque sibling of `--rpc-approvals`.
- `--approval-http <addr>`: route the gate through a Streamable-HTTP MCP permission endpoint (a remote orchestrator). The networked sibling of `--approval-socket`.

A backend sets **one** carrier, never several; each fails closed, leaving the refuse-by-default in place if it can't start.

`--team-socket <path>` gives a Talkoot member its team verbs. terva's own MCP client runs the Talkoot bridge, `terva mcp-talkoot-bridge --socket <path>`, and the model gets `mcp_terva_talkoot_talkoot_send`, `mcp_terva_talkoot_talkoot_handoff`, `mcp_terva_talkoot_talkoot_roster`, `mcp_terva_talkoot_talkoot_propose`, `mcp_terva_talkoot_talkoot_wake`, and `mcp_terva_talkoot_ask_user_question`. The worker runner sets the flag for a `terva:portable` member, and the socket it opens names that member. Five things change for the run:

- The bridge is the run's only MCP server. Your MCP servers and the project's do not start beside it, as `--strict-mcp-config` keeps them out of a Claude Code member.
- The run's policy lets the six tools through in every posture, `plan` included. The orchestrating daemon gates each call as the member's native tool of the same name, with your hooks and rules, so a gate here would ask twice for one call. The bridge's tools register before any extension's, so an extension tool cannot take one of their names.
- The six tools are advertised from the first turn, even with lazy tool visibility on. `talkoot_wake` is among them whether wakes are on or off, and the daemon refuses its call while the `talkoot_wakes` key is off.
- The native `ask_user_question` leaves the registry. The bridge's copy has the same text, and its question opens a card in the talkoot's inbox, where the native one would find no channel. The daemon waits nine and a half minutes for the person, and then tells the model the question went unanswered and closes the card. The run's call to the bridge allows ten minutes, the approval carrier's bound, so the daemon's answer always arrives first.
- If the bridge does not start or does not list all six tools, `terva rpc` exits with an error, so a member that cannot reach its team does not work.

Structured questions use a separate, opt-in carrier. The server advertises support
as `capabilities.structured_questions` in every `hello` response. A client enables
it by sending the same key as `true` in its `hello` request:

```json
{"id":"0","type":"hello","capabilities":{"structured_questions":true}}
```

A client that omits the key keeps the existing headless behavior. The
`ask_user_question` tool returns its `no_channel` result and never emits a
question frame. Capability negotiation must happen before the first `prompt` or
`compact` command.

Session persistence is opt-in in RPC mode. Without `--session`, the process keeps
an in-memory transcript, which `get_messages` can read. The embedding application
owns persistence. With `--session <path>`, startup restores the prior transcript
or creates the file. Each message, usage row, and compaction checkpoint goes to
that file as it happens.

A persistence failure stops the active run at a safe boundary and returns an
error. The agent refuses later turns through the failed handle. `get_messages`
still exposes the live transcript, which can include unsaved content. Preserve
that content before closing the process. Fix storage, then restart with the
saved session. A failed write can have reached disk in part, so terva does not
retry it automatically. The loader reports damaged rows; a later append keeps
an unterminated row separate from new history.

## Auth

If the environment variable `TERVACORE_RPC_TOKEN` is set on the spawned process, the first line on stdin **must** be a `hello` command containing the matching token (the pre-rename spelling `ZOTCORE_RPC_TOKEN` is still honored, so existing embedders keep working unchanged): <!-- rename:keep -->

```json
{"id":"0","type":"hello","token":"shared-secret"}
```

A **wrong** token is fatal: the response carries `success:false` with `invalid token` and the process exits. A first frame that is **not** a `hello` is not fatal: it gets `success:false` with `auth required: send hello with token first` and the read loop continues, refusing every command the same way until a valid `hello` arrives. Without `TERVACORE_RPC_TOKEN` set, no auth is required (the spawning process is implicitly trusted; if it can spawn `terva` it can also read your `auth.json` directly).

## Wire format

Every line in either direction is one JSON object terminated by `\n`. Object boundaries follow newline boundaries: no multi-line JSON.

### Frame types

| `type` | Direction | Description |
|---|---|---|
| any command (`prompt`, `abort`, ...) | client → server | Request |
| `response` | server → client | Reply to one command, correlated by `id` |
| any event (`text_delta`, `tool_call`, ...) | server → client | Stream notification (no `id`) |

## Commands

All commands share an optional `id` field; if present, the matching `response` echoes it. Use `id` to correlate replies with requests, especially when several requests are in flight.

### `hello`

```json
{"id":"0","type":"hello","token":"shared-secret"}
```

Response:

```json
{"type":"response","id":"0","command":"hello","success":true,
 "data":{"protocol_version":1,"version":"0.0.4","provider":"anthropic","model":"claude-opus-4-5",
 "capabilities":{"structured_questions":true}}}
```

Required as the first message when `TERVACORE_RPC_TOKEN` is set; optional otherwise.
The capability is negotiated only once. A later `hello` cannot change it after a
turn has started.

### `structured questions`

A negotiated client receives a `question` event when `ask_user_question` blocks a
tool call. The event carries one complete batch. The request id and each
position-based question id remain stable until the batch is answered or dismissed.
The `header` falls back to `Question N` when the native question has no short slug.

```json
{"type":"question","id":"question-1","questions":[
  {"id":"question-1-0","header":"runtime mode","question":"Where should it run?",
   "options":["local","remote"],"allow_custom":false,"multi_select":false},
  {"id":"question-1-1","header":"target set","question":"Which targets?",
   "options":["web","mobile"],"allow_custom":true,"multi_select":true}
]}
```

The client answers the whole batch with `question_answer`. The command id is
the batch id. The `answers` object must contain exactly one key for every
question id and no other keys. A single-select or free-form answer is a string.
A multi-select answer is an array of strings. An answer object may carry
`answer` or `answers` plus a `note`.

```json
{"type":"question_answer","id":"question-1","answers":{
  "question-1-0":"remote",
  "question-1-1":["web","mobile"]
}}
```

terva rejects malformed, incomplete, stale, duplicate, mismatched, empty, or
policy-violating answers. It checks choices against `options` when
`allow_custom` is false. It does not infer `multi_select` or custom-answer
policy from option text. A valid answer emits `question_resolved`, acknowledges
the command, and then resumes the same waiting tool call. The resolution frames
precede the resumed tool result.

Dismissal is separate from an answer and never fabricates `Declined` answers:

```json
{"type":"question_dismiss","id":"question-1"}
```

The server emits `question_dismissed`, acknowledges the command, and aborts the
current turn. The native transcript remains available for a later `prompt`.
`abort`, stdin EOF, RPC connection closure, and parent-context cancellation also
unblock pending questions with cancellation errors. Structured questions have no
human-answer timeout.

### `prompt`

```json
{"id":"1","type":"prompt","message":"fix the failing test","images":[]}
```

Optional `images` is `[{"mime_type":"image/png","data":"<base64>"}]`.

Response is immediate (the turn is starting):

```json
{"type":"response","id":"1","command":"prompt","success":true,"data":{"started":true}}
```

Then a stream of event objects (see below) until the turn ends with `{"type":"done"}`.

### `abort`

Cancel the active prompt or compact.

```json
{"id":"2","type":"abort"}
```

Response: `{"type":"response","id":"2","command":"abort","success":true}`.

If the turn was streaming, the next events you see will be a `turn_end` with `stop:"aborted"` then `done`.

### `compact`

Summarise the current transcript into one synthetic user message. Same lifecycle as `prompt` (immediate response, then events).

```json
{"id":"3","type":"compact"}
```

On success it emits:

```json
{"type":"compact_done","summary":"<text>","strategy":"warm",
 "usage":{"input":412,"output":880,"cache_read":11904,"cache_write":0,"cost_usd":0.021}}
```

`strategy` is `"cold"` (the bespoke summarizer: its own system prompt, no tools,
the transcript flattened into one block, matching nothing the provider has
cached), `"warm"` (the `cache_aware_compaction` engine feature: the conversation's
own prompt prefix, so the transcript is served from cache), or
`"warm_fallback_cold"`, which adds a `fallback_reason`: `tool_use` (the model had
its tools live, as it must, and used one instead of summarizing),
`rejected_too_large`, `provider_unavailable` (the provider was down for the whole
of the transient-retry ladder, a fact about the provider, not about the warm
arm), `error`, or `empty_summary`.

`usage` is the summarization call's own spend, summed across both attempts when a
warm one fell back. **This is the only way to tell whether a warm compaction
actually hit the cache**: one that missed produces the same summary and the same
transcript and raises no error, differing only in that `cache_read` is ~0 and the
tokens were billed at full price. Unless you ran with `--session`, RPC persists no
session, so there is no row to check afterwards; if you are measuring, measure here.

On a no-op, `summary` is empty (the keep-tail already covers the whole transcript,
so there was nothing to compact). A failure emits the canonical
`{"type":"error","error":"<message>"}`.
Every outcome (success, no-op, failure, or cancellation) then terminates with
exactly one `{"type":"done"}`, identical to `prompt`, so a generic event loop can
key on `done` for both operations. `compact_done` is a result event, not the
terminal one.

Compaction also happens automatically as part of `prompt` (the same
core turn policy every run mode gets): before the model call when a
transcript is already past ~85% of the context window, after a clean
turn that pushed it past the threshold, and as a retry step when the
provider rejects a request as too large (HTTP 413). These surface on
the stream as `compact_start` / `compact_end` events inside the
prompt's request lifecycle (before its `done`), so clients need no
special handling: a failed automatic compaction is non-fatal and
rides the `compact_end` event's `error` field.

### `get_state`

Snapshot of the runtime.

```json
{"id":"4","type":"get_state"}
```

Response data:

```json
{
  "provider": "anthropic",
  "model": "claude-opus-4-5",
  "cwd": "/Users/pat/Developer/terva",
  "message_count": 12,
  "busy": false,
  "usage": {"input": 1234, "output": 567, "cache_read": 890, "cache_write": 0, "cost_usd": 0.0123}
}
```

### `get_messages`

Full transcript.

```json
{"id":"5","type":"get_messages"}
```

Response data: `{"messages": [<message>, ...]}`. See **message shape** below.

### `clear`

Drop the entire transcript. Equivalent to the `/clear` slash command.

```json
{"id":"6","type":"clear"}
```

### `set_model`

Switch model within the same provider.

```json
{"id":"7","type":"set_model","model":"claude-sonnet-4-5"}
```

Response data: `{"model":"claude-sonnet-4-5"}`, the model now backing the session.

Cross-provider swaps require relaunching `terva rpc` with the new `--provider`. So do cross-*endpoint* ones: the swap is in-place on the live client, which captured its base URL immutably at construction, so a model whose `models.json` `baseUrl` differs from the current model's is **rejected** (`model "..." routes to a different endpoint; restart the rpc session to switch`) rather than quietly firing requests at the old endpoint.

### `get_models`

List models known for the current provider.

```json
{"id":"8","type":"get_models"}
```

Response data: `{"models":[{"id":"...","provider":"...","context_window":200000,"desired_context_window":0,"context_surcharge_at":0,"max_output":8192,"reasoning":true}, ...]}`.

`context_window` is the model max: the hard ceiling. `desired_context_window` is the working window that drives auto-compaction (0 = use the max); `context_surcharge_at` is the prompt-token count above which the provider bills a higher rate (0 = no surcharge tier), which is the natural cost-safe value for the desired window. It is where the model's first long-context price step starts, and terva's cost figures bill the higher rate past it. See [models.md](models.md).

### `ping`

Health check.

```json
{"id":"9","type":"ping"}
```

Response: `{"type":"response","id":"9","command":"ping","success":true,"data":{"pong":true}}`.

## Events

Stream notifications during a `prompt` or `compact`. Structured-question events carry their batch id; ordinary stream events do not.

| `type` | Fields | Meaning |
|---|---|---|
| `turn_start` | `step` | Beginning of one model call (max-steps loop iteration) |
| `user_message` | `message` | The submitted prompt as it was added to the transcript (see Message shape) |
| `user_message_rejected` | `text`, `rejected` | A `BeforeUserMessage` guard refused the prompt: it never reached the model. `text` is the human-facing reason; `rejected` is the blocked prompt itself, in full, so clients quote a truncated stub. On the initial-prompt path a `done` follows |
| `assistant_start` | (none) | About to receive assistant streaming |
| `text_delta` | `delta` | Partial assistant text. Concatenate to build the full reply |
| `tool_use_start` | `id`, `name` | The model began streaming a tool call |
| `tool_use_args` | `id`, `delta` | Partial tool-argument JSON |
| `tool_use_end` | `id` | Tool-argument streaming finished |
| `tool_call` | `id`, `name`, `args` | The model wants to call a tool |
| `tool_progress` | `id`, `text` | The latest progress text of a running tool. Each event replaces the one before it, so show `text` and do not append it. While the tool runs, the agent sends at most one per 250 ms for each call and drops the texts a newer one replaced. When the tool returns, the agent sends a text that still waits at once, even inside the 250 ms. The last `tool_progress` before the `tool_result` therefore holds the latest text, and none follows the result |
| `tool_result` | `id`, `is_error`, `content`, optional `lines_added` / `lines_removed` | Tool finished; the line-change counts (present on edits) feed the status-bar Δ segment |
| `question` | `id`, `questions` | A negotiated structured-question batch is waiting for one complete answer. This frame has an `id` even though ordinary stream events do not |
| `question_resolved` | `id`, `answers` | The client answer passed validation. It precedes the resumed tool result |
| `question_dismissed` | `id` | The client dismissed the batch. The current turn is aborted and no answer is fabricated |
| `assistant_message` | `message` | Final assistant message after the model turn ends (see Message shape) |
| `usage` | `usage`, `cumulative` | Per-turn + cumulative tokens / cost, each `{input, output, cache_read, cache_write, cost_usd}` plus the optional fields below |
| `turn_end` | `stop`, optional `error` | One model call finished. `stop` is `end`, `tool_use`, `length`, `error`, or `aborted` |
| `done` | optional `error` | The sole terminal event of a `prompt` or `compact`: exactly one per operation, on every outcome (success, no-op, error, or cancellation). A `prompt` that failed repeats its error in `error`, so a driver that reads only `done` knows it failed. An aborted prompt carries no `error` |
| `error` | `error` | Error message under the canonical `error` field (prompt failures and explicit-`compact` failures alike) |
| `compact_done` | `summary` | Result of an explicit `compact` (summary text; empty on a no-op). Not terminal; a `done` follows |
| `compact_start` | `text` | An automatic, policy-driven compaction began inside a `prompt` (`text` carries the reason) |
| `compact_end` | optional `error` | The automatic compaction finished (before the prompt's `done`); empty `error` means success. Not terminal |
| `stall` | `stall` (`axis`, `tool`, optional `detail`, optional `rung`) | The stuck-loop detector acted on a repeating model. `axis` is `spin` (same call) or `churn` (same failure). `rung` is what it did: absent/`1` nudged, `2` held off, `3` refused to dispatch the call, `4` ended the turn (`detail` then carries why). Informational, and the turn continues, except at `rung` 4, which is followed by `done` |
| `escalation` | `escalation` (`reason`, `tool`, `from_model`, `to_provider`, `to_model`, `auto`, `disposition`, optional `detail`) | The hatch resolved a model escalation (rung 3). `disposition` is `switched`, `declined`, `stopped`, or `failed`; `detail` carries a failure's cause. Informational |
| `ext_notify` | `extension`, `level`, `message` | An extension raised a note (its `notify` frame). RPC-specific, not a `core.WireEvent` |
| `ext_display` | `extension`, `text` | An extension asked to show text (its `display` frame) |
| `ext_clear_notes` | `extension` | An extension cleared the notes it had raised |

### Usage fields

Every `usage` payload carries `input`, `output`, `cache_read`, `cache_write`, and
`cost_usd`. The rest are omitted when zero, so a client that ignores them sees
exactly the object it saw before:

| Field | Meaning |
| --- | --- |
| `cache_saved_usd` | What the prompt cache was worth on this response, priced by the model that answered. **Signed**: negative means cache writes outran the reads they bought |
| `reasoning` | How much of `output` the model spent thinking. A **subset** of `output`, not a sixth bucket: it is billed at the output rate and is already counted there |
| `reasoning_known` | Distinguishes "the model reported 0 reasoning tokens" from "this provider does not break reasoning out at all" (Anthropic keeps it inside `output`) |
| `image_output` | How much of `output` was image data. Also a **subset** of `output`. Unlike `reasoning` this one moves the bill: models that generate images charge image tokens at their own rate, often 10–20x the text rate on the same model |

Both `reasoning` and `image_output` are subsets of `output`, so summing them
alongside it double-counts. Subtract, don't add.

The three `ext_*` events are the RPC surface of the extension host hooks: the RPC loop has no TUI to draw notes in, so they go on the stream for the client to render. Unlike the rest of the table they are driven by the extension, not the turn, so they can arrive outside a `prompt` / `compact`. See [extensions.md](extensions.md).

## Message shape

Used by `get_messages` and inside `user_message` / `assistant_message` events, with one difference between the two paths.

```json
{
  "role": "user",
  "content": [<content_block>...],
  "time": "2026-04-19T11:30:00Z",
  "synthetic": true,
  "source": "swarm:recap"
}
```

`synthetic` rides the **event** path only (it is a `core.WireMessage` field): `true` marks a host-injected message (e.g. the at-close continue-on-open-work nudge) rather than one the user typed, so a client can render it as a system note instead of a user bubble; it is omitted when false. `get_messages` serialises the transcript through its own encoder and emits `role`, `content`, and `time` **only**, never `synthetic`. A client that needs the distinction must take it from the live event stream.

`source` rides the event path only as well. It is present on a user message that a person did not type, and it names the part of terva that wrote the text: `swarm:recap` for the report on a batch of sub-agents, `talkoot:delivery` for a message that a team's room delivered, and `goal:nudge` for the goal driver's message after a turn that did not meet the session's goal ([goals](goals.md)). Unlike a `synthetic` message, a message with a `source` can start a turn. Render it as a note from terva with the source as its label, and render a value you do not know the same way. It is omitted for a message that a person typed.

### Content block types

```json
{"type": "text", "text": "..."}
{"type": "image", "mime_type": "image/png", "bytes": 12345}
{"type": "tool_call", "id": "toolu_xyz", "name": "read", "args": {"path": "..."}, "signature": "..."}
{"type": "tool_result", "call_id": "toolu_xyz", "is_error": false, "content": [<content_block>...]}
{"type": "reasoning", "reasoning_id": "...", "summary": "...", "encrypted_content": "..."}
```

Image bytes are reported as a count rather than embedded base64 to keep transcript dumps small. Tool results may nest text and image blocks. A `reasoning` block carries assistant chain-of-thought metadata; some providers (e.g. OpenAI Codex with thinking enabled) require its `encrypted_content` replayed on follow-up requests, so it must survive a wire round-trip.

A `tool_call` block's `signature` is the provider's opaque per-call token, present only for providers that issue one and omitted otherwise. It exists for the same reason `encrypted_content` does: Gemini 3 attaches a `thoughtSignature` to each function call and rejects the next request with HTTP 400 (`Function call is missing a thought_signature in functionCall parts`) if the call is replayed without it. A client that receives a transcript and hands it back must return this field byte for byte; it cannot be inspected or reconstructed.

## Reference clients

See `examples/rpc/` for working implementations in:

- `shell`: `bash` + `jq` one-liner
- `python`: `subprocess.Popen` + `json.loads` per line
- `node`: `child_process.spawn` + `readline`
- `go`: direct subprocess wrapper (the `packages/agent/sdk` SDK is the in-process Go API)

## Versioning

The `protocol_version` field in the `hello` response is the major version of this schema. Backwards-incompatible changes bump it. The set of supported events and commands within a major version only grows.
