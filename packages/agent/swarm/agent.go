package swarm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"terva.sh/terva/packages/core"
	"terva.sh/terva/packages/filelock"
	"terva.sh/terva/packages/provider"
)

// Agent is one supervised task. Public fields are immutable after
// Spawn; mutable state (status, activity, transcript) lives behind
// the embedded mutex.
type Agent struct {
	ID   string
	Task string
	// Dir is the agent's working directory. By default it's the host's
	// RepoRoot (agents share its cwd); when the swarm was configured
	// with an AcquireWorktree hook it's the leased per-agent directory.
	Dir string
	// Leased is true when AcquireWorktree granted this agent its OWN
	// directory (a dedicated worktree), false when it shares the host's
	// RepoRoot. A worker backend reads it to decide its default approval
	// posture: autonomous (yolo) in its own lease, but never silently yolo
	// in the shared host cwd — there it inherits the dispatcher's posture.
	// A lease is a git worktree, NOT a security sandbox, so this gates
	// AUTONOMY, not privilege. Persisted in meta.json so Resume keeps it.
	Leased bool
	// OwnerLease is true when the spawn's caller leased Dir and keeps the
	// lease (SpawnRequest.Dir). The swarm neither acquires nor releases it,
	// and a revival needs the dir from its owner: see ResumeIn.
	OwnerLease bool
	// Origin is the RepoRoot of the swarm that spawned this agent — the
	// project the agent BELONGS to, as distinct from Dir, the directory it
	// happens to run in. The two are equal for a shared-cwd agent and differ
	// for a leased one, which is exactly why Dir cannot answer "whose child is
	// this": under --swarm-worktrees every child's cwd is a leased worktree
	// path that hashes to a different project bucket than its parent's. Tools
	// that authorize by project (session_inspect) must read this, not Dir.
	// Persisted in meta.json; empty on records written before it existed, and
	// callers fall back to Dir there (correct for the unleased case, which is
	// the only one those older records could have gotten right anyway).
	Origin  string
	Started time.Time

	// Model and Provider, when non-empty, override the child
	// subprocess's model resolution. Empty means "inherit whatever
	// the child resolves on its own from config / env / flags" —
	// the historical behaviour. Persisted in meta.json so Resume
	// keeps using the same model across terva restarts.
	Model    string
	Provider string
	// Reasoning, when non-empty, pins the child's thinking effort
	// (--reasoning). It is part of the same override set as Model: a tier
	// can be a cheaper MODEL, a smaller amount of THINKING, or both, and a
	// provider that ships one good model has only the second lever.
	// Persisted alongside Model so Resume keeps it.
	Reasoning string

	// Persona, when non-empty, is baked into the child's --persona flag so
	// the sub-agent boots as that persona. Persisted in meta.json so Resume
	// keeps the same identity across terva restarts. Empty = host default.
	Persona string

	// Experience ("chat"/"play"), Substrate (an opaque scheme-qualified ref,
	// reserved), and Card (a card path) are the immersive boot-spec fields:
	// baked into the child's --chat/--play, --substrate, and --card flags so a
	// dispatched actor boots embodied instead of as the default coding agent.
	// Persisted in meta.json so Resume keeps the same boot across restarts. All
	// empty = a plain coding sub-agent (the historical behaviour). See
	// docs/proposals/agent-dispatch.md.
	Experience string
	Substrate  string
	Card       string

	// Backend names the worker backend that drives this agent — "claude" for a
	// Claude Code child, "terva" for a terva one. EMPTY IS THE DEFAULT AND MEANS
	// A NATIVE TERVA SWARM AGENT: the historical `terva --swarm-agent` child,
	// unchanged, and no external process of any other kind.
	//
	// The swarm does not know what a backend IS. It carries the label, persists
	// it, and hands it to Config.NewRunner, which is the host's business — the
	// same deliberate ignorance the swarm keeps about worktrees, where
	// AcquireWorktree is an opaque hook and the swarm knows nothing about git.
	// Keeping it that way is what stops a vendor's CLI quirks from leaking into
	// the supervisor.
	//
	// Persisted in meta.json: an agent revived after a terva restart must come
	// back on the SAME backend, or its resume cursor and its event stream would
	// be handed to a runner that cannot read them.
	Backend string

	// Approval, when non-empty, is an EXPLICIT per-worker approval posture that
	// overrides the default resolution — it always wins, whether the agent is
	// leased or not. Empty means "resolve by policy": yolo in a lease, else the
	// dispatcher's posture (see the worker runner's posture resolution). The
	// value is a posture string ("yolo" | "ask" | "workspace" | "plan"); the
	// swarm carries it opaquely and the backend interprets it. Persisted in
	// meta.json so a revived worker keeps the operator's choice.
	Approval string

	// Tools, when non-nil, narrows a worker backend to these tools (see
	// SpawnRequest.Tools). Persisted, so a revived worker keeps its limit.
	Tools []string

	// Unattended, when non-nil, marks an agent that a chain with no person
	// at its root started (see SpawnRequest.Unattended). Persisted, so an
	// agent that starts again keeps the rules of that chain.
	Unattended *Unattended

	// Schema, when non-empty, is the JSON schema the agent's deliverable
	// must match (the structured-deliverable contract): a native child gets
	// a deliver_result tool bound to it, a foreign worker gets it rendered
	// into its briefing, and the supervisor validates whichever route the
	// report arrives by (see captureDeliverable). Carried opaquely like
	// Backend — the swarm never interprets it — and persisted in meta.json
	// so a revived agent keeps its contract. Empty = no contract (the
	// historical free-text report).
	Schema json.RawMessage

	// Tier is the rung of the ladder that the spawn used: the tier it named,
	// or the default tier that applied. Empty for a spawn that named a model,
	// a backend, the host tier, or no tier while no default applied. A step
	// to the next rung reads it. Persisted in meta.json.
	Tier string

	// SessionID, when non-empty, scopes the agent to a particular
	// host terva session: the dashboard only surfaces agents whose
	// SessionID matches the active session. Empty means "unscoped"
	// (legacy meta files from before the field existed, or agents
	// spawned without a session context such as in tests). Set at
	// Spawn time from Swarm.activeSession and persisted in
	// meta.json so the scope survives restarts.
	SessionID string

	// Resuming is true when this Agent struct was built by Resume
	// rather than Spawn. The runner consults it to decide whether
	// to pass the original Task as a positional argv to the child:
	// on first Spawn we want the child to run the task immediately;
	// on Resume the task was already run last time and replaying it
	// would produce a second turn that collides ("agent busy; send
	// 'cancel' first") with whatever the user types next. Not
	// persisted — every Resume sets it explicitly.
	Resuming bool

	// InboxPath is the unix socket the child agent listens on for
	// follow-up prompts and control messages. The supervisor opens
	// an Inbox at this path; the child opens a Listener.
	InboxPath string

	// EventLogPath is the durable JSONL event log for this agent.
	// The runner appends every well-formed event from the child
	// (plus lifecycle events of its own) here. /swarm open in any
	// terva process reads from this file to replay the full history.
	EventLogPath string

	// SessionPath is the child's persistent session file. Surfaced
	// so the dashboard / /swarm open can resume the agent later.
	SessionPath string

	// inbox is the supervisor-side socket handle. Populated by
	// Swarm.Spawn so SendInput can route messages without each
	// caller redialing.
	inbox *Inbox

	mu         sync.Mutex
	status     Status
	activity   string
	transcript []string
	finished   time.Time
	lastErr    error

	// turns / toolCalls / lastEvent are the agent's progress counters —
	// the answer to "is it still working?", which activity alone cannot
	// give. activity is a LEVEL: it flickers between "thinking", "tool: x"
	// and "idle" as events land, and a dashboard that catches it at rest
	// shows "idle" for an agent that is mid-turn. These are MONOTONIC, so
	// a watcher reads change over time instead of a moment: a counter that
	// climbed is proof of life, and one frozen for minutes beside a rising
	// age is a stall the user can see without opening the transcript.
	//
	// turns counts per-turn turn_start (one model round-trip each), not
	// task-level turn_end — the latter fires once per ag.Prompt and would
	// sit at 0 or 1 for the whole of a long autonomous run, which is
	// exactly the case this exists to make legible.
	//
	// lastEvent is when ANY event last arrived, taken from the event's own
	// timestamp so a replayed log dates a detached agent honestly rather
	// than stamping every one of its events with the moment terva booted.
	// Guarded by mu.
	turns     int
	toolCalls int
	lastEvent time.Time

	// openTools holds each tool call that has started and has no result yet,
	// keyed by the call id. A silent agent with an entry here is inside that
	// tool, which is what the stall report names. Guarded by mu.
	openTools map[string]OpenToolCall

	// idle says that the agent's last task ended and no new one started. A
	// child is a daemon: after task_end it waits on its inbox with its status
	// still running, so the status cannot say whether it works. A fresh agent
	// is not idle, because its first task starts with the process. Guarded by
	// mu.
	idle bool

	// idleSince is when idle last turned true, from the event that ended the
	// task. The idle reaper (Swarm.ReapIdle) reads it. Zero while the agent
	// works. Guarded by mu.
	idleSince time.Time

	// eventGen counts the changes to idle that the child's events make. A
	// delivery never bumps it. Guarded by mu.
	eventGen uint64

	// deliveries counts the user turns on their way to the inbox. preIdle,
	// preSince and preGen hold the state from before the first of them, and
	// delivered says that one of them reached the inbox. When the last one
	// finishes, a batch with no success and no event in between puts the
	// old state back. Guarded by mu.
	deliveries int
	delivered  bool
	preIdle    bool
	preSince   time.Time
	preGen     uint64

	// pendingTurn says that a user turn reached the inbox and the child has
	// not reported it yet with turn_start or user_message. busyGen counts
	// those reports. Both protect a follow-up from the idle reaper apart
	// from idle, because a late task_end of the previous task sets idle
	// again while the follow-up is on its way. Guarded by mu.
	pendingTurn bool
	busyGen     uint64

	// booked is the cumulative usage that a recap already booked against the
	// parent (MarkBooked). In-flight spend is the usage past it, so a child
	// that takes a follow-up turn never counts its booked spend twice.
	// Guarded by mu.
	booked provider.Usage

	// lastAssistant is the text of the most recent assistant_message
	// the child emitted — i.e. the sub-agent's latest answer, which for
	// a task-scoped dispatch (e.g. a review specialist) is its findings.
	// Kept distinct from the line-oriented transcript so the auto-swarm
	// recap can surface the actual answer instead of a truncated tail of
	// interleaved tool/test output. Set from applyEventToSink via the
	// Sink.Result seam; guarded by mu.
	lastAssistant string

	// preGuardAssistant snapshots lastAssistant at the moment the
	// finalize guard re-prompted the child (see Sink.GuardNudge). The
	// child had just tried to finish, so this is its intended
	// deliverable; its literal answer to the nudge is often task
	// housekeeping that would otherwise clobber the findings in the
	// recap. Guarded by mu.
	preGuardAssistant string

	// deliverable is the schema-validated structured report captured at the
	// last task-level turn_end (nil when validation failed or no turn has
	// ended); deliverableErr carries the extraction/validation error when
	// the contract was not met — ABSENT with a reason. Only meaningful when
	// Schema is set. Guarded by mu; written by captureDeliverable.
	deliverable    json.RawMessage
	deliverableErr string

	// step is the agent's one step to the next rung, and nil until it steps.
	// Guarded by mu. Persisted in meta.json, so the step stays one step.
	step *StepMark

	// turnErrClass is the class of the last task-level turn's error, as the
	// child named it (core.TurnErrorClass), or "interrupted" for a turn that
	// was asked to stop. Empty for a turn that ended clean or with an error
	// of no class. Guarded by mu.
	turnErrClass string

	// costUSD is the worker's cumulative spend so far — the CUMULATIVE
	// session total, not a per-turn delta, so it is SET to the latest value
	// (never summed). It arrives via costFromEvent from whichever shape the
	// backend produces: a terva/native worker's per-turn `usage` event
	// (cumulative.cost_usd, so this climbs LIVE as the run spends) or a claude
	// worker's synthesised task_end (cost_usd off result.total_cost_usd, which
	// already sums prior turns). Zero until the first event that carries a
	// cost. In-memory like the transcript; the durable record is events.jsonl,
	// which replays those same events through IngestEvent. Guarded by mu.
	costUSD float64

	// usage is the same figure with its token counts, when the backend
	// reported them. Kept beside costUSD rather than replacing it because a
	// foreign backend may price its work without reporting tokens, and a
	// dollar figure with zero tokens beside it is honest — it says "not
	// reported" rather than "none". Guarded by mu.
	usage provider.Usage

	// routes divides usage by the route that spent it, in the order the
	// routes first spent. An agent has one entry until Remodel moves it, and
	// one more for each move. The entries sum to usage while usage only grows,
	// because each rise lands on the route of that moment (setUsage). Guarded
	// by mu.
	routes []RouteSpend

	// replayRoute is the route that replayed usage lands on while the event
	// log is read back. The meta record holds the newest route alone, and the
	// log holds each move (routeEvent), so replay follows the moves. Nil
	// outside replay, where the agent's own fields name the route. Guarded
	// by mu.
	replayRoute *RouteSpend

	// OnTurnEnd, if set, fires once per TASK-level turn_end the runner
	// observes from the child daemon — i.e. once each time the child's
	// ag.Prompt returns, not after every internal turn of its
	// tool-calling loop (the runner filters those out). Used by
	// auto-swarm watchers to detect that a sub-agent's first (or n-th)
	// task has finished without waiting for the long-lived daemon
	// itself to exit — sub-agents keep running on the inbox even after
	// the initial task completes, so Wait() never unblocks for them.
	OnTurnEnd func(step int, errMsg string)

	// OnEvent, if set, receives every event the runner ingests, after the
	// durable log and the sink have it, on the runner's own goroutine and in
	// order. It must not block: the runner reads its child's next event only
	// after OnEvent returns. Guarded by mu.
	OnEvent func(Event)

	ctx    context.Context
	cancel context.CancelFunc
	runner Runner

	// done closes when the run goroutine finalises the agent's
	// status (done / failed / killed). Wait blocks on this so
	// callers don't have to poll.
	done chan struct{}

	// releaseWorktree, when non-nil, releases the per-agent working
	// directory leased at Spawn from Config.AcquireWorktree. It must
	// run exactly once across every terminal path (done/failed/killed,
	// Stop, StopAll, detached cleanup) — a leaked lease is an orphaned
	// worktree. finish() enforces the at-most-once contract by clearing
	// the field under the mutex before invoking it, so concurrent or
	// repeated terminal transitions can never double-release. Guarded by
	// mu (set once at Spawn, read+cleared in finish).
	releaseWorktree func()

	// runLock is the cross-process run lock (runlock.go) this process holds
	// while the agent's runner runs. Nil for a detached agent. Guarded by mu.
	runLock *filelock.Lock
}

// finish runs the agent's worktree-release hook exactly once, no matter
// how many terminal paths reach it (the run goroutine's done/failed/
// killed finalisation, Stop, StopAll, or Remove on a detached agent).
// It snapshots-and-clears releaseWorktree under the lock so a second
// caller sees nil and does nothing, then invokes the hook outside the
// lock (the host's release may do real I/O and must not block other
// agent state reads). Safe to call on an agent that never leased a
// worktree — the nil hook is simply a no-op.
func (a *Agent) finish() {
	a.mu.Lock()
	rel := a.releaseWorktree
	a.releaseWorktree = nil
	a.mu.Unlock()
	if rel != nil {
		rel()
	}
}

// Inbox exposes the supervisor-side socket handle. Returns nil for
// agents without inboxes (e.g. tests using a custom Runner that
// doesn't speak the daemon protocol).
func (a *Agent) Inbox() *Inbox { return a.inbox }

// Status returns the current high-level status. Cheap; safe from any goroutine.
func (a *Agent) Status() Status {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.status
}

// Activity returns the current one-line activity string.
func (a *Agent) Activity() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.activity
}

// Transcript returns a copy of the running transcript.
func (a *Agent) Transcript() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := make([]string, len(a.transcript))
	copy(out, a.transcript)
	return out
}

// Err returns the runner's terminal error, if any.
func (a *Agent) Err() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.lastErr
}

// Wait blocks until the agent reaches a terminal state. Used by tests
// and by /swarm wait <id>.
func (a *Agent) Wait() { <-a.done }

// Done is closed when the agent's run ends: its process exited, or it was
// never started here. A revival makes a new Agent with a Done of its own.
func (a *Agent) Done() <-chan struct{} { return a.done }

// SetOnTurnEnd installs (or clears, with nil) the per-turn callback
// fired from the runner when the child daemon emits a turn_end
// event. Safe to call from any goroutine: the runner reads the
// callback under the same mutex.
func (a *Agent) SetOnTurnEnd(fn func(step int, errMsg string)) {
	a.mu.Lock()
	a.OnTurnEnd = fn
	a.mu.Unlock()
}

// SetOnEvent installs (or clears, with nil) the per-event callback. See
// OnEvent.
func (a *Agent) SetOnEvent(fn func(Event)) {
	a.mu.Lock()
	a.OnEvent = fn
	a.mu.Unlock()
}

func (a *Agent) setStatus(s Status) {
	a.mu.Lock()
	a.status = s
	a.mu.Unlock()
}

func (a *Agent) setActivity(msg string) {
	a.mu.Lock()
	a.activity = strings.TrimSpace(msg)
	a.mu.Unlock()
}

// noteProgress advances the monotonic progress counters from one event.
//
// The single classifier for both routes an event can take into an agent:
// IngestEvent for a live runner, replayEventsIntoAgent for a log read back
// off disk. Those two are already near-twins, and a twin that misses a patch
// is how a resumed agent ends up reporting zero work forever — so they share
// this rather than each growing their own switch.
func (a *Agent) noteProgress(ev Event) {
	a.mu.Lock()
	defer a.mu.Unlock()
	// Any event at all is a heartbeat, including the ones below that count
	// for nothing else: a child streaming stdout for ten minutes is working,
	// and a dashboard that called that silence would be lying.
	if !ev.Time.IsZero() && ev.Time.After(a.lastEvent) {
		a.lastEvent = ev.Time
	}
	if _, _, end := taskLevelTurnEnd(ev); end {
		a.markIdleLocked(ev.Time)
	}
	switch ev.Type {
	case "turn_start":
		a.turns++
		a.markBusyLocked()
	case "user_message":
		a.markBusyLocked()
	case "tool_call":
		a.toolCalls++
		if id, _ := ev.Data["id"].(string); id != "" {
			if a.openTools == nil {
				a.openTools = map[string]OpenToolCall{}
			}
			name, _ := ev.Data["name"].(string)
			a.openTools[id] = OpenToolCall{ID: id, Name: name, Started: ev.Time}
		}
	case "tool_result":
		if id, _ := ev.Data["id"].(string); id != "" {
			delete(a.openTools, id)
		}
	case "task_end", "agent_stopped":
		// 🔑 A cancelled turn can end with calls that never got a result.
		// The task is over, so no tool of it still runs.
		a.openTools = nil
		a.markIdleLocked(ev.Time)
	}
}

// markIdleLocked records that the task ended at t. A repeat end keeps the
// first time, so an agent_stopped after a task_end does not restart the
// clock. The caller holds a.mu.
func (a *Agent) markIdleLocked(t time.Time) {
	if a.idle {
		return
	}
	if t.IsZero() {
		t = time.Now()
	}
	a.idle = true
	a.idleSince = t
	a.eventGen++
}

// markBusyLocked records that a task runs or waits to run. The caller holds
// a.mu.
func (a *Agent) markBusyLocked() {
	a.idle = false
	a.idleSince = time.Time{}
	a.eventGen++
	a.busyGen++
	a.pendingTurn = false
}

// reapableLocked reports whether the idle reaper may stop the agent at now.
// A delivery in flight or a delivered turn that the child has not reported
// blocks it, whatever idle says. The caller holds a.mu.
func (a *Agent) reapableLocked(now time.Time, after time.Duration) bool {
	if a.deliveries > 0 || a.pendingTurn {
		return false
	}
	return a.idle && !a.idleSince.IsZero() && now.Sub(a.idleSince) >= after
}

// ErrAgentStopped refuses a user turn for an agent that a stop already
// claimed. The child is shutting down, so the turn would be lost.
var ErrAgentStopped = errors.New("swarm: agent is stopping")

// beginDelivery marks the agent busy before a user turn goes to its inbox.
// The idle reaper checks idle under the same lock, so it either stops the
// agent first, and this refuses the turn, or it finds the agent busy.
//
// The caller calls finish once, with whether the send reached the inbox.
// Deliveries can overlap, so the state goes back only when the last one
// finishes, none of them reached the inbox, and no event changed the state
// since the first one began.
func (a *Agent) beginDelivery() (finish func(sent bool), err error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.status == StatusKilled {
		return nil, fmt.Errorf("%w: %s", ErrAgentStopped, a.ID)
	}
	if a.deliveries == 0 {
		a.preIdle, a.preSince, a.preGen = a.idle, a.idleSince, a.eventGen
		a.delivered = false
	}
	a.deliveries++
	a.idle, a.idleSince = false, time.Time{}
	busyAt := a.busyGen
	return func(sent bool) {
		a.mu.Lock()
		defer a.mu.Unlock()
		a.deliveries--
		if sent {
			a.delivered = true
			// The child may already have reported the turn while the send
			// returned. Then nothing is pending, and a flag set now would
			// keep the reaper away for good.
			if a.busyGen == busyAt {
				a.pendingTurn = true
			}
		}
		if a.deliveries == 0 && !a.delivered && a.eventGen == a.preGen {
			a.idle, a.idleSince = a.preIdle, a.preSince
		}
	}, nil
}

// bookedEvent is the event type that records a booked mark in the agent's
// event log. Replay reads it back (replayEventsIntoAgent).
const bookedEvent = "recap_booked"

// MarkBooked records the cumulative usage that a recap booked against the
// parent. InFlightSpend reports only the usage past it.
//
// 🔑 The mark also goes to the agent's event log. The parent session keeps
// what it booked across a daemon restart, and the child's cumulative carries
// on from its session file. Without the mark on disk, a resumed child's first
// usage event counted the booked spend in flight a second time. The write is
// best effort: a lost mark costs a double count on the display, not a booking.
func (a *Agent) MarkBooked(u provider.Usage) {
	a.mu.Lock()
	same := a.booked == u
	a.booked = u
	a.mu.Unlock()
	if same || u == (provider.Usage{}) || a.EventLogPath == "" {
		return
	}
	// A recap books after the run ends, when this process no longer holds the
	// run lock, so another terva may have archived the agent. OpenEventLog
	// creates what is missing, and would rebuild agents/<id>/ around this one
	// line, with no meta.json for Reload to find. appendEventInExistingDir
	// creates the log but never its directory, so the kernel refuses the open
	// once an archive has removed the directory, with no window between a
	// check and the open.
	_ = appendEventInExistingDir(a.EventLogPath, NewEvent(bookedEvent, map[string]any{"booked": core.UsageToWire(u)}))
}

// bookedFromEvent reads the mark out of a recap_booked event.
func bookedFromEvent(ev Event) (provider.Usage, bool) {
	if ev.Type != bookedEvent {
		return provider.Usage{}, false
	}
	m, ok := ev.Data["booked"].(map[string]any)
	if !ok {
		return provider.Usage{}, false
	}
	u := usageFromMap(m)
	return u, u != (provider.Usage{})
}

// usagePast returns u minus booked, field by field, and never below zero. A
// child's usage is cumulative, so the part past the booked figure is what it
// spent since the recap.
func usagePast(u, booked provider.Usage) provider.Usage {
	sub := func(x, y int) int {
		if x < y {
			return 0
		}
		return x - y
	}
	subf := func(x, y float64) float64 {
		if x < y {
			return 0
		}
		return x - y
	}
	return provider.Usage{
		InputTokens:          sub(u.InputTokens, booked.InputTokens),
		OutputTokens:         sub(u.OutputTokens, booked.OutputTokens),
		CacheReadTokens:      sub(u.CacheReadTokens, booked.CacheReadTokens),
		CacheWriteTokens:     sub(u.CacheWriteTokens, booked.CacheWriteTokens),
		CostUSD:              subf(u.CostUSD, booked.CostUSD),
		CacheSavedUSD:        u.CacheSavedUSD - booked.CacheSavedUSD,
		ReasoningTokens:      sub(u.ReasoningTokens, booked.ReasoningTokens),
		ReasoningTokensKnown: u.ReasoningTokensKnown,
		ImageOutputTokens:    sub(u.ImageOutputTokens, booked.ImageOutputTokens),
	}
}

// OpenToolCall is one tool call that started and has no result yet.
type OpenToolCall struct {
	ID      string
	Name    string
	Started time.Time
}

// OpenTools returns the tool calls that started and have no result yet,
// oldest first.
func (a *Agent) OpenTools() []OpenToolCall {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.openToolsLocked()
}

// openToolsLocked returns the open tool calls, oldest first. The caller holds
// a.mu.
func (a *Agent) openToolsLocked() []OpenToolCall {
	if len(a.openTools) == 0 {
		return nil
	}
	out := make([]OpenToolCall, 0, len(a.openTools))
	for _, c := range a.openTools {
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].Started.Equal(out[j].Started) {
			return out[i].Started.Before(out[j].Started)
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// Progress returns the agent's monotonic counters and the timestamp of its
// most recent event (zero when nothing has arrived yet). Exported for the
// same reason Activity is: a dashboard reads it without holding the swarm.
func (a *Agent) Progress() (turns, toolCalls int, lastEvent time.Time) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.turns, a.toolCalls, a.lastEvent
}

// setLastAssistant records the child's latest assistant answer. A
// blank message is ignored so a stray empty assistant turn never
// clobbers real findings.
func (a *Agent) setLastAssistant(txt string) {
	txt = strings.TrimSpace(txt)
	if txt == "" {
		return
	}
	a.mu.Lock()
	a.lastAssistant = txt
	a.mu.Unlock()
}

// setUsage records the worker's cumulative usage. The value is the vendor's
// running session total (not a per-turn delta), so it REPLACES the stored
// figure rather than adding to it. A zero value is ignored, so an event with no
// usage never wipes a real one.
//
// Cumulative-not-delta is why a parent booking this must diff against what it
// last saw: a child emits one of these per turn, and adding them would count
// the same spend once per event.
//
// The change from the stored figure lands on the route the agent runs on now,
// so an agent that Remodel moved keeps what each route spent.
func (a *Agent) setUsage(u provider.Usage) {
	if u == (provider.Usage{}) {
		return
	}
	a.mu.Lock()
	seg := a.routeSpendLocked()
	// 🔑 usagePast, so no route ever holds a negative figure. A backend whose
	// figure drops, such as a process that starts its count again, adds
	// nothing here. The routes then sum to more than the usage, and a reader
	// that books them checks the sum first (AgentSnapshot.Routes).
	seg.Usage = seg.Usage.Add(usagePast(u, a.usage))
	a.usage = u
	a.costUSD = u.CostUSD
	a.mu.Unlock()
}

// RouteSpend is the part of an agent's usage that one route spent.
type RouteSpend struct {
	Provider  string
	Model     string
	Reasoning string
	// Usage is what the agent spent while it ran on this route.
	Usage provider.Usage
	// MaxPromptTokens is the prompt size of the largest single request the
	// agent sent on this route. It is zero for a backend that reports no
	// request of its own, such as one that prices a whole task at its end.
	MaxPromptTokens int
}

// routeSpendLocked returns the entry of the route the agent runs on now, and
// adds it when the route has none. The caller holds a.mu.
func (a *Agent) routeSpendLocked() *RouteSpend {
	now := RouteSpend{Provider: a.Provider, Model: a.Model, Reasoning: a.Reasoning}
	if a.replayRoute != nil {
		now = RouteSpend{Provider: a.replayRoute.Provider, Model: a.replayRoute.Model, Reasoning: a.replayRoute.Reasoning}
	}
	for i := range a.routes {
		r := &a.routes[i]
		if r.Provider == now.Provider && r.Model == now.Model && r.Reasoning == now.Reasoning {
			return r
		}
	}
	a.routes = append(a.routes, now)
	return &a.routes[len(a.routes)-1]
}

// noteRequest records the size of one request the agent sent, for the largest
// prompt of its route. u is that request's own usage, not a running total.
func (a *Agent) noteRequest(u provider.Usage) {
	n := u.PromptTokens()
	if n == 0 {
		return
	}
	a.mu.Lock()
	if seg := a.routeSpendLocked(); n > seg.MaxPromptTokens {
		seg.MaxPromptTokens = n
	}
	a.mu.Unlock()
}

// routeEvent is the event type that records a model change in the agent's
// event log. Replay reads it back (replayEventsIntoAgent), so the usage before
// the change stays on the route that spent it across a daemon restart.
const routeEvent = "route_changed"

func routeEventData(r RouteSpend) map[string]any {
	return map[string]any{"provider": r.Provider, "model": r.Model, "reasoning": r.Reasoning}
}

// routeFromEvent reads the two routes out of a route_changed event.
func routeFromEvent(ev Event) (from, to RouteSpend, ok bool) {
	if ev.Type != routeEvent {
		return RouteSpend{}, RouteSpend{}, false
	}
	read := func(key string) RouteSpend {
		m, _ := ev.Data[key].(map[string]any)
		p, _ := m["provider"].(string)
		mod, _ := m["model"].(string)
		r, _ := m["reasoning"].(string)
		return RouteSpend{Provider: p, Model: mod, Reasoning: r}
	}
	return read("from"), read("to"), true
}

// noteGuardNudge snapshots the child's current answer when the finalize
// guard re-prompts it. Keeps the newest pre-guard answer if the guard
// somehow fires more than once; ignores the no-answer-yet case.
func (a *Agent) noteGuardNudge() {
	a.mu.Lock()
	if a.lastAssistant != "" {
		a.preGuardAssistant = a.lastAssistant
	}
	a.mu.Unlock()
}

func (a *Agent) appendTranscript(chunk string) {
	chunk = strings.TrimRight(chunk, "\n")
	if chunk == "" {
		return
	}
	a.mu.Lock()
	for _, line := range strings.Split(chunk, "\n") {
		a.transcript = append(a.transcript, line)
	}
	// Bound the transcript so dashboards don't hold gigabytes for
	// long-running agents. 2000 lines is plenty for inspection;
	// the durable record lives in the agent's session file.
	const cap = 2000
	if len(a.transcript) > cap {
		a.transcript = a.transcript[len(a.transcript)-cap:]
	}
	a.mu.Unlock()
}

// newAgentID returns a short, readable identifier of the form
// "<slug>-<nano>". The slug is derived from the task text so dashboards
// stay readable; the nano suffix is only entropy, NOT a uniqueness
// guarantee — UnixNano()%1e6 is the sub-millisecond offset, which
// repeats every millisecond, so two spawns CAN mint the same id.
// Uniqueness is claimAgentID's job (it re-mints on collision under the
// swarm lock); nothing else may use this raw value as an identity.
func newAgentID(task string, now time.Time) string {
	slug := taskSlug(task)
	return fmt.Sprintf("%s-%d", slug, now.UnixNano()%1_000_000)
}

func taskSlug(task string) string {
	task = strings.ToLower(task)
	var b strings.Builder
	dash := false
	for _, r := range task {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
			dash = false
		default:
			if !dash && b.Len() > 0 {
				b.WriteByte('-')
				dash = true
			}
		}
		if b.Len() >= 24 {
			break
		}
	}
	out := strings.Trim(b.String(), "-")
	if out == "" {
		out = "agent"
	}
	return out
}
