package swarm

import (
	"bytes"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"
)

// progressLog writes a log the way a long bash run leaves it: each tool call
// carries many tool_progress lines and one result. The proposal's real log was
// 95% progress lines.
func progressLog(tb testing.TB, calls, progressPerCall int) []byte {
	tb.Helper()
	var buf bytes.Buffer
	at := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	write := func(ev Event) {
		b, err := json.Marshal(ev)
		if err != nil {
			tb.Fatal(err)
		}
		buf.Write(b)
		buf.WriteByte('\n')
	}
	for c := 0; c < calls; c++ {
		id := fmt.Sprintf("call-%d", c)
		at = at.Add(time.Second)
		write(Event{Type: "tool_call", Time: at, Data: map[string]any{"id": id, "name": "bash"}})
		for p := 0; p < progressPerCall; p++ {
			at = at.Add(100 * time.Millisecond)
			write(Event{Type: "tool_progress", Time: at, Data: map[string]any{
				"id": id, "text": fmt.Sprintf("building step %d of %d\nok\n", p, progressPerCall),
			}})
		}
		at = at.Add(time.Second)
		write(Event{Type: "tool_result", Time: at, Data: map[string]any{"id": id, "content": []any{
			map[string]any{"type": "text", "text": "done"},
		}}})
	}
	return buf.Bytes()
}

// withoutProgress drops every tool_progress line from a log.
func withoutProgress(log []byte) []byte {
	var out bytes.Buffer
	for _, line := range bytes.SplitAfter(log, []byte("\n")) {
		if !bytes.Contains(line, []byte(`"type":"tool_progress"}`)) {
			out.Write(line)
		}
	}
	return out.Bytes()
}

func replayLog(t *testing.T, log []byte) AgentSnapshot {
	t.Helper()
	evs, err := readEvents(bytes.NewReader(log))
	if err != nil {
		t.Fatal(err)
	}
	a := &Agent{ID: "a1", status: StatusDetached, activity: "detached"}
	replayEventsIntoAgent(a, evs)
	return a.Snapshot()
}

// The replay reads nothing from a progress line but its time, so a log with
// those lines and one without them replay to the same agent. Only the
// heartbeat differs, and it must be the time of the last progress line.
func TestReplayIgnoresProgressExceptForTheHeartbeat(t *testing.T) {
	log := progressLog(t, 3, 5)
	// The run is still going: the log ends in progress lines of a fourth
	// call that has no result yet.
	last := time.Date(2026, 12, 1, 13, 0, 0, 0, time.UTC)
	var tailBuf bytes.Buffer
	for i, ev := range []Event{
		{Type: "tool_call", Time: last.Add(-3 * time.Second), Data: map[string]any{"id": "call-3", "name": "bash"}},
		{Type: "tool_progress", Time: last.Add(-2 * time.Second), Data: map[string]any{"id": "call-3", "text": "a"}},
		{Type: "tool_progress", Time: last, Data: map[string]any{"id": "call-3", "text": "b"}},
	} {
		b, err := json.Marshal(ev)
		if err != nil {
			t.Fatal(i, err)
		}
		tailBuf.Write(append(b, '\n'))
	}
	log = append(log, tailBuf.Bytes()...)

	with := replayLog(t, log)
	without := replayLog(t, withoutProgress(log))

	if !with.LastEvent.Equal(last) {
		t.Errorf("heartbeat = %v, want the last progress line's time %v", with.LastEvent, last)
	}
	if want := last.Add(-3 * time.Second); !without.LastEvent.Equal(want) {
		t.Errorf("control: heartbeat without progress = %v, want %v", without.LastEvent, want)
	}
	with.LastEvent, without.LastEvent = time.Time{}, time.Time{}
	if !reflect.DeepEqual(with, without) {
		t.Errorf("progress lines changed the replayed snapshot:\nwith:    %+v\nwithout: %+v", with, without)
	}
	if with.ToolCalls != 4 || len(with.OpenTools) != 1 {
		t.Errorf("replay counted %d tool calls with %d open, want 4 with 1 open", with.ToolCalls, len(with.OpenTools))
	}
}

// 🔑 A substring test for the progress type would drop this event, because
// its payload nests the same pair. The reader must keep it.
func TestReadEventsKeepsAnEventThatNestsTheProgressType(t *testing.T) {
	at := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	nested := Event{Type: "tool_result", Time: at, Data: map[string]any{
		"id":      "call-1",
		"details": map[string]any{"time": at.Format(time.RFC3339Nano), "type": "tool_progress"},
	}}
	b, err := json.Marshal(nested)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(b, []byte(`"time":"`+at.Format(time.RFC3339Nano)+`","type":"tool_progress"}`)) {
		t.Fatalf("the fixture no longer nests the progress pair: %s", b)
	}
	evs, err := readEvents(bytes.NewReader(append(b, '\n')))
	if err != nil {
		t.Fatal(err)
	}
	if len(evs) != 1 || evs[0].Type != "tool_result" || evs[0].folded {
		t.Fatalf("readEvents = %+v, want the one tool_result, decoded", evs)
	}
	if id, _ := evs[0].Data["id"].(string); id != "call-1" {
		t.Errorf("the kept event lost its payload: %+v", evs[0].Data)
	}
}

// A progress line that another writer laid out differently gets the full
// decode, and a run of canonical ones folds to a single event that carries
// the last time.
func TestReadEventsFoldsOnlyCanonicalProgressLines(t *testing.T) {
	at := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	lines := []string{
		`{"id":"c","text":"1","time":"` + at.Format(time.RFC3339Nano) + `","type":"tool_progress"}`,
		`{"id":"c","text":"2","time":"` + at.Add(time.Second).Format(time.RFC3339Nano) + `","type":"tool_progress"}`,
		`{"type":"tool_progress","id":"c","text":"3","time":"` + at.Add(2*time.Second).Format(time.RFC3339Nano) + `"}`,
		`{"id":"c","text":"4","time":"not a time","type":"tool_progress"}`,
	}
	evs, err := readEvents(strings.NewReader(strings.Join(lines, "\r\n") + "\n"))
	if err != nil {
		t.Fatal(err)
	}
	if len(evs) != 3 {
		t.Fatalf("got %d events, want 3 (one fold, two decodes): %+v", len(evs), evs)
	}
	if !evs[0].folded || !evs[0].Time.Equal(at.Add(time.Second)) {
		t.Errorf("first event = %+v, want a fold at %v", evs[0], at.Add(time.Second))
	}
	for _, ev := range evs[1:] {
		if ev.folded || ev.Type != "tool_progress" || ev.Data["text"] == nil {
			t.Errorf("a non-canonical progress line was not decoded: %+v", ev)
		}
	}
}

func BenchmarkReadEventsMostlyProgress(b *testing.B) {
	log := progressLog(b, 200, 20)
	b.SetBytes(int64(len(log)))
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := readEvents(bytes.NewReader(log)); err != nil {
			b.Fatal(err)
		}
	}
}
