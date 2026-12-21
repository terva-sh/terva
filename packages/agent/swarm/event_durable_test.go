package swarm

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"terva.sh/terva/packages/testsupport"
)

// transientTypes are the event types that stay out of events.jsonl.
var transientTypes = []string{"tool_progress", "text_delta", "reasoning_delta", "tool_use_args"}

// logHasProgress reports whether the file at path holds a line of a
// transient type, and how many lines it holds in all.
func logHasProgress(t *testing.T, path string) (progress bool, lines int) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range bytes.Split(bytes.TrimSpace(b), []byte("\n")) {
		if len(line) == 0 {
			continue
		}
		lines++
		for _, typ := range transientTypes {
			if bytes.Contains(line, []byte(`"type":"`+typ+`"`)) {
				progress = true
			}
		}
	}
	return progress, lines
}

// TKT-01M9NYJY9N: Durable rejects each transient type and accepts the
// finished events that hold what they stream.
func TestDurableRejectsTheStreamingEvents(t *testing.T) {
	for _, typ := range transientTypes {
		if Durable(Event{Type: typ}) {
			t.Errorf("Durable(%s) = true; want false", typ)
		}
	}
	for _, typ := range []string{"assistant_message", "tool_call", "tool_result", "usage", "task_end", "turn_start", "user_message", "agent_stopped"} {
		if !Durable(Event{Type: typ}) {
			t.Errorf("Durable(%s) = false; want true", typ)
		}
	}
}

// TKT-01M9NYJY9N: the replay derives the same state from a log with the
// streaming deltas as from the same log without them. Each delta takes the
// time of the finished event it precedes, as a stream ends before its event.
func TestTheReplayIgnoresTheDeltas(t *testing.T) {
	lines := checkpointLog(t)
	var with []string
	for _, line := range lines {
		var ev Event
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			t.Fatal(err)
		}
		var deltas []Event
		switch ev.Type {
		case "assistant_message":
			deltas = []Event{
				{Type: "reasoning_delta", Time: ev.Time, Data: map[string]any{"delta": "thinking"}},
				{Type: "text_delta", Time: ev.Time, Data: map[string]any{"delta": "the answer"}},
			}
		case "tool_call":
			deltas = []Event{{Type: "tool_use_args", Time: ev.Time, Data: map[string]any{"id": ev.Data["id"], "delta": `{"x":1}`}}}
		}
		for _, d := range deltas {
			b, err := json.Marshal(d)
			if err != nil {
				t.Fatal(err)
			}
			with = append(with, string(b)+"\n")
		}
		with = append(with, line)
	}
	if len(with) <= len(lines)+2 {
		t.Fatalf("the fixture gained %d delta lines; want at least 3", len(with)-len(lines))
	}

	dir := testsupport.TempDir(t)
	plain, deltas := filepath.Join(dir, "plain.jsonl"), filepath.Join(dir, "deltas.jsonl")
	writeLog(t, plain, lines...)
	writeLog(t, deltas, with...)
	sameDerived(t, "with deltas", fullReplay(t, deltas), fullReplay(t, plain))
}

// TKT-01M9NYJY9N: IngestEvent writes none of the streaming deltas, and
// OnEvent still hears each of them.
func TestIngestEventKeepsTheDeltasOutOfTheLog(t *testing.T) {
	path := filepath.Join(testsupport.TempDir(t), "events.jsonl")
	log, err := OpenEventLog(path)
	if err != nil {
		t.Fatal(err)
	}
	defer log.Close()
	a := &Agent{ID: "durable-2", EventLogPath: path}
	var seen []string
	a.SetOnEvent(func(ev Event) { seen = append(seen, ev.Type) })

	at := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	evs := []Event{
		{Type: "reasoning_delta", Time: at, Data: map[string]any{"delta": "think"}},
		{Type: "text_delta", Time: at.Add(time.Second), Data: map[string]any{"delta": "hi"}},
		{Type: "tool_use_args", Time: at.Add(2 * time.Second), Data: map[string]any{"id": "c1", "delta": `{"cmd"`}},
		{Type: "tool_call", Time: at.Add(3 * time.Second), Data: map[string]any{"id": "c1", "name": "bash"}},
	}
	for _, ev := range evs {
		IngestEvent(ev, log, agentSink{a: a}, a)
	}

	if p, n := logHasProgress(t, path); p || n != 1 {
		t.Fatalf("the log holds %d lines, delta %v; want the tool_call alone", n, p)
	}
	if len(seen) != 4 || seen[0] != "reasoning_delta" || seen[1] != "text_delta" || seen[2] != "tool_use_args" {
		t.Errorf("OnEvent saw %v; want all four events", seen)
	}
}

// TKT-01M8T2N0MW: the native runner's IngestEvent writes no tool_progress to
// events.jsonl. The live side still gets each one: OnEvent sees it, and it
// advances the heartbeat that the dashboard reads.
func TestIngestEventKeepsProgressOutOfTheLog(t *testing.T) {
	path := filepath.Join(testsupport.TempDir(t), "events.jsonl")
	log, err := OpenEventLog(path)
	if err != nil {
		t.Fatal(err)
	}
	defer log.Close()
	a := &Agent{ID: "durable-1", EventLogPath: path}
	var seen []string
	a.SetOnEvent(func(ev Event) { seen = append(seen, ev.Type) })

	at := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	call := Event{Type: "tool_call", Time: at, Data: map[string]any{"id": "c1", "name": "bash"}}
	progress := Event{Type: "tool_progress", Time: at.Add(time.Minute), Data: map[string]any{"id": "c1", "text": "step 1\n"}}
	IngestEvent(call, log, agentSink{a: a}, a)
	IngestEvent(progress, log, agentSink{a: a}, a)

	if p, n := logHasProgress(t, path); p || n != 1 {
		t.Fatalf("the log holds %d lines, progress %v; want the tool_call alone", n, p)
	}
	if len(seen) != 2 || seen[1] != "tool_progress" {
		t.Errorf("OnEvent saw %v; want tool_call then tool_progress", seen)
	}
	if _, _, last := a.Progress(); !last.Equal(progress.Time) {
		t.Errorf("the heartbeat reads %v; want the progress event's time %v", last, progress.Time)
	}
}

// The writer outside the run lock goes through the same predicate.
func TestAppendInExistingDirKeepsProgressOutOfTheLog(t *testing.T) {
	path := filepath.Join(testsupport.TempDir(t), "events.jsonl")
	for _, typ := range transientTypes {
		if err := appendEventInExistingDir(path, NewEvent(typ, map[string]any{"id": "c1", "text": "x"})); err != nil {
			t.Fatal(err)
		}
	}
	if err := appendEventInExistingDir(path, NewEvent("turn_start", map[string]any{"step": 1})); err != nil {
		t.Fatal(err)
	}
	if p, n := logHasProgress(t, path); p || n != 1 {
		t.Fatalf("the log holds %d lines, progress %v; want the turn_start alone", n, p)
	}
}
