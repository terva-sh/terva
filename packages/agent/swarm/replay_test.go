package swarm

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"terva.sh/terva/packages/provider"
	"terva.sh/terva/packages/testsupport"
)

// checkpointLog returns the lines of a log that holds every event type the
// replay reads: a route move, both usage shapes, a booked mark, both message
// shapes with an open-work nudge, stdout, stderr, error, tool calls with a
// fold of progress lines, a double write, task ends, and a stop.
func checkpointLog(t *testing.T) []string {
	t.Helper()
	at := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	var lines []string
	add := func(typ string, data map[string]any) {
		at = at.Add(time.Second)
		b, err := json.Marshal(Event{Type: typ, Time: at, Data: data})
		if err != nil {
			t.Fatal(err)
		}
		lines = append(lines, string(b)+"\n")
	}
	again := func() { lines = append(lines, lines[len(lines)-1]) } // a double write
	msg := func(role, text string) map[string]any {
		return map[string]any{"message": map[string]any{"role": role, "content": []any{map[string]any{"type": "text", "text": text}}}}
	}
	wire := func(u provider.Usage) map[string]any { return usageEvent(t, u).Data["cumulative"].(map[string]any) }

	add("turn_start", map[string]any{"step": 1})
	add(routeEvent, map[string]any{"from": routeEventData(RouteSpend{Provider: "p0", Model: "m0"}), "to": routeEventData(RouteSpend{Provider: "p1", Model: "m1"})})
	add("user_message", msg("user", "do the work"))
	add("tool_call", map[string]any{"id": "c1", "name": "bash"})
	add("tool_progress", map[string]any{"id": "c1", "text": "step 1"})
	add("tool_progress", map[string]any{"id": "c1", "text": "step 2"})
	add("tool_result", map[string]any{"id": "c1"})
	add("stdout", map[string]any{"text": "printed"})
	again()
	add("stderr", map[string]any{"text": "warned"})
	add("error", map[string]any{"message": "a hiccup"})
	add("usage", map[string]any{"cumulative": wire(provider.Usage{InputTokens: 100, OutputTokens: 10, CostUSD: 0.01}), "usage": wire(provider.Usage{InputTokens: 100, OutputTokens: 10})})
	add("assistant_message", msg("assistant", "the first answer"))
	add("user_message", msg("user", OpenWorkGateTag+" finish it"))
	add(bookedEvent, map[string]any{"booked": wire(provider.Usage{InputTokens: 100, OutputTokens: 10, CostUSD: 0.01})})
	add("turn_start", map[string]any{"step": 2})
	add("tool_call", map[string]any{"id": "c2", "name": "read"})
	add("usage", map[string]any{"cumulative": wire(provider.Usage{InputTokens: 300, OutputTokens: 30, CostUSD: 0.03}), "usage": wire(provider.Usage{InputTokens: 200, OutputTokens: 20})})
	add("task_end", map[string]any{"step": 1, "error": ""})
	add("assistant_message", msg("assistant", "the second answer"))
	add("agent_stopped", map[string]any{"reason": "exit", "code": 0})
	return lines
}

// replayAgent is a fresh agent whose route is the log's last route.
func replayAgent(path string) *Agent {
	return newReplayAgent(&Agent{ID: "cp-1", Provider: "p1", Model: "m1", EventLogPath: path})
}

// derived returns each field the replay derives, as JSON, by name.
func derived(t *testing.T, a *Agent) map[string]string {
	t.Helper()
	a.mu.Lock()
	defer a.mu.Unlock()
	open := a.openTools
	if len(open) == 0 {
		open = nil
	}
	fields := map[string]any{
		"status": a.status, "activity": a.activity, "transcript": a.transcript,
		"lastAssistant": a.lastAssistant, "preGuardAssistant": a.preGuardAssistant,
		"turns": a.turns, "toolCalls": a.toolCalls, "lastEvent": a.lastEvent,
		"openTools": open, "idle": a.idle, "idleSince": a.idleSince,
		"eventGen": a.eventGen, "busyGen": a.busyGen, "booked": a.booked,
		"costUSD": a.costUSD, "usage": a.usage, "routes": a.routes,
	}
	out := map[string]string{}
	for k, v := range fields {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		out[k] = string(b)
	}
	return out
}

func writeLog(t *testing.T, path string, lines ...string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(strings.Join(lines, "")), 0o600); err != nil {
		t.Fatal(err)
	}
}

func appendLog(t *testing.T, path, text string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(text); err != nil {
		t.Fatal(err)
	}
}

// fullReplay is the replay with no checkpoint, as it ran before replay.json.
func fullReplay(t *testing.T, path string) *Agent {
	t.Helper()
	evs, err := ReadEventLog(path)
	if err != nil {
		t.Fatal(err)
	}
	a := replayAgent(path)
	replayEventsIntoAgent(a, evs)
	return a
}

func sameDerived(t *testing.T, label string, got, want *Agent) {
	t.Helper()
	g, w := derived(t, got), derived(t, want)
	for k := range w {
		if g[k] != w[k] {
			t.Errorf("%s: %s = %s; the full replay gives %s", label, k, g[k], w[k])
		}
	}
}

// TKT-01M8T2N12C: a checkpoint at any line plus the bytes after it gives the
// state of a full replay, field by field.
func TestACheckpointReplayMatchesAFullReplay(t *testing.T) {
	lines := checkpointLog(t)
	used := 0
	for k := 0; k <= len(lines); k++ {
		path := filepath.Join(testsupport.TempDir(t), "events.jsonl")
		writeLog(t, path, lines[:k]...)
		first, err := replayFromLog(replayAgent(path))
		if err != nil {
			t.Fatal(err)
		}
		if err := writeReplayCheckpoint(filepath.Dir(path), first.cp); err != nil {
			t.Fatal(err)
		}
		appendLog(t, path, strings.Join(lines[k:], ""))

		b := replayAgent(path)
		run, err := replayFromLog(b)
		if err != nil {
			t.Fatal(err)
		}
		if first.cp.State.Route != nil {
			// Past the route move, the checkpoint must be used.
			if run.from != first.cp.Offset {
				t.Errorf("cut %d: the replay started at %d; want the checkpoint's %d", k, run.from, first.cp.Offset)
			}
			used++
		}
		sameDerived(t, fmt.Sprintf("cut %d", k), b, fullReplay(t, path))
	}
	if used < len(lines)-2 {
		t.Errorf("the checkpoint was used at %d cuts of %d", used, len(lines)+1)
	}
}

// The offset is the end of a complete line. A half line at the end is not
// covered, and the next replay reads that event whole.
func TestACheckpointEndsAtACompleteLine(t *testing.T) {
	lines := checkpointLog(t)
	path := filepath.Join(testsupport.TempDir(t), "events.jsonl")
	n := 12 // lines[12] is the first assistant message
	half := len(lines[n]) / 2
	writeLog(t, path, append(append([]string(nil), lines[:n]...), lines[n][:half])...)

	run, err := replayFromLog(replayAgent(path))
	if err != nil {
		t.Fatal(err)
	}
	if want := int64(len(strings.Join(lines[:n], ""))); run.cp.Offset != want {
		t.Fatalf("the offset is %d; want the end of line %d, %d", run.cp.Offset, n, want)
	}
	if err := writeReplayCheckpoint(filepath.Dir(path), run.cp); err != nil {
		t.Fatal(err)
	}
	appendLog(t, path, lines[n][half:]+strings.Join(lines[n+1:], ""))

	b := replayAgent(path)
	if _, err := replayFromLog(b); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(b.Transcript(), "\n"), "the first answer") {
		t.Error("the event split across the checkpoint is lost")
	}
	sameDerived(t, "half line", b, fullReplay(t, path))
}

// scanLog keeps only the final partial line, and that line can arrive over
// several reads. The tail here is longer than one bufio read, and the reader
// returns a few bytes at a time.
func TestScanLogKeepsALongFinalLine(t *testing.T) {
	lines := checkpointLog(t)
	complete := strings.Join(lines, "")
	tail := `{"type":"stdout","text":"` + strings.Repeat("x", 3*4096)
	for _, tc := range []struct {
		name string
		r    func(string) io.Reader
	}{
		{"whole", func(s string) io.Reader { return strings.NewReader(s) }},
		{"half", func(s string) io.Reader { return iotest.HalfReader(strings.NewReader(s)) }},
		{"byte", func(s string) io.Reader { return iotest.OneByteReader(strings.NewReader(s)) }},
	} {
		evs, consumed, got, err := scanLog(tc.r(complete+tail), nil)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if consumed != int64(len(complete)) {
			t.Errorf("%s: consumed %d; want %d", tc.name, consumed, len(complete))
		}
		if string(got) != tail {
			t.Errorf("%s: the tail is %d bytes; want %d", tc.name, len(got), len(tail))
		}
		if len(evs) == 0 {
			t.Errorf("%s: no events read", tc.name)
		}
		// A log that ends at a newline has no tail.
		if _, _, got, _ := scanLog(tc.r(complete), nil); len(got) != 0 {
			t.Errorf("%s: a complete log left a %d-byte tail", tc.name, len(got))
		}
	}
}

// A checkpoint that does not fit the log is ignored, and the log is replayed
// whole. The control proves the same checkpoint is used when it fits.
func TestABadCheckpointReplaysTheWholeLog(t *testing.T) {
	lines := checkpointLog(t)
	cut := len(lines) - 3
	for _, tc := range []struct {
		name  string
		spoil func(t *testing.T, path, cpPath string, cp *replayCheckpoint)
		used  bool
	}{
		{"control", func(*testing.T, string, string, *replayCheckpoint) {}, true},
		{"version", func(_ *testing.T, _, _ string, cp *replayCheckpoint) { cp.Version++ }, false},
		{"shorter log", func(t *testing.T, path, _ string, cp *replayCheckpoint) {
			writeLog(t, path, lines[:cut-1]...)
		}, false},
		{"replaced log", func(t *testing.T, path, _ string, cp *replayCheckpoint) {
			other := strings.Replace(lines[0], `"step":1`, `"step":7,"pad":"xx"`, 1)
			writeLog(t, path, append([]string{other}, lines[1:]...)...)
		}, false},
		{"no parse", func(t *testing.T, _, cpPath string, _ *replayCheckpoint) {}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(testsupport.TempDir(t), "events.jsonl")
			cpPath := filepath.Join(filepath.Dir(path), replayFile)
			writeLog(t, path, lines[:cut]...)
			run, err := replayFromLog(replayAgent(path))
			if err != nil {
				t.Fatal(err)
			}
			cp := run.cp
			cp.State.Transcript = []string{"POISON"}
			appendLog(t, path, strings.Join(lines[cut:], ""))
			tc.spoil(t, path, cpPath, &cp)
			if err := writeReplayCheckpoint(filepath.Dir(path), cp); err != nil {
				t.Fatal(err)
			}
			if tc.name == "no parse" {
				writeLog(t, cpPath, `{"version":`)
			}
			a := replayAgent(path)
			got, err := replayFromLog(a)
			if err != nil {
				t.Fatal(err)
			}
			poisoned := strings.Contains(strings.Join(a.Transcript(), "\n"), "POISON")
			if tc.used != poisoned || tc.used != (got.from > 0) {
				t.Errorf("checkpoint used = %v (from %d, poisoned %v); want %v", got.from > 0, got.from, poisoned, tc.used)
			}
		})
	}
}

// jsonShape lists the JSON names of a type's fields, nested types included.
func jsonShape(t reflect.Type) string {
	for t.Kind() == reflect.Pointer || t.Kind() == reflect.Slice || t.Kind() == reflect.Map {
		t = t.Elem()
	}
	if t.Kind() != reflect.Struct || t == reflect.TypeOf(time.Time{}) {
		return ""
	}
	var parts []string
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		if !f.IsExported() {
			continue
		}
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		if name == "" {
			name = f.Name
		}
		if inner := jsonShape(f.Type); inner != "" {
			name += "{" + inner + "}"
		}
		parts = append(parts, name)
	}
	return strings.Join(parts, " ")
}

// TKT-01M8T2N12C: the checkpoint's fields belong to its format version. A
// change to them fails here until replayVersion is bumped and its shape added.
func TestTheCheckpointFieldsMatchTheirVersion(t *testing.T) {
	shapes := map[int]string{
		1: "version offset fingerprint state{status activity transcript last_assistant pre_guard_assistant turns tool_calls last_event open_tools{ID Name Started} idle idle_since event_gen busy_gen booked{input_tokens output_tokens cache_read_tokens cache_write_tokens cost_usd cache_saved_usd reasoning_tokens reasoning_tokens_known image_output_tokens} cost_usd usage{input_tokens output_tokens cache_read_tokens cache_write_tokens cost_usd cache_saved_usd reasoning_tokens reasoning_tokens_known image_output_tokens} routes{Provider Model Reasoning Usage{input_tokens output_tokens cache_read_tokens cache_write_tokens cost_usd cache_saved_usd reasoning_tokens reasoning_tokens_known image_output_tokens} MaxPromptTokens} route{Provider Model Reasoning Usage{input_tokens output_tokens cache_read_tokens cache_write_tokens cost_usd cache_saved_usd reasoning_tokens reasoning_tokens_known image_output_tokens} MaxPromptTokens} own{Provider Model Reasoning Usage{input_tokens output_tokens cache_read_tokens cache_write_tokens cost_usd cache_saved_usd reasoning_tokens reasoning_tokens_known image_output_tokens} MaxPromptTokens} terminal prev{type time data folded}}",
	}
	got := jsonShape(reflect.TypeOf(replayCheckpoint{}))
	want, ok := shapes[replayVersion]
	if !ok {
		t.Fatalf("version %d has no recorded shape. Record it:\n%s", replayVersion, got)
	}
	if got != want {
		t.Errorf("the checkpoint fields changed under version %d. Bump replayVersion and record the new shape.\ngot:  %s\nwant: %s", replayVersion, got, want)
	}
}

// A stopped runner leaves a checkpoint that covers its whole log.
func TestAStoppedRunnerWritesACheckpoint(t *testing.T) {
	root := testsupport.TempDir(t)
	f := New(Config{Root: root, RepoRoot: root, NewRunner: func(a *Agent) Runner {
		return RunnerFunc(func(context.Context, Sink) error {
			log, err := OpenEventLog(a.EventLogPath)
			if err != nil {
				return err
			}
			defer log.Close()
			return log.Append(NewEvent("stdout", map[string]any{"text": "from the runner"}))
		})
	}})
	t.Cleanup(f.StopAll)
	a, err := f.SpawnReq(context.Background(), SpawnRequest{Task: "write a line"})
	if err != nil {
		t.Fatal(err)
	}
	a.Wait()
	cp := readCheckpoint(t, a.EventLogPath)
	info, err := os.Stat(a.EventLogPath)
	if err != nil {
		t.Fatal(err)
	}
	if cp.Version != replayVersion || cp.Offset != info.Size() {
		t.Errorf("checkpoint version %d offset %d; want %d and the log size %d", cp.Version, cp.Offset, replayVersion, info.Size())
	}
}

func readCheckpoint(t *testing.T, logPath string) replayCheckpoint {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(filepath.Dir(logPath), replayFile))
	if err != nil {
		t.Fatalf("no checkpoint: %v", err)
	}
	var cp replayCheckpoint
	if err := json.Unmarshal(b, &cp); err != nil {
		t.Fatal(err)
	}
	return cp
}

// Reload writes a checkpoint once it replays more than replayCheckpointEvery
// new bytes for an agent, and none below that.
func TestReloadWritesACheckpointPastTheThreshold(t *testing.T) {
	root := testsupport.TempDir(t)
	a := spawnStopped(t, archiveSwarm(t), "replay me") // 400 stdout lines
	_ = root
	cpPath := filepath.Join(filepath.Dir(a.EventLogPath), replayFile)
	info, err := os.Stat(a.EventLogPath)
	if err != nil {
		t.Fatal(err)
	}
	old := replayCheckpointEvery
	t.Cleanup(func() { replayCheckpointEvery = old })
	swarmRoot := filepath.Dir(filepath.Dir(filepath.Dir(a.EventLogPath)))

	for _, tc := range []struct {
		every int64
		want  bool
	}{{info.Size() + 1, false}, {info.Size() - 1, true}} {
		_ = os.Remove(cpPath)
		replayCheckpointEvery = tc.every
		if n, errs := heldSwarm(t, swarmRoot).Reload(); n != 1 || len(errs) > 0 {
			t.Fatalf("reload = %d, %v", n, errs)
		}
		_, err := os.Stat(cpPath)
		if got := err == nil; got != tc.want {
			t.Errorf("threshold %d for %d bytes: checkpoint written = %v; want %v", tc.every, info.Size(), got, tc.want)
		}
	}
	if cp := readCheckpoint(t, a.EventLogPath); cp.Offset != info.Size() {
		t.Errorf("the checkpoint covers %d bytes; want %d", cp.Offset, info.Size())
	}
}

// The archive keeps the log and leaves the checkpoint out.
func TestArchiveLeavesTheCheckpointOut(t *testing.T) {
	f := archiveSwarm(t)
	a := spawnStopped(t, f, "archive me")
	cpPath := filepath.Join(f.agentStateDir(a.ID), replayFile)
	if err := os.WriteFile(cpPath, []byte(`{"version":1}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := f.Archive(a.ID); err != nil {
		t.Fatal(err)
	}
	dst := f.agentArchiveDir(a.ID)
	if _, err := os.Stat(filepath.Join(dst, "events.jsonl.gz")); err != nil {
		t.Fatalf("control: the archive lacks the log: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dst, replayFile)); !os.IsNotExist(err) {
		t.Errorf("the archive holds replay.json: %v", err)
	}
}
