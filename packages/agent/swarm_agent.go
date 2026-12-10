package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"terva.sh/terva/packages/agent/build"
	"terva.sh/terva/packages/agent/modes"
	"terva.sh/terva/packages/agent/permissions"
	"terva.sh/terva/packages/agent/swarm"
	"terva.sh/terva/packages/agent/workspace"
	"terva.sh/terva/packages/core"
	"terva.sh/terva/packages/envcompat"
	"terva.sh/terva/packages/provider"
)

// swarmChildRungs returns the host's rungs for this child's gate. A child
// that the supervisor marked as work of a chain that no person began gets
// the two rules of such work, and any other child gets none.
//
// 🚨 The mark comes from the supervisor, in the environment. No flag and no
// part of the task text carries it, so the model that wrote the task cannot
// set it and cannot clear it. A mark in the environment that the supervisor
// itself inherited marks the child too, which is the careful reading.
func swarmChildRungs(inbox, cwd string) []build.Rung {
	if envcompat.Get(swarm.UnattendedEnv) == "" {
		return nil
	}
	return workspace.UnattendedChildRungs(cwd, inbox)
}

// runSwarmAgentMode is the daemon-mode entry point used by every
// swarm-spawned terva subprocess. It's intentionally close in shape to
// runJSONMode but with two key differences:
//
//   - Lifetime: the process stays alive across many user turns. The
//     initial positional task (if any) is the first turn; subsequent
//     turns arrive through the inbox unix socket at args.SwarmAgent.
//
//   - Output: once the supervisor is gone, each emitted event that
//     swarm.Durable accepts is mirrored into events.jsonl (see
//     TERVA_SWARM_EVENT_LOG), so a separate terva process can /swarm
//     open this agent and replay its history even after the parent
//     that spawned us is long gone. tool_progress is not mirrored.
//
// The runner in packages/agent/swarm/runner.go is the only caller in
// production; tests use the stubchild binary under
// packages/agent/swarm/testdata/cmd/stubchild instead of the real model
// loop.
func runSwarmAgentMode(ctx context.Context, args build.Args, version string) error {
	if args.SwarmAgent == "" {
		return fmt.Errorf("--swarm-agent requires a socket path")
	}
	// The structured-deliverable contract rides the env (set by the
	// supervisor's runner), not a flag — adopt it before Resolve so the
	// deliver_result tool and its addendum are wired into this child.
	if s := envcompat.Get("SWARM_DELIVERABLE_SCHEMA"); s != "" {
		args.DeliverableSchema = json.RawMessage(s)
	}

	confirmGate, roSet := permissions.HeadlessConfirmGate(args.PermInputs())
	r, err := build.Resolve(args, true)
	if err != nil {
		return err
	}
	permissions.WarnRestrictedWorkspace(args.CWD, r.Trusted)
	permissions.WarnPersistentlyUnjailed(args.PermInputs())
	r.AdoptReadOnlySet(roSet)
	// A sub-agent is the most headless host there is — nobody is watching it
	// at all — so it is exactly where a blanket refusal strands work.
	build.InstallClassifier(confirmGate, r, args.Classifier, nil)
	extMgr, stopExt := setupNonInteractiveExtensions(ctx, args, &r, version)
	defer stopExt()

	hookEng := build.BuildHookEngine(args, r.Trusted)
	// A child of work that no person began holds the rules of that work on
	// its own gate. The gate of a model's call and the door of an
	// extension's host_tool_call take the same list, as in the daemon.
	rungs := swarmChildRungs(args.SwarmAgent, r.CWD)
	ag := r.NewAgent(build.BuildToolGate(hookEng, confirmGate, extMgr, rungs...), build.ExtensionFilters(ctx, extMgr)...)
	// nil differ: swarm sub-agents run concurrently sharing one workspace,
	// so per-sub-agent diffing would race and double-report; the parent
	// run's workspace_changed captures the net effect of the whole swarm.
	// nil task controller: a focused sub-agent doesn't carry its own task board.
	wireNonInteractiveAgentExtHooks(ctx, ag, extMgr, confirmGate, hookEng, nil, nil, rungs...)
	sess, _ := openOrCreateSession(args, r, ag, version)
	defer sess.Close()
	// Stream every message, usage row, compaction, and image exclusion to disk
	// as it happens — the same durable persistence ACP, rpc --session, the
	// workspace daemon, and the bot daemon all wire. A swarm child is a
	// long-lived headless front end like those, but was the one that instead
	// batched its whole transcript out after the task finished. Two costs:
	//
	//   - Nothing could read a sub-agent while it worked. session_inspect on a
	//     running child found a file holding only its meta row, so a coordinator
	//     watching one had no way in until the task ended.
	//   - The batch write indexed into a slice that compaction could move.
	//     PromptWithPolicy auto-compacts mid-task; compaction REPLACES the
	//     message slice with a shorter one, so a `for i := start; i < len(msgs)`
	//     catch-up either wrote messages that no longer sat at those indices or,
	//     once the compacted slice was shorter than start, wrote nothing at all
	//     — losing the entire task's transcript in the case that needed it most.
	//
	// Observers are registered AFTER openOrCreateSession has replayed any prior
	// transcript onto the agent, so a resumed child does not rewrite what it
	// just loaded (the ordering rpc.go relies on too).
	build.WireHeadlessSessionPersist(ag, sess)
	// The shared session-binding event. A swarm child has no task board
	// (wireNonInteractiveAgentExtHooks is handed a nil controller for it), so
	// that field is nil here — visible as a decision rather than an omission.
	build.BindSession(build.SessionBinding{Agent: ag, Ext: extMgr, Session: sess})

	// Open the inbox listener BEFORE emitting agent_ready so the
	// supervisor can dial through on the very first send. The
	// swarm supervisor's Inbox.SendInput retries dialing for a
	// short window, but emitting ready first and then listening
	// would still race in tight loops.
	ln, err := swarm.Listen(args.SwarmAgent)
	if err != nil {
		return fmt.Errorf("swarm-agent listen: %w", err)
	}
	defer ln.Close()

	// Event log is owned by the supervisor's runner via stdout, but
	// the daemon also writes a redundant copy here when the runner's
	// pipe is closed (e.g. parent terva exited but the agent is still
	// running headless). The env var is set by the runner; if it's
	// empty we silently skip the second mirror.
	var logMirror *swarm.EventLog
	if path := envcompat.Get("SWARM_EVENT_LOG"); path != "" {
		logMirror, _ = swarm.OpenEventLog(path)
	}
	if logMirror != nil {
		defer logMirror.Close()
	}

	em := newSwarmEmitter(os.Stdout, logMirror)

	ready := map[string]any{
		"version": version,
		"cwd":     r.CWD,
		"model":   r.Model,
	}
	// The event log then says which rules this child worked under.
	if len(rungs) > 0 {
		ready["unattended"] = true
	}
	em.emit("agent_ready", ready)

	// turnCtx is the per-turn context. We keep a per-process
	// cancel so the "cancel" inbox message can interrupt an
	// in-flight turn without tearing down the whole daemon.
	var (
		mu       sync.Mutex
		turnCtx  context.Context = ctx
		cancelFn context.CancelFunc
		busyTurn bool
		turnNo   int
		// turnDone wakes the inbox loop when a turn finishes, so a
		// pending graceful drain can re-check "is a turn still in
		// flight?" without polling. Buffered + non-blocking send.
		turnDone = make(chan struct{}, 1)
	)

	runOne := func(prompt string) {
		mu.Lock()
		if busyTurn {
			// Drop concurrent turns rather than queuing. The
			// supervisor protocol assumes one outstanding turn per
			// agent; if a user really wants to interrupt and start
			// another, they should send "cancel" first.
			mu.Unlock()
			em.emit("error", map[string]any{"error": "agent busy; send 'cancel' first"})
			return
		}
		busyTurn = true
		turnNo++
		step := turnNo
		turnCtx, cancelFn = context.WithCancel(ctx)
		c := turnCtx
		mu.Unlock()

		em.emit("turn_start", map[string]any{"step": step})

		sink := func(ev core.AgentEvent) {
			em.emit(ev.Type(), modes.EventToJSON(ev))
		}

		// PromptWithPolicy gives swarm subagents the same turn policy
		// interactive/json/rpc users get: pre-turn auto-compact when a
		// resumed transcript is near the window, and a compact-and-retry
		// on HTTP 413. A long-running subagent would otherwise bounce off
		// the context limit with no recovery. Compaction surfaces as
		// compact_start/compact_end events the supervisor ignores — and, via
		// the observer wired above, as a compaction row in the transcript.
		// Persistence is observer-driven, so there is no post-turn catch-up
		// write here; adding one back would duplicate every message.
		err := ag.PromptWithPolicy(c, prompt, nil, sink)

		// task_end is the explicit task-completion event the
		// supervisor watches for (one whole ag.Prompt round). It is
		// distinct from the core agent's per-turn turn_end events
		// (which carry "stop", not "step"); see swarm.taskLevelTurnEnd.
		end := map[string]any{
			"step":  step,
			"error": errString(err),
		}
		// The class lets the swarm tell a failure that another model could
		// fix from a rate limit, a usage limit or a credential failure. The
		// swarm reads the class, never the text.
		if class := core.TurnErrorClass(err); class != "" {
			end["error_class"] = class
		}
		if c.Err() != nil {
			// A cancelled prompt was asked to stop. A talkoot does not pause
			// a member for it, as it does for a failure. The test is the
			// turn's context, because a cancel can come back as a provider
			// error that is not context.Canceled.
			end["interrupted"] = true
		}
		em.emit("task_end", end)

		mu.Lock()
		busyTurn = false
		cancelFn = nil
		mu.Unlock()
		// Wake the inbox loop so a pending drain can finish.
		select {
		case turnDone <- struct{}{}:
		default:
		}
	}

	// Initial task: run before processing the inbox so the agent
	// "starts working" the moment it boots, matching what users
	// expect from `/swarm new <task>`.
	if args.Prompt != "" {
		go runOne(args.Prompt)
	}

	// Inbox loop: one supervisor message at a time. We don't spawn
	// a goroutine per turn because runOne already serialises them
	// via the busyTurn flag; doing the dispatch on the main
	// goroutine keeps the daemon's lifecycle easy to follow.
	//
	// Graceful drain: on a shutdown message we stop accepting new
	// turns and abort any in-flight one, then exit cleanly once it
	// has finished (emitting its task_end). The parent backstops with
	// a context cancel if we take too long (Swarm.Stop / cfg.StopGrace).
	draining := false
	for {
		// If we're draining and no turn is in flight, we're done.
		mu.Lock()
		busy := busyTurn
		mu.Unlock()
		if draining && !busy {
			em.emit("agent_stopped", map[string]any{"reason": "shutdown"})
			return nil
		}

		select {
		case <-ctx.Done():
			em.emit("agent_stopped", map[string]any{"reason": "cancelled"})
			return ctx.Err()
		case <-turnDone:
			// A turn just finished; loop re-checks the drain condition.
			continue
		case msg, ok := <-ln.Lines():
			if !ok {
				em.emit("agent_stopped", map[string]any{"reason": "inbox-closed"})
				return nil
			}
			kind, text := swarm.ParseInboxLine(msg)
			switch kind {
			case "shutdown":
				// Begin draining: refuse new turns and abort the
				// in-flight one so we exit promptly with clean events.
				draining = true
				mu.Lock()
				if cancelFn != nil {
					cancelFn()
				}
				mu.Unlock()
			case "cancel":
				mu.Lock()
				if cancelFn != nil {
					cancelFn()
				}
				mu.Unlock()
			case "user":
				if draining {
					em.emit("error", map[string]any{"error": "agent draining; ignoring new turn"})
					continue
				}
				go runOne(text)
			default:
				em.emit("error", map[string]any{
					"message": "unknown supervisor message: " + truncateForLog(msg, 200),
				})
			}
		}
	}
}

// swarmEmitter serialises events to stdout and (optionally) to a
// durable log file. Concurrent goroutines call emit so we have to
// hold a mutex around the encoder.
type swarmEmitter struct {
	mu     sync.Mutex
	w      *os.File
	mirror *swarm.EventLog

	// orphan flips true the first time a stdout write fails (broken
	// pipe — the supervisor died). Until then the mirror stays
	// dormant: the supervisor is the canonical writer to events.jsonl
	// (it parses our stdout and Append()s each event itself). Writing
	// from both sides used to land every event in the log twice,
	// which showed up as a fully-duplicated transcript the next time
	// the agent was reloaded — the exact "why is everything doubled"
	// bug. Once orphaned the mirror takes over so the events still
	// land on disk for the next reload.
	orphan bool
}

func newSwarmEmitter(w *os.File, mirror *swarm.EventLog) *swarmEmitter {
	return &swarmEmitter{w: w, mirror: mirror}
}

func (e *swarmEmitter) emit(typ string, data map[string]any) {
	if data == nil {
		data = map[string]any{}
	}
	data["type"] = typ
	data["time"] = time.Now().Format(time.RFC3339Nano)

	e.mu.Lock()
	defer e.mu.Unlock()

	if !e.orphan {
		// Encode to a buffer first so we can detect the stdout write
		// error — json.Encoder swallows partial writes silently, but
		// a direct Write on *os.File returns broken-pipe immediately.
		line, err := json.Marshal(data)
		if err == nil {
			line = append(line, '\n')
			if _, werr := e.w.Write(line); werr != nil {
				// Supervisor's stdout pipe is gone (parent terva exited
				// but we kept running). Switch to mirror-only mode so
				// subsequent events still get persisted; also retro-
				// actively log this very event to the mirror so it
				// doesn't get lost in the handoff.
				e.orphan = true
			}
		}
	}

	if e.orphan && e.mirror != nil {
		// Drop "type" + "time" out of data into Event fields so the
		// mirror file matches what the supervisor would have written.
		flat := map[string]any{}
		for k, v := range data {
			if k == "type" || k == "time" {
				continue
			}
			flat[k] = v
		}
		_ = e.mirror.Append(swarm.NewEvent(typ, flat))
	}
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func truncateForLog(s string, n int) string {
	if len(s) <= n {
		return s
	}
	if n <= 3 {
		return strings.Repeat(".", n)
	}
	return s[:n-3] + "..."
}

// _ keeps the provider import used; provider types may surface
// through ag.OnEvent / modes.EventToJSON in future iterations.
var _ provider.Content = provider.TextBlock{}
