package swarm

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"terva.sh/terva/packages/agent/procenv"
	"terva.sh/terva/packages/core"
	"terva.sh/terva/packages/privfs"
	"terva.sh/terva/packages/provider"
	"terva.sh/terva/packages/provider/lineframe"
)

// execRunner spawns `terva --swarm-agent <inbox> --session <path>` in
// the host's working directory (Agent.Dir, which is always the parent
// terva's RepoRoot) and consumes its JSONL event stream on stdout.
//
// Why a long-lived daemon and not `terva --print`: the supervisor and
// the user expect agents to keep accepting follow-up prompts. A
// one-shot subprocess can't do that; this design gives each swarm
// agent a persistent session file plus an inbox socket the parent
// writes to, mirroring Claude Code's "Agents view" model.
//
// Events flow:
//
//	child stdout  -->  decoder  -->  EventLog (events.jsonl)
//	                              -->  Sink (Activity/Transcript)
//
// The on-disk log is the durable record. The Sink updates are an
// in-memory mirror so the dashboard doesn't have to tail the file
// for the parent's own agents. /swarm open in a separate terva would
// read the log directly.
type execRunner struct {
	agent *Agent

	// Command overrides the default `terva --swarm-agent ...`
	// invocation. Tests set this to a fake binary (or `go run`
	// against a tiny stub program) so the supervisor logic can be
	// tested without a real child. Production code leaves it nil.
	Command []string

	// SessionPath is the agent's session file. Empty means "defer
	// to r.agent.SessionPath", which Swarm.Spawn always populates
	// with <swarm-root>/agents/<id>/session.json. Tests that
	// hand-build an Agent without going through Spawn must set
	// one of the two; the runner refuses to invent a fallback
	// because the only plausible one (<Dir>/.terva/session.json)
	// would litter the user's repo — every agent's Dir points
	// at it directly.
	SessionPath string

	// reviews counts the review requests of a child with the mark of
	// unattended work (WithReviews).
	reviews func(n int) string
}

// ExecOption sets one part of the native runner.
type ExecOption func(*execRunner)

// WithReviews gives the runner the host's count of review requests. The
// runner asks it for each question on the review socket of a child that
// has the mark of unattended work. count returns why the requests are
// refused, in the words the child's model reads, or an empty text when it
// counted them.
//
// A runner with no count serves no socket, and such a child's review
// requests are each refused.
func WithReviews(count func(n int) string) ExecOption {
	return func(r *execRunner) { r.reviews = count }
}

// NewExecRunner builds the default native runner — the `terva --swarm-agent`
// child. Exported so a host that installs its OWN Config.NewRunner (to route
// some agents to a foreign backend by Agent.Backend) can still fall back to the
// native path for the agents that have no backend, which is every agent unless
// someone asked otherwise. Without this the host's NewRunner would have to
// reach for the unexported execRunner it cannot name.
func NewExecRunner(a *Agent, opts ...ExecOption) Runner {
	r := &execRunner{agent: a}
	for _, o := range opts {
		o(r)
	}
	return r
}

// IngestEvent is the post-parse bookkeeping every runner shares: append the
// event to the durable log, mirror it into the in-memory sink, and fan a
// TASK-level turn_end up to any OnTurnEnd subscriber on the agent.
//
// It exists as a seam because there are now TWO runners producing swarm events
// — the native execRunner, which parses its child's own JSONL, and a bridging
// runner in another package that TRANSLATES a foreign CLI's stream into these
// same events. Both must record identically (same durable log, same sink
// updates, same once-per-task callback), and the only way to guarantee that is
// one function. A foreign-backend runner cannot reach applyEventToSink or the
// agent's mutex from outside the package; this is the door it comes through.
//
// The OnTurnEnd fan-out filters the core agent's intermediate per-turn turn_ends
// (taskLevelTurnEnd), so the callback fires exactly once per ag.Prompt — the
// distinction auto-swarm relies on to summarise as each initial task completes,
// not after the sub-agent's first tool call.
func IngestEvent(ev Event, log *EventLog, sink Sink, a *Agent) {
	if log != nil {
		_ = log.Append(ev)
	}
	applyEventToSink(ev, sink)
	if a != nil {
		// Advance the progress counters. Every event counts as a heartbeat,
		// so this is unconditional — unlike cost, which only some carry.
		a.noteProgress(ev)
		// Record the worker's cumulative spend as it flows by, so the snapshot
		// shows current cost. Both event shapes are cumulative — see setCost —
		// so this is last-wins, never a sum.
		if u, ok := costFromEvent(ev); ok {
			a.setUsage(u)
		}
		if u, ok := requestFromEvent(ev); ok {
			a.noteRequest(u)
		}
	}
	if a != nil {
		a.mu.Lock()
		fn := a.OnEvent
		a.mu.Unlock()
		if fn != nil {
			fn(ev)
		}
	}
	if step, errMsg, ok := taskLevelTurnEnd(ev); ok && a != nil {
		// Derive the structured deliverable (schema spawns only) BEFORE the
		// OnTurnEnd fan-out, so a recap subscriber reading the snapshot in
		// its callback sees the validated document, not a race.
		a.captureDeliverable()
		class, _ := ev.Data["error_class"].(string)
		if stopped, _ := ev.Data["interrupted"].(bool); stopped {
			class = TurnInterrupted
		}
		a.mu.Lock()
		a.turnErrClass = class
		fn := a.OnTurnEnd
		a.mu.Unlock()
		if fn != nil {
			go fn(step, errMsg)
		}
	}
}

// costFromEvent pulls a worker's cumulative spend out of an event, honouring
// the two shapes the backends produce:
//
//   - a usage event's nested cumulative.cost_usd — the terva/native route. The
//     rpc wire and the native child both emit a core.WireEvent `usage` event
//     every turn, so cost lights up for any backend whose stream IS terva's
//     vocabulary, and updates LIVE as the run spends rather than only at the
//     terminal event.
//   - a task_end's top-level cost_usd — the claude route, where the foreign
//     result envelope's cumulative total_cost_usd is the only cost signal (its
//     stream emits no per-turn usage we can read), synthesised onto task_end by
//     the claude translator.
//
// Both numbers are cumulative session totals, not per-turn deltas.
func costFromEvent(ev Event) (provider.Usage, bool) {
	switch ev.Type {
	case "usage":
		// The `usage` event carries the child's whole cumulative, not just its
		// price. Reading only cost_usd was enough while the figure never left
		// the dashboard; it is not enough to book against a parent session,
		// whose totals are tokens AND dollars.
		if cum, ok := ev.Data["cumulative"].(map[string]any); ok {
			u := usageFromMap(cum)
			if u != (provider.Usage{}) {
				return u, true
			}
		}
	case "task_end":
		// A foreign backend may price its work without reporting tokens at
		// all. Cost alone is honest — zero tokens beside a real dollar figure
		// says "not reported", which is true.
		if cost, ok := ev.Data["cost_usd"].(float64); ok && cost > 0 {
			return provider.Usage{CostUSD: cost}, true
		}
	}
	return provider.Usage{}, false
}

// requestFromEvent pulls the usage of one request out of a usage event. It is
// the event's own figure beside the running total that costFromEvent reads,
// and its prompt size is what the largest prompt of a route is measured from.
func requestFromEvent(ev Event) (provider.Usage, bool) {
	if ev.Type != "usage" {
		return provider.Usage{}, false
	}
	m, ok := ev.Data["usage"].(map[string]any)
	if !ok {
		return provider.Usage{}, false
	}
	u := usageFromMap(m)
	return u, u != (provider.Usage{})
}

// usageFromMap decodes the wire's cumulative object.
//
// It routes through core.WireUsage rather than reading keys by hand, because
// reading keys by hand is what broke. This function used to pull
// `input_tokens`, `output_tokens`, `cache_read_tokens` and `cache_write_tokens`
// — which are provider.Usage's SESSION-ROW json tags — off a payload the child
// encodes with core.UsageToWire, whose tags are `input`, `output`, `cache_read`
// and `cache_write`. No terva child has ever emitted the vocabulary this
// function was reading.
//
// Nothing errored, so nothing noticed. Every delegated token count in the
// product was a hard zero: Swarm.InFlightSpend, RecordDelegatedUsage, and
// terva_status's `delegated` / `delegated_in_flight`. For a subscription-backed
// child, which reports cost_usd 0, the whole Usage decoded to the zero value,
// costFromEvent's `u != provider.Usage{}` guard failed, and the child's ENTIRE
// spend was never recorded — the exact failure delegated usage was built to
// eliminate. And swarm/agent.go's comment reading zero-tokens-beside-dollars as
// "the backend did not report tokens" was false precisely for the backend terva
// ships.
//
// Re-marshalling costs one small allocation per usage event and buys the
// guarantee that this decoder and core's encoder cannot disagree about a field
// name again.
func usageFromMap(m map[string]any) provider.Usage {
	b, err := json.Marshal(m)
	if err != nil {
		return provider.Usage{}
	}
	var w core.WireUsage
	if err := json.Unmarshal(b, &w); err != nil {
		return provider.Usage{}
	}
	return core.UsageFromWire(w)
}

// swarmAgentArgsOpts captures every dynamic input to swarmAgentArgs
// so future per-agent overrides (e.g. tools, reasoning) can be added
// without churning the signature. The fields map 1:1 onto child CLI
// flags; empty values omit the flag entirely and let the child
// resolve a default the same way a normal `terva` invocation does.
type swarmAgentArgsOpts struct {
	Exe         string
	Dir         string
	SessionPath string
	InboxPath   string
	Task        string
	Model       string
	Provider    string
	Reasoning   string
	Persona     string
	Experience  string
	Substrate   string
	Card        string
}

// defaultChildArgs builds the argv execRunner uses when its Command
// override is empty. Centralised so the spawn-vs-resume decision
// (whether to pass the original Task as a positional) lives in one
// place that tests can hit directly without going through Run's
// side effects.
//
// On Spawn (Resuming==false) we pass the task so the child's first
// turn runs immediately. On Resume (Resuming==true) we omit it: the
// child reopens the existing session file, loads the prior
// conversation, and just waits on the inbox for the next prompt.
// Re-firing the task on every resume produces a duplicate turn that
// collides with whatever the user types next, surfacing the
// "agent busy; send 'cancel' first" error between two assistant
// messages — which is exactly the bug this helper fixes.
func defaultChildArgs(exe string, a *Agent, sessionPath, inboxPath string) []string {
	task := a.Task
	if a.Resuming {
		task = ""
	}
	return swarmAgentArgs(swarmAgentArgsOpts{
		Exe:         exe,
		Dir:         a.Dir,
		SessionPath: sessionPath,
		InboxPath:   inboxPath,
		Task:        task,
		Model:       a.Model,
		Provider:    a.Provider,
		Reasoning:   a.Reasoning,
		Persona:     a.Persona,
		Experience:  a.Experience,
		Substrate:   a.Substrate,
		Card:        a.Card,
	})
}

// swarmAgentArgs builds the argv used when execRunner.Command is
// empty. Pulled out so tests can lock in the flag set without
// actually spawning a subprocess.
func swarmAgentArgs(opts swarmAgentArgsOpts) []string {
	args := []string{
		opts.Exe,
		"--swarm-agent", opts.InboxPath,
		"--session", opts.SessionPath,
		"--cwd", opts.Dir,
	}
	if opts.Model != "" {
		args = append(args, "--model", opts.Model)
	}
	if opts.Provider != "" {
		args = append(args, "--provider", opts.Provider)
	}
	if opts.Reasoning != "" {
		args = append(args, "--reasoning", opts.Reasoning)
	}
	if opts.Persona != "" {
		// Flag, so it must precede the positional task below.
		args = append(args, "--persona", opts.Persona)
	}
	// Immersive boot-spec flags (all must precede the positional task). The
	// experience values mirror agent.ExperienceChat/Play; the swarm package
	// stays free of an import cycle by matching the wire strings directly.
	switch opts.Experience {
	case "chat":
		args = append(args, "--chat")
	case "play":
		args = append(args, "--play")
	}
	if opts.Substrate != "" {
		args = append(args, "--substrate", opts.Substrate)
	}
	if opts.Card != "" {
		args = append(args, "--card", opts.Card)
	}
	if opts.Task != "" {
		// First task is positional so the child treats it as the
		// initial user turn; subsequent turns arrive via the inbox.
		args = append(args, opts.Task)
	}
	return args
}

func (r *execRunner) Run(ctx context.Context, sink Sink) error {
	// SessionPath resolution order:
	//   1. explicit r.SessionPath set by the test / caller
	//   2. r.agent.SessionPath baked in by Swarm.Spawn — the
	//      production path. Always lives under
	//      <swarm-root>/agents/<id>/session.json so the per-
	//      agent state is entirely outside the working tree.
	//      Crucial because Agent.Dir points at the user's repo;
	//      any .terva/ scratch directory under Dir would litter
	//      their source tree.
	//
	// There is no third fallback. If neither path is set we
	// refuse to start instead of inventing a directory; that
	// way a misconfigured caller fails loudly the first time
	// instead of silently dumping session data into someone's
	// repo.
	sessionPath := r.SessionPath
	if sessionPath == "" {
		sessionPath = r.agent.SessionPath
	}
	if sessionPath == "" {
		return fmt.Errorf("swarm: agent missing session path (set SpawnRequest via Swarm.SpawnReq, or hand-build Agent with SessionPath populated)")
	}
	if err := privfs.MkdirAll(filepath.Dir(sessionPath)); err != nil {
		return fmt.Errorf("session dir: %w", err)
	}

	inboxPath := r.agent.InboxPath
	logPath := r.agent.EventLogPath
	if logPath == "" {
		return fmt.Errorf("swarm: agent missing event log path")
	}
	log, err := OpenEventLog(logPath)
	if err != nil {
		return err
	}
	defer log.Close()

	args := r.Command
	if len(args) == 0 {
		exe, err := os.Executable()
		if err != nil {
			return fmt.Errorf("locate self: %w", err)
		}
		args = defaultChildArgs(exe, r.agent, sessionPath, inboxPath)
	}

	cmd := exec.CommandContext(ctx, args[0], args[1:]...)
	cmd.Dir = r.agent.Dir
	// Sanitized base env: swarm children are usually terva itself,
	// but custom child argv is possible and either way loader
	// injection vars stop here (see procenv).
	cmd.Env = append(procenv.Inherited(),
		"TERVA_SWARM_AGENT_ID="+r.agent.ID,
		"TERVA_SWARM_EVENT_LOG="+logPath,
	)
	// The structured-deliverable contract rides the env, not argv: a schema
	// is a multi-line JSON blob that has no business being a positional or
	// a flag value in `ps` output. The child bootstrap reads it back and
	// wires the deliver_result tool + contract addendum from it.
	if len(r.agent.Schema) > 0 {
		cmd.Env = append(cmd.Env, "TERVA_SWARM_DELIVERABLE_SCHEMA="+string(r.agent.Schema))
	}
	// The mark of unattended work goes the same way, and never in a flag
	// that a model's task text could carry. The socket is open before the
	// child starts, so its first question finds it.
	if r.agent.Unattended != nil {
		cmd.Env = append(cmd.Env, "TERVA_"+UnattendedEnv+"=1")
		if r.reviews != nil {
			srv, err := serveReviews(ReviewSocketPath(inboxPath), r.reviews)
			if err != nil {
				return fmt.Errorf("swarm: review socket: %w", err)
			}
			defer srv.Close()
		}
	}

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return err
	}

	// "spawning" is briefly shown until the first event arrives;
	// the child's "spawned" lifecycle event then overwrites it.
	sink.Activity("starting")
	if err := cmd.Start(); err != nil {
		return err
	}

	// stdout: parsed as JSONL. Every well-formed event is appended
	// to the durable log AND forwarded to the in-memory sink so the
	// dashboard updates without having to tail the file. Malformed
	// lines are surfaced as plain transcript so they don't vanish.
	done := make(chan struct{}, 2)
	go func() {
		defer func() { done <- struct{}{} }()
		// lineframe, not an unbounded ReadBytes: this is a child process's
		// stdout — a wire peer — and a runaway line would be buffered whole into
		// the orchestrator's heap. RECOVER, because the stream is multiplexed:
		// one oversized event must not cost every event after it.
		dec := lineframe.NewReader(stdout, lineframe.DefaultMaxBytes, func(msg string) {
			sink.Transcript("stdout: " + msg)
			_ = log.Append(NewEvent("stdout", map[string]any{"text": msg}))
		})
		for {
			raw, err := dec.Read()
			if len(raw) > 0 {
				trimmed := strings.TrimRight(string(raw), "\r\n")
				if trimmed == "" {
					goto next
				}
				if ev, ok := parseEventLine(trimmed); ok {
					// The shared post-parse bookkeeping — durable log, in-memory
					// sink, and the task-level OnTurnEnd fan-out. A bridging
					// runner in another package (one translating a FOREIGN CLI's
					// stream into swarm events) calls the same helper, so the two
					// paths cannot drift.
					IngestEvent(ev, log, sink, r.agent)
				} else {
					// Non-JSON output. Keep it as transcript so an
					// accidental fmt.Println in the child still
					// shows up in the dashboard, and log a
					// lifecycle event so the durable record stays
					// in sync.
					sink.Transcript(trimmed)
					_ = log.Append(NewEvent("stdout", map[string]any{"text": trimmed}))
				}
			}
		next:
			if err != nil {
				return
			}
		}
	}()

	// stderr: lifecycle/error chatter from the child. Every line
	// is mirrored as a stderr event in the durable log AND surfaced
	// in the transcript so users can diagnose a failing agent
	// without leaving the dashboard.
	go func() {
		defer func() { done <- struct{}{} }()
		// Bounded for the same reason as stdout. Diagnostic chatter is still a
		// peer's output: a child stuck printing without a newline would grow
		// this buffer without limit.
		br := lineframe.NewReader(stderr, lineframe.DefaultMaxBytes, func(msg string) {
			sink.Transcript("stderr: " + msg)
		})
		for {
			raw, err := br.Read()
			if txt := strings.TrimRight(string(raw), "\r\n"); txt != "" {
				sink.Transcript("stderr: " + txt)
				_ = log.Append(NewEvent("stderr", map[string]any{"text": txt}))
			}
			if err != nil {
				return
			}
		}
	}()

	<-done
	<-done

	err = cmd.Wait()
	exit := 0
	if ee, ok := err.(*exec.ExitError); ok {
		exit = ee.ExitCode()
	}
	if err != nil && ctx.Err() != nil {
		_ = log.Append(NewEvent("agent_stopped", map[string]any{"reason": "cancelled"}))
		return ctx.Err()
	}
	if err != nil {
		_ = log.Append(NewEvent("agent_stopped", map[string]any{"reason": "exit", "code": exit, "error": err.Error()}))
		return err
	}
	_ = log.Append(NewEvent("agent_stopped", map[string]any{"reason": "exit", "code": 0}))
	sink.Activity("done")
	return nil
}

// TaskTurnEnd reports whether ev is an event that fires the agent's
// OnTurnEnd, and the step and error that OnTurnEnd receives for it. OnEvent
// sees that event before the OnTurnEnd goroutine starts.
func TaskTurnEnd(ev Event) (step int, errMsg string, ok bool) {
	return taskLevelTurnEnd(ev)
}

// LastTaskEnd reads an agent's event log for how its newest task ended.
//
// ok is false when the newest task has no end in the log, which is a child
// that died or was killed in the middle of it. interrupted is true when the
// child was asked to stop before the task finished, which is what a shutdown
// of the host does. Only a task end with interrupted false is a task that ran
// to its own end, and errMsg is then the error it ended with, if any.
//
// 🔑 The log is the evidence because the status is not. A graceful shutdown
// leaves every child as done, whether its task finished or not.
//
// 🚨 The scan stops at the first sign of work, and reads that as no end. A
// child can finish one task, take a second, and die in it. The end of the
// first task is then in the log, and it is not the end of the newest one. A
// turn start or a user message with no task end after it is a task in
// progress.
//
// ⚠️ A backend that logs neither event for its work cannot show a second task
// that has no end. Its older end is then read as the newest.
func LastTaskEnd(evs []Event) (errMsg string, interrupted, ok bool) {
	for i := len(evs) - 1; i >= 0; i-- {
		if errMsg, interrupted, ok, done := taskEndVerdict(evs[i]); done {
			return errMsg, interrupted, ok
		}
	}
	return "", false, false
}

// taskEndVerdict is LastTaskEnd's rule for one event, read newest first.
// done reports that ev decides the answer. LastTaskEndInLog reads the file
// backward with the same rule.
func taskEndVerdict(ev Event) (errMsg string, interrupted, ok, done bool) {
	if _, e, is := taskLevelTurnEnd(ev); is {
		stopped, _ := ev.Data["interrupted"].(bool)
		return e, stopped, true, true
	}
	switch ev.Type {
	case "turn_start", "user_message":
		return "", false, false, true
	}
	return "", false, false, false
}

// taskLevelTurnEnd reports whether ev marks a swarm task completing —
// one whole ag.Prompt round returning — as opposed to the core
// agent's per-turn turn_end events fired after every internal turn of
// its tool-calling loop. The distinction matters: treating a per-turn
// turn_end as task completion made the auto-swarm watcher declare a
// sub-agent "finished" right after its first tool call, flushing a
// premature summary and dropping the watch before the real completion.
//
// The child emits a dedicated "task_end" event (step + error) for
// this. We also still recognise the legacy form — a "turn_end"
// carrying a "step" field — so replaying an old events.jsonl written
// before task_end existed keeps working. The core agent's per-turn
// turn_ends carry "stop" instead of "step", so they're never mistaken
// for task completion.
//
// Returns the step and error string when ok is true.
func taskLevelTurnEnd(ev Event) (step int, errMsg string, ok bool) {
	switch ev.Type {
	case "task_end":
		// Current form: explicit, unambiguous task completion.
	case "turn_end":
		// Legacy form: distinguished from a core per-turn turn_end
		// only by the presence of "step".
		if _, has := ev.Data["step"]; !has {
			return 0, "", false
		}
	default:
		return 0, "", false
	}
	s, _ := ev.Data["step"].(float64)
	e, _ := ev.Data["error"].(string)
	return int(s), e, true
}

// parseEventLine attempts to decode one JSONL line as an Event.
// Returns ok=false for non-JSON or JSON without a "type" field.
func parseEventLine(line string) (Event, bool) {
	if len(line) == 0 || line[0] != '{' {
		return Event{}, false
	}
	var ev Event
	if err := json.Unmarshal([]byte(line), &ev); err != nil {
		return Event{}, false
	}
	if ev.Type == "" {
		return Event{}, false
	}
	if ev.Time.IsZero() {
		ev.Time = time.Now()
	}
	return ev, true
}

// eventMessageContent extracts the content blocks of a user/assistant message
// event. The canonical shape (core.WireEvent) nests them under "message";
// durable logs written before the serializer unification carried them flat
// under "content", so both are read — old events.jsonl files replay forever.
//
// Package-level, and called by BOTH the live sink path and the replay path,
// because it was a closure inside applyEventToSink and the replay path
// re-implemented it. The copy only ever learned the LEGACY flat shape, so
// replaying a CURRENT events.jsonl recovered nothing at all: a detached agent
// came back with an empty transcript and no last answer. Every existing replay
// test fed the flat shape and passed vacuously.
func eventMessageContent(data map[string]any) ([]any, bool) {
	if m, ok := data["message"].(map[string]any); ok {
		c, ok := m["content"].([]any)
		return c, ok
	}
	c, ok := data["content"].([]any)
	return c, ok
}

// applyEventToSink translates an Event into Sink updates. Only a
// few event types are interpreted; the rest still land in the
// durable log via the caller.
func applyEventToSink(ev Event, sink Sink) {
	switch ev.Type {
	case "assistant_message":
		var parts []string
		if c, ok := eventMessageContent(ev.Data); ok {
			for _, blk := range c {
				m, _ := blk.(map[string]any)
				if t, _ := m["type"].(string); t == "text" {
					if txt, _ := m["text"].(string); txt != "" {
						sink.Transcript(txt)
						parts = append(parts, txt)
					}
				}
			}
		}
		// Record the whole message as this agent's latest answer, so the
		// auto-swarm recap can surface real findings rather than a tail of
		// interleaved tool output. Skip empty (tool-only) turns.
		if len(parts) > 0 {
			sink.Result(strings.Join(parts, "\n"))
		}
		sink.Activity("idle")
	case "user_message":
		if c, ok := eventMessageContent(ev.Data); ok {
			for _, blk := range c {
				m, _ := blk.(map[string]any)
				if t, _ := m["type"].(string); t == "text" {
					if txt, _ := m["text"].(string); txt != "" {
						sink.Transcript("user: " + txt)
						// The finalize guard re-prompting the child: the
						// answer it already gave is its deliverable — pin
						// it so a housekeeping reply can't clobber the
						// recap findings.
						if IsOpenWorkGateNudge(txt) {
							sink.GuardNudge()
						}
					}
				}
			}
		}
	case "turn_start":
		sink.Activity("thinking")
	case "tool_call":
		if name, _ := ev.Data["name"].(string); name != "" {
			sink.Activity("tool: " + truncate(name, 60))
		}
	case "tool_result":
		sink.Activity("idle")
	case "turn_end", "task_end":
		sink.Activity("idle")
	case "agent_ready":
		// This event also carries "backend" + the probed CLI "version" in
		// ev.Data — free from the child's init, no extra probe. We only mark
		// idle today; the version reaches nowhere but the durable event log.
		// Capture it onto the Agent/snapshot if a dashboard tile ever wants
		// "backend vX.Y.Z" — see docs/proposals/archive/external-agent-workers.md,
		// "Named, not built — the snapshot's other worker fields".
		sink.Activity("idle")
	case "agent_stopped":
		// terminal status is decided by Swarm.run from the runner's
		// return value, not from this event. Don't overwrite the
		// activity here.
	case "error":
		// Canonical key is "error"; "message" appears in durable logs
		// written before the serializer unification.
		msg, _ := ev.Data["error"].(string)
		if msg == "" {
			msg, _ = ev.Data["message"].(string)
		}
		if msg != "" {
			sink.Transcript("error: " + msg)
		}
	}
}

// RunnerFunc adapts a plain function into a Runner. Useful for tests
// and for callers who don't need their own type.
type RunnerFunc func(ctx context.Context, sink Sink) error

func (f RunnerFunc) Run(ctx context.Context, sink Sink) error { return f(ctx, sink) }
