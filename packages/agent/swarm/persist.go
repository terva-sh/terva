package swarm

// On-disk persistence for swarm agents.
//
// Every Spawn writes a meta.json next to the agent's events.jsonl and
// session.json. The file captures the immutable identity bits (id,
// task, branch, dir) plus the paths the runner needs to resume the
// agent later. On a fresh terva launch, Swarm.Reload() walks
// <root>/agents/*/meta.json and re-registers every agent it finds in
// StatusDetached so the user can see, view, resume, or remove them
// from the dashboard.
//
// We don't try to keep meta.json in sync with mutable state (status,
// activity, transcript). Those live in the events log (durable) and
// in-memory Agent fields (rebuilt by Reload from the log tail).
// Keeping meta.json immutable means we never have to worry about
// concurrent writers stomping on each other and the file matters
// only on the spawn/reload boundary.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"terva.sh/terva/packages/privfs"
)

// agentMeta is the durable identity record for one agent. Only fields
// the supervisor needs to rebuild an Agent after a restart live here.
// Adding a field is backwards-compatible (older meta.json files just
// leave it zero); removing or renaming one is not.
//
// Historical fields like `branch` and `isolated` are silently dropped
// by encoding/json's permissive decoder when an older meta.json is
// loaded; we don't need to keep them in the struct.
type agentMeta struct {
	ID         string    `json:"id"`
	Task       string    `json:"task"`
	Dir        string    `json:"dir"`
	Started    time.Time `json:"started"`
	Model      string    `json:"model,omitempty"`
	Provider   string    `json:"provider,omitempty"`
	Reasoning  string    `json:"reasoning,omitempty"`
	Persona    string    `json:"persona,omitempty"`
	Experience string    `json:"experience,omitempty"`
	Substrate  string    `json:"substrate,omitempty"`
	Card       string    `json:"card,omitempty"`
	// Backend is the worker backend that drove this agent (empty = a native
	// terva swarm child). An agent revived onto the WRONG backend would be
	// handed a cursor and an event stream its runner cannot read, so this is
	// durable state, not a spawn-time convenience.
	Backend string `json:"backend,omitempty"`
	// Approval is an explicit per-worker posture override; Leased records
	// whether this agent got its own worktree. Both feed the worker backend's
	// default-posture resolution. An explicit override persists across a
	// restart. Leased does not: Reload moves the agent back to RepoRoot and
	// clears the flag with the lease (buildDetachedAgent).
	Approval string `json:"approval,omitempty"`
	Leased   bool   `json:"leased,omitempty"`
	// OwnerLease records that the spawn's caller owns the lease. Reload
	// moves the agent to RepoRoot as for any lease, and the flag stays, so
	// Resume refuses the agent until its owner re-acquires the lease.
	OwnerLease bool `json:"owner_lease,omitempty"`
	// Tools is a pointer so that an empty list, which narrows to none,
	// survives the file apart from an absent one, which narrows nothing.
	Tools *[]string `json:"tools,omitempty"`
	// Unattended is the mark of a chain that no person began (see
	// Agent.Unattended). 🚨 An agent that lost it would start again with
	// the authority of attended work.
	Unattended *Unattended `json:"unattended,omitempty"`
	// Origin is the spawning swarm's RepoRoot — the project this agent belongs
	// to. Durable because it is the only record of ownership that survives
	// worktree isolation: Dir is a lease path that hashes to a different
	// project than its parent, so a tool authorizing by project cannot use it.
	Origin string `json:"origin,omitempty"`
	// Schema is the structured-deliverable contract (see Agent.Schema). A
	// revived agent must keep it or its next turn would silently drop the
	// validation the dispatcher asked for.
	Schema json.RawMessage `json:"schema,omitempty"`
	// Tier and Step are the rung the spawn used and the agent's one step
	// (see Agent.Tier and StepMark). 🚨 A record that lost Step would let a
	// revived agent step a second time.
	Tier         string    `json:"tier,omitempty"`
	Step         *StepMark `json:"step,omitempty"`
	InboxPath    string    `json:"inbox_path"`
	EventLogPath string    `json:"event_log_path"`
	SessionPath  string    `json:"session_path"`

	// SessionID, when non-empty, scopes the agent to a particular
	// host terva session: the dashboard only shows agents whose
	// SessionID matches the active session. Older meta.json files
	// (and agents spawned outside of any session, e.g. by tests or
	// scripted callers that didn't call SetActiveSession) have an
	// empty SessionID and are visible from every session as a
	// backward-compat fallback.
	SessionID string `json:"session_id,omitempty"`
}

func metaPath(stateDir string) string { return filepath.Join(stateDir, "meta.json") }

// writeAgentMeta serialises a's identity into stateDir/meta.json. The
// write is atomic (tmp + rename) so a crash mid-write can't leave a
// half-parsable file that fails Reload.
func writeAgentMeta(stateDir string, a *Agent) error {
	m := agentMeta{
		ID:           a.ID,
		Task:         a.Task,
		Dir:          a.Dir,
		Started:      a.Started,
		Model:        a.Model,
		Provider:     a.Provider,
		Reasoning:    a.Reasoning,
		Persona:      a.Persona,
		Experience:   a.Experience,
		Substrate:    a.Substrate,
		Card:         a.Card,
		Backend:      a.Backend,
		Approval:     a.Approval,
		Tools:        toolsRef(a.Tools),
		Unattended:   cloneMark(a.Unattended),
		Leased:       a.Leased,
		OwnerLease:   a.OwnerLease,
		Origin:       a.Origin,
		Schema:       a.Schema,
		Tier:         a.Tier,
		Step:         a.Step(),
		InboxPath:    a.InboxPath,
		EventLogPath: a.EventLogPath,
		SessionPath:  a.SessionPath,
		SessionID:    a.SessionID,
	}
	b, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return fmt.Errorf("swarm meta marshal: %w", err)
	}
	if err := privfs.MkdirAll(stateDir); err != nil {
		return fmt.Errorf("swarm meta dir: %w", err)
	}
	// privfs.WriteFile is the same temp+rename dance this used to hand-roll,
	// plus private modes (0600 under 0700).
	if err := privfs.WriteFile(metaPath(stateDir), append(b, '\n')); err != nil {
		return fmt.Errorf("swarm meta write: %w", err)
	}
	return nil
}

// readAgentMeta loads one meta.json. Returns os.ErrNotExist (wrapped)
// when the file is missing so callers can distinguish "no such agent"
// from "corrupt metadata".
func readAgentMeta(stateDir string) (agentMeta, error) {
	var m agentMeta
	b, err := os.ReadFile(metaPath(stateDir))
	if err != nil {
		return m, err
	}
	if err := json.Unmarshal(b, &m); err != nil {
		return m, fmt.Errorf("swarm meta parse %s: %w", stateDir, err)
	}
	if m.ID == "" {
		return m, fmt.Errorf("swarm meta %s: missing id", stateDir)
	}
	return m, nil
}

// Reload scans <root>/agents/*/meta.json and re-registers every
// previously-spawned agent as a StatusDetached entry. Agents already
// present in memory are left alone (Reload is idempotent and safe to
// call after Spawn, though in practice the cli invokes it exactly
// once just after New()).
//
// The reloaded agents have no live Runner; the user can:
//   - view their transcript (the dashboard reads from EventLogPath),
//   - resume them via Swarm.Resume (starts a fresh subprocess on the
//     same worktree / session / inbox path),
//   - remove them (worktree + meta + events log gone).
//
// Reload returns the number of agents loaded plus any per-directory
// error encountered. Malformed entries are skipped rather than
// failing the whole reload — one bad meta.json shouldn't hide the
// rest of the swarm.
func (f *Swarm) Reload() (loaded int, errs []error) {
	agentsDir := filepath.Join(f.cfg.Root, "agents")
	entries, err := os.ReadDir(agentsDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return 0, nil
		}
		return 0, []error{fmt.Errorf("swarm reload: %w", err)}
	}

	// Sort by directory name so the load order is stable across runs.
	// agentStateDir uses the id verbatim so name-sort == id-sort,
	// which mirrors the creation order well enough for the dashboard
	// (we also sort by Started in SnapshotAll, but having a stable
	// f.order helps tests).
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)

	for _, name := range names {
		stateDir := filepath.Join(agentsDir, name)
		m, err := readAgentMeta(stateDir)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				// Bare directory with no meta.json — probably a
				// leftover from a Spawn that failed before
				// writeAgentMeta. Ignore silently.
				continue
			}
			errs = append(errs, err)
			continue
		}

		f.mu.Lock()
		if _, exists := f.agents[m.ID]; exists {
			f.mu.Unlock()
			continue
		}
		a := f.buildDetachedAgent(m)
		f.agents[m.ID] = a
		f.order = append(f.order, m.ID)
		f.mu.Unlock()
		loaded++
	}
	return loaded, errs
}

// buildDetachedAgent constructs an Agent from a meta.json with no
// running Runner. The agent's transcript is populated from the tail
// of its event log so the dashboard immediately shows recent output;
// activity is inferred from the last lifecycle event.
//
// The returned Agent has a closed `done` channel because Wait should
// return instantly: there is nothing to wait for.
func (f *Swarm) buildDetachedAgent(m agentMeta) *Agent {
	// Older meta.json files may still record a per-agent worktree
	// path under Dir. They predate the decision to run every agent
	// in the host's repo and shouldn't continue editing that stale
	// checkout, which most likely no longer matches HEAD. Coerce
	// the dir back to the live RepoRoot so resume picks up where
	// the host is now.
	dir := m.Dir
	if f.cfg.RepoRoot != "" {
		dir = f.cfg.RepoRoot
	}
	// 🚨 Leased means Dir is the agent's own worktree, and a worker backend
	// reads it as permission to run yolo. The coercion above has just moved
	// the agent into the operator's live checkout, so the flag must go with
	// the lease, or the revived worker runs yolo in the shared tree. Without
	// the flag it inherits the dispatcher's posture, like any unleased worker.
	leased := m.Leased && filepath.Clean(dir) == filepath.Clean(m.Dir)
	a := &Agent{
		ID:           m.ID,
		Task:         m.Task,
		Dir:          dir,
		Started:      m.Started,
		Model:        m.Model,
		Provider:     m.Provider,
		Reasoning:    m.Reasoning,
		Persona:      m.Persona,
		Experience:   m.Experience,
		Substrate:    m.Substrate,
		Card:         m.Card,
		Backend:      m.Backend,
		Approval:     m.Approval,
		Tools:        toolsOf(m.Tools),
		Unattended:   cloneMark(m.Unattended),
		Leased:       leased,
		OwnerLease:   m.OwnerLease,
		Origin:       m.Origin,
		Schema:       m.Schema,
		Tier:         m.Tier,
		step:         cloneStep(m.Step),
		InboxPath:    m.InboxPath,
		EventLogPath: m.EventLogPath,
		SessionPath:  m.SessionPath,
		SessionID:    m.SessionID,
		inbox:        NewInbox(m.InboxPath),
		status:       StatusDetached,
		activity:     "detached",
		done:         make(chan struct{}),
	}
	// Wait() must not block for detached agents; close the channel
	// immediately. Callers Resuming the agent will replace done with
	// a fresh channel before starting the new runner.
	close(a.done)

	// Recover transcript + activity hints from the event log. Best
	// effort: a missing or unreadable log just leaves the agent
	// detached with an empty transcript.
	//
	// The replay starts from replay.json when it is valid (replay.go), so a
	// start reads only the bytes the last checkpoint did not cover. Past
	// replayCheckpointEvery new bytes it writes a fresh checkpoint. That write
	// never creates the directory, so it cannot rebuild an agent that another
	// process archived.
	if a.EventLogPath != "" {
		if run, err := replayFromLog(a); err == nil && run.fresh > replayCheckpointEvery {
			_ = writeReplayCheckpoint(filepath.Dir(a.EventLogPath), run.cp)
		}
	}
	return a
}

// replayEventsIntoAgent re-derives an agent's transcript and last
// known status hint from its event log. Mirrors applyEventToSink in
// runner.go but writes directly to the Agent fields (no Sink because
// the agent isn't being driven by a runner yet).
//
// Status precedence: explicit lifecycle events (agent_stopped) win
// over inferred ones (assistant_message → idle). If the log contains
// no terminator we keep status=StatusDetached so the user can resume.
func replayEventsIntoAgent(a *Agent, evs []Event) {
	r := &replayer{a: a}
	r.startRoute(evs, nil)
	for _, ev := range evs {
		r.apply(ev)
	}
	r.finish()
}

// replayer folds a log into an agent one event at a time, so a replay can
// start from a checkpoint (replay.go) as well as from the first byte.
type replayer struct {
	a *Agent
	// terminal says that an agent_stopped event was folded.
	terminal bool
}

// startRoute sets the route that replayed usage lands on. at is the route a
// checkpoint recorded. With none, the first move in evs names it.
//
// The meta record names the newest route. An agent that Remodel moved spent
// its earlier usage elsewhere, and the first move in the log says where it
// started.
func (r *replayer) startRoute(evs []Event, at *RouteSpend) {
	if at != nil {
		cp := *at
		r.a.mu.Lock()
		r.a.replayRoute = &cp
		r.a.mu.Unlock()
		return
	}
	if from, ok := firstRoute(evs); ok {
		r.a.mu.Lock()
		r.a.replayRoute = &from
		r.a.mu.Unlock()
	}
}

// firstRoute returns the route the first move in evs started from.
func firstRoute(evs []Event) (RouteSpend, bool) {
	for _, ev := range evs {
		if from, _, ok := routeFromEvent(ev); ok {
			return from, true
		}
	}
	return RouteSpend{}, false
}

// apply folds one event into the agent.
func (r *replayer) apply(ev Event) {
	a := r.a
	// Same counters a live runner keeps (IngestEvent), rebuilt from the
	// log so a detached agent reports the work it actually did instead
	// of zero. Each event carries its own timestamp, so the recovered
	// lastEvent is when the agent really went quiet.
	a.noteProgress(ev)
	// The spend comes back too, the same way a live runner reads it, and
	// with it the mark a recap booked. Both are cumulative, so the last
	// one in the log wins.
	if _, to, ok := routeFromEvent(ev); ok {
		a.mu.Lock()
		a.replayRoute = &to
		a.mu.Unlock()
	}
	if u, ok := costFromEvent(ev); ok {
		a.setUsage(u)
	}
	if u, ok := requestFromEvent(ev); ok {
		a.noteRequest(u)
	}
	if u, ok := bookedFromEvent(ev); ok {
		a.mu.Lock()
		a.booked = u
		a.mu.Unlock()
	}
	switch ev.Type {
	case "assistant_message":
		var parts []string
		if c, ok := eventMessageContent(ev.Data); ok {
			for _, blk := range c {
				m, _ := blk.(map[string]any)
				if t, _ := m["type"].(string); t == "text" {
					if txt, _ := m["text"].(string); txt != "" {
						a.appendTranscript(txt)
						parts = append(parts, txt)
					}
				}
			}
		}
		// Recover the last answer too (mirrors applyEventToSink), so a
		// snapshot of a reloaded agent carries its findings, not just a
		// transcript tail.
		if len(parts) > 0 {
			a.setLastAssistant(strings.Join(parts, "\n"))
		}
	case "user_message":
		if c, ok := eventMessageContent(ev.Data); ok {
			for _, blk := range c {
				m, _ := blk.(map[string]any)
				if t, _ := m["type"].(string); t == "text" {
					if txt, _ := m["text"].(string); txt != "" {
						a.appendTranscript("user: " + txt)
						// Mirror applyEventToSink: a reloaded agent's
						// snapshot must arbitrate findings the same
						// way as a live one.
						if IsOpenWorkGateNudge(txt) {
							a.noteGuardNudge()
						}
					}
				}
			}
		}
	case "stdout":
		if txt, _ := ev.Data["text"].(string); txt != "" {
			a.appendTranscript(txt)
		}
	case "stderr":
		if txt, _ := ev.Data["text"].(string); txt != "" {
			a.appendTranscript("stderr: " + txt)
		}
	case "error":
		if msg, _ := ev.Data["message"].(string); msg != "" {
			a.appendTranscript("error: " + msg)
		}
	case "agent_stopped":
		r.terminal = true
		reason, _ := ev.Data["reason"].(string)
		a.mu.Lock()
		switch reason {
		case "cancelled":
			a.status = StatusKilled
			a.activity = "cancelled (offline)"
		case "shutdown":
			a.status = StatusDone
			a.activity = "shutdown (offline)"
		case "exit":
			if code, ok := ev.Data["code"].(float64); ok && code != 0 {
				a.status = StatusFailed
				a.activity = fmt.Sprintf("exit %d (offline)", int(code))
			} else {
				a.status = StatusDone
				a.activity = "done (offline)"
			}
		default:
			a.status = StatusDone
			a.activity = "stopped (offline)"
		}
		a.mu.Unlock()
	}
}

// finish ends a replay: it gives a log with no terminator its hint, and drops
// the replay route.
func (r *replayer) finish() {
	a := r.a
	if !r.terminal {
		// Non-terminal log means the previous parent died mid-run.
		// Leave status=StatusDetached but record a hint so the
		// dashboard shows something useful.
		a.mu.Lock()
		if a.activity == "detached" && len(a.transcript) > 0 {
			a.activity = "detached (resume to continue)"
		}
		a.mu.Unlock()
	}
	a.mu.Lock()
	a.replayRoute = nil
	a.mu.Unlock()
}

// Resume re-attaches a Runner to a previously-spawned agent. The
// existing worktree, session file, branch, and inbox path are kept;
// only the in-memory Agent and its runner are replaced. Use this to
// continue a swarm session across terva restarts:
//
//	swarmMgr.Reload()
//	a, err := swarmMgr.Resume(ctx, "alpha-12345")
//	swarmMgr.SendUserTurn(a.ID, "where were we?")
//
// The agent must be in a non-running state (Detached, Done, Failed,
// Killed). Resuming a still-running agent returns an error so two
// runners don't race for the same session.
//
// ctx is reserved for call-scoped setup; the resumed agent's lifetime
// is swarm-scoped (see SpawnReq) and ends only via Stop/StopAllAndWait.
func (f *Swarm) Resume(ctx context.Context, id string) (*Agent, error) {
	return f.ResumeHooked(ctx, id, nil)
}

// ResumeHooked is Resume with onTurnEnd set on the revived agent before its
// runner starts, so no turn ends unheard.
func (f *Swarm) ResumeHooked(ctx context.Context, id string, onTurnEnd func(step int, errMsg string)) (*Agent, error) {
	return f.ResumeIn(ctx, id, "", Hooks{OnTurnEnd: onTurnEnd})
}

// Hooks are the callbacks a revived agent carries from its start, so none of
// its first events goes unheard. See Agent.OnTurnEnd and Agent.OnEvent.
type Hooks struct {
	OnTurnEnd func(step int, errMsg string)
	OnEvent   func(Event)
}

// ResumeIn is ResumeHooked for an agent whose lease its spawn's caller owns
// (SpawnRequest.Dir). dir is the lease the owner re-acquired, and the agent
// runs there, leased. An empty dir revives as Resume does.
//
// 🚨 An agent with an owner's lease is never revived without one. Reload
// moved it to RepoRoot, and its explicit posture was chosen for its own
// worktree, so a revival there would run that posture in the operator's live
// checkout.
func (f *Swarm) ResumeIn(ctx context.Context, id, dir string, hooks Hooks) (*Agent, error) {
	return f.resume(id, dir, hooks, nil, nil)
}

// resume is ResumeIn with two additions for Remodel. A non-nil change
// replaces the model before the meta record is rewritten. A non-nil release
// becomes the revived agent's worktree release, so a lease the previous
// runner held stays held across the restart.
func (f *Swarm) resume(id, dir string, hooks Hooks, change *ModelChange, release func()) (*Agent, error) {
	existing := f.Get(id)
	if existing == nil {
		return nil, fmt.Errorf("swarm: no such agent %q", id)
	}
	if existing.OwnerLease && dir == "" {
		return nil, fmt.Errorf("swarm: agent %s runs in a lease its owner keeps; the owner revives it", existing.ID)
	}
	if dir != "" && !existing.OwnerLease {
		return nil, fmt.Errorf("swarm: agent %s has no owner's lease to revive into", existing.ID)
	}
	if dir != "" {
		d, err := f.ownerLeaseDir(dir)
		if err != nil {
			return nil, err
		}
		dir = d
	}
	existing.mu.Lock()
	st := existing.status
	existing.mu.Unlock()
	if st == StatusRunning || st == StatusPending {
		return nil, fmt.Errorf("swarm: agent %s is still %s; stop it first", existing.ID, st)
	}

	// Rebuild from the meta record so we don't carry stale runner
	// state from a previous incarnation. We re-read meta.json rather
	// than reusing the live struct's fields so callers that mutated
	// (e.g. tests that hand-built an Agent) don't accidentally route
	// the new runner at the wrong paths.
	m := agentMeta{
		ID: existing.ID, Task: existing.Task,
		Dir: existing.Dir, Started: existing.Started,
		Model: existing.Model, Provider: existing.Provider, Reasoning: existing.Reasoning,
		Persona:    existing.Persona,
		Experience: existing.Experience, Substrate: existing.Substrate, Card: existing.Card,
		Backend:  existing.Backend,
		Approval: existing.Approval, Leased: existing.Leased, OwnerLease: existing.OwnerLease, Tools: toolsRef(existing.Tools),
		Unattended: cloneMark(existing.Unattended),
		// Origin is spawn-time ownership; dropping it here would persist an
		// empty origin and permanently orphan the agent from its project.
		Origin:    existing.Origin,
		Schema:    existing.Schema,
		Tier:      existing.Tier,
		Step:      existing.Step(),
		InboxPath: existing.InboxPath, EventLogPath: existing.EventLogPath,
		SessionPath: existing.SessionPath,
		// SessionID is spawn-time scoping; it must survive Resume or
		// writeAgentMeta below would persist an empty session_id and
		// permanently un-scope the agent from its host session.
		SessionID: existing.SessionID,
	}
	if dir != "" {
		m.Dir, m.Leased = dir, true
	}
	if change != nil {
		change.applyTo(&m)
	}

	a := &Agent{
		ID:           m.ID,
		Task:         m.Task,
		Dir:          m.Dir,
		Started:      m.Started,
		Model:        m.Model,
		Provider:     m.Provider,
		Reasoning:    m.Reasoning,
		Persona:      m.Persona,
		Experience:   m.Experience,
		Substrate:    m.Substrate,
		Card:         m.Card,
		Backend:      m.Backend,
		Approval:     m.Approval,
		Tools:        toolsOf(m.Tools),
		Unattended:   cloneMark(m.Unattended),
		Leased:       m.Leased,
		OwnerLease:   m.OwnerLease,
		Origin:       m.Origin,
		Schema:       m.Schema,
		Tier:         m.Tier,
		step:         cloneStep(m.Step),
		SessionID:    m.SessionID,
		InboxPath:    m.InboxPath,
		EventLogPath: m.EventLogPath,
		SessionPath:  m.SessionPath,
		Resuming:     true,
		// A resumed child gets no task (defaultChildArgs drops it) and waits
		// on its inbox, so it is idle from the moment it starts. Without
		// this it read as at work forever and the idle reaper never saw it.
		idle:      true,
		idleSince: f.cfg.Now(),
		inbox:     NewInbox(m.InboxPath),
		status:    StatusPending,
		activity:  "resuming",
		done:      make(chan struct{}),
		OnTurnEnd: hooks.OnTurnEnd,
		OnEvent:   hooks.OnEvent,
		// Set before f.run starts, so a runner that ends at once still
		// releases the lease it inherited.
		releaseWorktree: release,
	}
	// The spend and the booked mark carry over. The resumed child continues
	// its session's cumulative, so its next usage event is measured against
	// the mark a recap already booked.
	existing.mu.Lock()
	a.usage, a.costUSD, a.booked = existing.usage, existing.costUSD, existing.booked
	// What each route spent carries over too. A model change gives the
	// resumed agent another route, and its new usage lands there.
	a.routes = append([]RouteSpend(nil), existing.routes...)
	existing.mu.Unlock()
	if change != nil {
		// 🔑 The move goes to the event log. The meta record holds the new
		// route alone, so a daemon that starts again would put all of the
		// agent's usage on it. The write is best effort, as the booked mark is.
		from := RouteSpend{Provider: existing.Provider, Model: existing.Model, Reasoning: existing.Reasoning}
		to := RouteSpend{Provider: m.Provider, Model: m.Model, Reasoning: m.Reasoning}
		if a.EventLogPath != "" {
			if log, err := OpenEventLog(a.EventLogPath); err == nil {
				_ = log.Append(NewEvent(routeEvent, map[string]any{"from": routeEventData(from), "to": routeEventData(to)}))
				log.Close()
			}
		}
	}
	// Carry the previous transcript forward so the dashboard doesn't
	// flash empty between resume and the first new event.
	prev := existing.Transcript()
	if len(prev) > 0 {
		a.appendTranscript(strings.Join(prev, "\n"))
	}
	// The run lock, before anything writes to the record. Another process may
	// run this agent or archive it, and this one sees it only as detached.
	runLock, err := f.takeRunLock(a.ID)
	if err != nil {
		return nil, err
	}
	// Every return before the runner starts drops the lock, as in SpawnReq.
	started := false
	defer func() {
		if !started {
			runLock.Release()
		}
	}()
	// 🚨 Another process may have archived or removed the agent after this one
	// loaded it. writeAgentMeta below would then rebuild a live record from a
	// stale memory, and the agent would be archived and live at once.
	if _, err := os.Stat(metaPath(f.agentStateDir(a.ID))); err != nil {
		return nil, fmt.Errorf("swarm: agent %s is no longer on disk; another terva process archived or removed it", a.ID)
	}
	a.runLock = runLock
	// Swarm-scoped lifetime, same as SpawnReq: the resumed agent must
	// outlive the caller's (turn-scoped) context.
	a.ctx, a.cancel = context.WithCancel(f.ctx)
	a.runner = f.cfg.NewRunner(a)

	f.mu.Lock()
	f.agents[a.ID] = a
	// Keep the agent's slot in f.order; replacing in-place avoids
	// reshuffling the dashboard's row ordering on resume.
	found := false
	for _, k := range f.order {
		if k == a.ID {
			found = true
			break
		}
	}
	if !found {
		f.order = append(f.order, a.ID)
	}
	f.mu.Unlock()

	// Refresh the meta.json so any new path defaults (e.g. socket
	// path moved into /tmp because the root got renamed) get
	// persisted. Best-effort; resume still works if the disk is
	// read-only because everything the runner needs is in-memory.
	_ = writeAgentMeta(f.agentStateDir(a.ID), a)

	started = true
	go f.run(a)
	return a, nil
}

// cloneTools copies a tools list and keeps nil apart from empty.
func cloneTools(in []string) []string {
	if in == nil {
		return nil
	}
	return append([]string{}, in...)
}

// toolsRef is a tools list as meta.json holds it.
func toolsRef(in []string) *[]string {
	if in == nil {
		return nil
	}
	out := cloneTools(in)
	return &out
}

// toolsOf is a tools list read back from meta.json.
func toolsOf(in *[]string) []string {
	if in == nil {
		return nil
	}
	return cloneTools(*in)
}
