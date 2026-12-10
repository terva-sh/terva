package swarm

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
	"time"

	"terva.sh/terva/packages/testsupport"
)

// logHasProgress reports whether the file at path holds a tool_progress line,
// and how many lines it holds in all.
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
		if bytes.Contains(line, []byte(`"type":"tool_progress"`)) {
			progress = true
		}
	}
	return progress, lines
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
	if err := appendEventInExistingDir(path, NewEvent("tool_progress", map[string]any{"id": "c1", "text": "x"})); err != nil {
		t.Fatal(err)
	}
	if err := appendEventInExistingDir(path, NewEvent("turn_start", map[string]any{"step": 1})); err != nil {
		t.Fatal(err)
	}
	if p, n := logHasProgress(t, path); p || n != 1 {
		t.Fatalf("the log holds %d lines, progress %v; want the turn_start alone", n, p)
	}
}
