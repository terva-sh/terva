package swarm

// The replay checkpoint: a start reads only the log bytes it has not read.
//
// Reload replays every agent's events.jsonl into a detached agent. Without a
// checkpoint each start reads every byte of every log, so a start costs more
// as the logs grow. replay.json, beside events.jsonl, holds the state that
// the replay derived from the log's first Offset bytes. The next replay
// restores that state and reads only the bytes after Offset.
//
// 🔑 The checkpoint is always written from a replay, never from a live agent.
// A live runner derives its state through IngestEvent, which differs from the
// replay in its activity text and its terminal status. A checkpoint from that
// state would give a reloaded agent a state that no replay produces.
//
// 🚨 The risk is drift: a field that the replay derives and the checkpoint
// does not hold is lost at the next start. replayVersion guards the format,
// and TestACheckpointReplayMatchesAFullReplay compares the two replays field
// by field at every line of a log that holds every event type the replay
// reads (docs/proposals/bounded-swarm-logs.md, step 2).

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"terva.sh/terva/packages/privfs"
	"terva.sh/terva/packages/provider"
)

// replayFile is the checkpoint's name in the agent's state directory.
const replayFile = "replay.json"

// replayVersion is the checkpoint format. Bump it for any change to what the
// replay derives or how, because a checkpoint written under the old rules
// holds state that the new rules would not produce. A checkpoint of another
// version is ignored, and the log is replayed whole.
// TestTheCheckpointFieldsMatchTheirVersion pins the fields of each version.
const replayVersion = 1

// fingerprintBytes is how much of the log's start the fingerprint covers. The
// log is append-only, so its first bytes never change while it is the same
// log. A log replaced by a restore or by hand has other first bytes.
const fingerprintBytes = 4096

// replayCheckpointEvery is how many new bytes a Reload replays for one agent
// before it writes a checkpoint. A var so tests can lower it.
var replayCheckpointEvery int64 = 1 << 20

// replayCheckpoint is the content of replay.json.
type replayCheckpoint struct {
	Version int `json:"version"`
	// Offset is the end of the last complete line the state covers.
	Offset int64 `json:"offset"`
	// Fingerprint is the SHA-256 of the log's first min(Offset, 4 KiB)
	// bytes, in hex.
	Fingerprint string      `json:"fingerprint"`
	State       replayState `json:"state"`
}

// replayState is what replayEventsIntoAgent derives, as it stands before the
// replay's finish step.
type replayState struct {
	Status            Status                  `json:"status"`
	Activity          string                  `json:"activity"`
	Transcript        []string                `json:"transcript"`
	LastAssistant     string                  `json:"last_assistant"`
	PreGuardAssistant string                  `json:"pre_guard_assistant"`
	Turns             int                     `json:"turns"`
	ToolCalls         int                     `json:"tool_calls"`
	LastEvent         time.Time               `json:"last_event"`
	OpenTools         map[string]OpenToolCall `json:"open_tools"`
	Idle              bool                    `json:"idle"`
	IdleSince         time.Time               `json:"idle_since"`
	EventGen          uint64                  `json:"event_gen"`
	BusyGen           uint64                  `json:"busy_gen"`
	Booked            provider.Usage          `json:"booked"`
	CostUSD           float64                 `json:"cost_usd"`
	Usage             provider.Usage          `json:"usage"`
	Routes            []RouteSpend            `json:"routes"`
	// Route is the route that replayed usage lands on, and nil before the
	// log's first move.
	Route *RouteSpend `json:"route"`
	// Own is the route the usage landed on while Route was nil: the agent's
	// own route when the checkpoint was taken. A full replay puts that usage
	// on the first move's starting route, or on the agent's route of now when
	// the log holds no move. When that route is not Own, the replay reads the
	// whole log.
	Own RouteSpend `json:"own"`
	// Terminal says that the log held an agent_stopped event.
	Terminal bool `json:"terminal"`
	// Prev is the last event before Offset. The duplicate check and the
	// fold of progress lines compare the next event against it.
	Prev *replayEvent `json:"prev"`
}

// replayEvent is an Event with its fold flag, which Event does not encode.
type replayEvent struct {
	Type   string         `json:"type"`
	Time   time.Time      `json:"time"`
	Data   map[string]any `json:"data"`
	Folded bool           `json:"folded"`
}

func (e *replayEvent) event() *Event {
	if e == nil {
		return nil
	}
	ev := &Event{Type: e.Type, Time: e.Time, Data: e.Data, folded: e.Folded}
	if !ev.folded && ev.Data == nil {
		// 🔑 A parsed event always has a map, and the duplicate check
		// counts nil and empty as different.
		ev.Data = map[string]any{}
	}
	return ev
}

// replayRun says what one replay read.
type replayRun struct {
	// from is the offset the replay started at: 0 for the whole log, or the
	// checkpoint's offset.
	from int64
	// fresh counts the bytes of the complete lines it read after from.
	fresh int64
	// cp is the checkpoint for the end of the last complete line.
	cp replayCheckpoint
}

// newReplayAgent returns an agent for a replay of a's log with no other use.
// A stopped runner replays into one to write its checkpoint. Its starting
// state matches what buildDetachedAgent gives a reloaded agent.
func newReplayAgent(a *Agent) *Agent {
	return &Agent{
		ID:           a.ID,
		Provider:     a.Provider,
		Model:        a.Model,
		Reasoning:    a.Reasoning,
		EventLogPath: a.EventLogPath,
		status:       StatusDetached,
		activity:     "detached",
	}
}

// replayFromLog folds a's event log into a. It starts from the checkpoint
// beside the log when the checkpoint is valid, and from the first byte
// otherwise. An error to open the log leaves a as it was.
func replayFromLog(a *Agent) (replayRun, error) {
	f, err := os.Open(a.EventLogPath)
	if err != nil {
		return replayRun{}, err
	}
	defer f.Close()

	var run replayRun
	var prev *Event
	var at *RouteSpend
	var sc logScan
	cp, ok := loadReplayCheckpoint(f, filepath.Join(filepath.Dir(a.EventLogPath), replayFile))
	if ok {
		prev, at, run.from = cp.State.Prev.event(), cp.State.Route, cp.Offset
		sc, err = scanFrom(f, run.from, prev)
		ok = err == nil && routeAgrees(a, cp.State, sc.all())
	}
	if !ok {
		prev, at, run.from = nil, nil, 0
		if sc, err = scanFrom(f, 0, nil); err != nil {
			return replayRun{}, err
		}
	}

	r := &replayer{a: a}
	if ok {
		restoreReplayState(a, cp.State)
		r.terminal = cp.State.Terminal
	}
	evs, consumed := sc.evs, sc.consumed
	last := prev
	if n := len(evs); n > 0 {
		last = &evs[n-1]
	}
	r.startRoute(sc.all(), at)
	for _, ev := range evs {
		r.apply(ev)
	}
	run.fresh = consumed
	run.cp = replayCheckpoint{
		Version:     replayVersion,
		Offset:      run.from + consumed,
		Fingerprint: logFingerprint(f, run.from+consumed),
		State:       captureReplayState(r, last),
	}
	// A final line with no newline is applied, as a full replay applies it,
	// but after the checkpoint is taken, so the checkpoint never covers it.
	for _, ev := range sc.tail {
		r.apply(ev)
	}
	r.finish()
	return run, nil
}

// logScan is what one read of a log from an offset found.
type logScan struct {
	// evs are the events of the complete lines, and consumed their bytes.
	evs      []Event
	consumed int64
	// tail are the events of a final line with no newline.
	tail []Event
}

func (s logScan) all() []Event {
	return append(s.evs[:len(s.evs):len(s.evs)], s.tail...)
}

// scanFrom reads the log from offset. prev is the last event before it.
func scanFrom(f *os.File, offset int64, prev *Event) (logScan, error) {
	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		return logScan{}, err
	}
	evs, consumed, tail, err := scanLog(f, prev)
	if err != nil {
		return logScan{}, err
	}
	s := logScan{evs: evs, consumed: consumed}
	if len(tail) > 0 {
		last := prev
		if n := len(evs); n > 0 {
			last = &evs[n-1]
		}
		s.tail, _, _ = scanEvents(bytes.NewReader(tail), last, false)
	}
	return s, nil
}

// routeAgrees reports whether the usage a checkpoint holds sits on the route
// a full replay would put it on. It can differ only while the checkpoint saw
// no move: then the usage sits on st.Own, and a full replay puts it on the
// first later move's starting route, or on a's route of now.
func routeAgrees(a *Agent, st replayState, later []Event) bool {
	if st.Route != nil {
		return true
	}
	land := ownRoute(a)
	if from, ok := firstRoute(later); ok {
		land = from
	}
	return sameRoute(land, st.Own)
}

func ownRoute(a *Agent) RouteSpend {
	return RouteSpend{Provider: a.Provider, Model: a.Model, Reasoning: a.Reasoning}
}

func sameRoute(x, y RouteSpend) bool {
	return x.Provider == y.Provider && x.Model == y.Model && x.Reasoning == y.Reasoning
}

// scanLog reads the complete lines of r into events. tail is a final line
// with no newline, which consumed does not count.
func scanLog(r io.Reader, prev *Event) (evs []Event, consumed int64, tail []byte, err error) {
	// The tail is read separately so the scan of the complete lines stops
	// before it. A runner can append while this reads, and half an event
	// must not move the checkpoint into the middle of a line.
	var last lastLine
	evs, consumed, err = scanEvents(io.TeeReader(r, &last), prev, true)
	if err != nil {
		return nil, 0, nil, err
	}
	return evs, consumed, last.b, nil
}

// lastLine keeps the bytes written after the last newline, so a scan holds
// one line in memory and not the whole log.
type lastLine struct{ b []byte }

func (l *lastLine) Write(p []byte) (int, error) {
	if i := bytes.LastIndexByte(p, '\n'); i >= 0 {
		l.b = append(l.b[:0], p[i+1:]...)
	} else {
		l.b = append(l.b, p...)
	}
	return len(p), nil
}

// loadReplayCheckpoint reads the checkpoint at path and checks it against the
// open log. It reports false, and the replay reads the whole log, when the
// file does not parse, the version differs, the log is shorter than the
// offset, or the fingerprint differs.
func loadReplayCheckpoint(log *os.File, path string) (replayCheckpoint, bool) {
	b, err := os.ReadFile(path)
	if err != nil {
		return replayCheckpoint{}, false
	}
	var cp replayCheckpoint
	if json.Unmarshal(b, &cp) != nil || cp.Version != replayVersion || cp.Offset < 0 {
		return replayCheckpoint{}, false
	}
	info, err := log.Stat()
	if err != nil || info.Size() < cp.Offset {
		return replayCheckpoint{}, false
	}
	if logFingerprint(log, cp.Offset) != cp.Fingerprint {
		return replayCheckpoint{}, false
	}
	return cp, true
}

// logFingerprint hashes the log's first min(offset, fingerprintBytes) bytes.
// It returns "" when they cannot be read, which no checkpoint matches.
func logFingerprint(log *os.File, offset int64) string {
	n := min(offset, fingerprintBytes)
	b := make([]byte, n)
	if _, err := log.ReadAt(b, 0); err != nil && !(err == io.EOF && n == 0) {
		return ""
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// captureReplayState copies the replay's state. prev is the last event read.
func captureReplayState(r *replayer, prev *Event) replayState {
	a := r.a
	a.mu.Lock()
	defer a.mu.Unlock()
	st := replayState{
		Status:            a.status,
		Activity:          a.activity,
		Transcript:        append([]string(nil), a.transcript...),
		LastAssistant:     a.lastAssistant,
		PreGuardAssistant: a.preGuardAssistant,
		Turns:             a.turns,
		ToolCalls:         a.toolCalls,
		LastEvent:         a.lastEvent,
		Idle:              a.idle,
		IdleSince:         a.idleSince,
		EventGen:          a.eventGen,
		BusyGen:           a.busyGen,
		Booked:            a.booked,
		CostUSD:           a.costUSD,
		Usage:             a.usage,
		Routes:            append([]RouteSpend(nil), a.routes...),
		Terminal:          r.terminal,
	}
	if len(a.openTools) > 0 {
		st.OpenTools = make(map[string]OpenToolCall, len(a.openTools))
		for k, v := range a.openTools {
			st.OpenTools[k] = v
		}
	}
	if a.replayRoute != nil {
		route := *a.replayRoute
		st.Route = &route
	} else {
		st.Own = ownRoute(a)
	}
	if prev != nil {
		st.Prev = &replayEvent{Type: prev.Type, Time: prev.Time, Data: prev.Data, Folded: prev.folded}
	}
	return st
}

// restoreReplayState puts a checkpoint's state on a.
func restoreReplayState(a *Agent, st replayState) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.status = st.Status
	a.activity = st.Activity
	a.transcript = append([]string(nil), st.Transcript...)
	a.lastAssistant = st.LastAssistant
	a.preGuardAssistant = st.PreGuardAssistant
	a.turns = st.Turns
	a.toolCalls = st.ToolCalls
	a.lastEvent = st.LastEvent
	a.openTools = nil
	if len(st.OpenTools) > 0 {
		a.openTools = make(map[string]OpenToolCall, len(st.OpenTools))
		for k, v := range st.OpenTools {
			a.openTools[k] = v
		}
	}
	a.idle = st.Idle
	a.idleSince = st.IdleSince
	a.eventGen = st.EventGen
	a.busyGen = st.BusyGen
	a.booked = st.Booked
	a.costUSD = st.CostUSD
	a.usage = st.Usage
	a.routes = append([]RouteSpend(nil), st.Routes...)
}

// writeReplayCheckpoint writes cp to dir/replay.json through privfs.Replace,
// so a torn write never replaces a good checkpoint.
//
// 🚨 It never creates dir. A writer outside the run lock must not rebuild the
// directory of an agent that another process archived, the rule that
// appendEventInExistingDir keeps for the log.
func writeReplayCheckpoint(dir string, cp replayCheckpoint) error {
	b, err := json.Marshal(cp)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, "."+replayFile+".tmp-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer func() { _ = os.Remove(name) }()
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(name, privfs.FileMode); err != nil {
		return err
	}
	return privfs.Replace(name, filepath.Join(dir, replayFile))
}

// checkpointStoppedRunner replays a's log into a scratch agent and writes the
// checkpoint, so the next start reads only what follows. The caller holds the
// run lock, so no archive removes the directory while this writes.
func checkpointStoppedRunner(a *Agent) {
	if a.EventLogPath == "" {
		return
	}
	run, err := replayFromLog(newReplayAgent(a))
	if err != nil || run.fresh == 0 {
		return
	}
	_ = writeReplayCheckpoint(filepath.Dir(a.EventLogPath), run.cp)
}

// leftOutOfArchive reports whether a file of an agent's state directory stays
// out of its archive. The checkpoint is derived from the log, and the archive
// keeps the log, which is the record.
func leftOutOfArchive(name string) bool {
	return name == replayFile || strings.HasPrefix(name, "."+replayFile+".tmp-")
}
