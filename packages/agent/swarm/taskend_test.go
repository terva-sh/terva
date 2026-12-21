package swarm

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"terva.sh/terva/packages/testsupport"
)

// taskEndCases are logs whose newest task ended in each way LastTaskEnd
// tells apart, and the lines that decide nothing in between.
func taskEndCases() map[string][]Event {
	msg := NewEvent("assistant_message", map[string]any{"text": "working"})
	coreTurn := NewEvent("turn_end", map[string]any{"stop": "end"})
	progress := NewEvent(progressEvent, map[string]any{"id": "t1", "text": "x"})
	end := func(step int, errMsg string, interrupted bool) Event {
		d := map[string]any{"step": float64(step), "error": errMsg}
		if interrupted {
			d["interrupted"] = true
		}
		return NewEvent("task_end", d)
	}
	return map[string][]Event{
		"empty":                {},
		"no end":               {msg, coreTurn, progress},
		"ran to its end":       {msg, end(1, "", false), progress, progress},
		"ended with an error":  {end(1, "boom", false)},
		"stopped by shutdown":  {end(1, "context canceled", true), NewEvent("agent_stopped", map[string]any{"reason": "shutdown"})},
		"the newest end":       {end(1, "", false), end(2, "late", true)},
		"legacy form":          {NewEvent("turn_end", map[string]any{"step": float64(1), "error": ""})},
		"second task, no end":  {NewEvent("turn_start", map[string]any{"step": float64(1)}), end(1, "", false), NewEvent("turn_start", map[string]any{"step": float64(2)}), msg},
		"second task, message": {end(1, "", false), NewEvent("user_message", map[string]any{})},
		"second task ended":    {end(1, "boom", false), NewEvent("turn_start", map[string]any{"step": float64(2)}), msg, coreTurn, end(2, "", false)},
	}
}

func eventLines(t *testing.T, evs []Event) []string {
	t.Helper()
	out := make([]string, len(evs))
	for i, ev := range evs {
		b, err := json.Marshal(ev)
		if err != nil {
			t.Fatal(err)
		}
		out[i] = string(b) + "\n"
	}
	return out
}

// countingReaderAt counts the bytes a reader asks for.
type countingReaderAt struct {
	r    io.ReaderAt
	read atomic.Int64
}

func (c *countingReaderAt) ReadAt(p []byte, off int64) (int, error) {
	n, err := c.r.ReadAt(p, off)
	c.read.Add(int64(n))
	return n, err
}

// LastTaskEndInLog answers as LastTaskEnd over ReadEventLog does, for every
// case, at chunk sizes that split lines anywhere. The log also carries a
// malformed line, a CRLF line and a final line with no newline.
func TestLastTaskEndInLogMatchesLastTaskEnd(t *testing.T) {
	dir := testsupport.TempDir(t)
	for name, evs := range taskEndCases() {
		lines := eventLines(t, evs)
		variants := map[string]string{
			"plain": strings.Join(lines, ""),
			// A malformed line and a blank line decide nothing.
			"noise": "not json\n\n" + strings.Join(lines, "") + "{\"half\":\n",
			"crlf":  strings.ReplaceAll(strings.Join(lines, ""), "\n", "\r\n"),
		}
		if n := len(lines); n > 0 {
			// The newest event has no newline: both readers still read it.
			variants["no newline"] = strings.TrimSuffix(strings.Join(lines, ""), "\n")
		}
		for vname, text := range variants {
			path := filepath.Join(dir, "events.jsonl")
			if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
				t.Fatal(err)
			}
			full, err := ReadEventLog(path)
			if err != nil {
				t.Fatal(err)
			}
			wantErr, wantIn, wantOK := LastTaskEnd(full)
			gotErr, gotIn, gotOK, err := LastTaskEndInLog(path)
			if err != nil || gotErr != wantErr || gotIn != wantIn || gotOK != wantOK {
				t.Errorf("%s/%s: LastTaskEndInLog = (%q, %v, %v, %v); want (%q, %v, %v)",
					name, vname, gotErr, gotIn, gotOK, err, wantErr, wantIn, wantOK)
			}
			for _, chunk := range []int64{1, 2, 7, 64} {
				r := strings.NewReader(text)
				gotErr, gotIn, gotOK, err := lastTaskEndAt(r, int64(len(text)), chunk)
				if err != nil || gotErr != wantErr || gotIn != wantIn || gotOK != wantOK {
					t.Errorf("%s/%s chunk %d: (%q, %v, %v, %v); want (%q, %v, %v)",
						name, vname, chunk, gotErr, gotIn, gotOK, err, wantErr, wantIn, wantOK)
				}
			}
		}
	}
	if _, _, ok, err := LastTaskEndInLog(filepath.Join(dir, "absent.jsonl")); ok || err != nil {
		t.Errorf("a missing log: ok=%v err=%v; want no end and no error", ok, err)
	}
}

// On a large log the recap reads the end and not the whole file, and its
// answer is the one LastTaskEnd gets from every event.
func TestLastTaskEndInLogReadsTheEndOfALargeLog(t *testing.T) {
	var sb strings.Builder
	filler := eventLines(t, []Event{
		NewEvent("turn_start", map[string]any{"step": float64(1)}),
		NewEvent("assistant_message", map[string]any{"text": strings.Repeat("a", 200)}),
		NewEvent(progressEvent, map[string]any{"id": "t1", "text": strings.Repeat("p", 100)}),
	})
	for i := 0; sb.Len() < 8<<20; i++ {
		sb.WriteString(filler[i%len(filler)])
	}
	tail := eventLines(t, []Event{
		NewEvent("task_end", map[string]any{"step": float64(1), "error": "boom"}),
		NewEvent("agent_stopped", map[string]any{"reason": "shutdown"}),
	})
	text := sb.String() + strings.Join(tail, "")
	path := filepath.Join(testsupport.TempDir(t), "events.jsonl")
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}

	full, err := ReadEventLog(path)
	if err != nil {
		t.Fatal(err)
	}
	wantErr, wantIn, wantOK := LastTaskEnd(full)
	if !wantOK || wantErr != "boom" {
		t.Fatalf("the fixture's own answer is (%q, %v, %v); want the boom end", wantErr, wantIn, wantOK)
	}

	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	c := &countingReaderAt{r: f}
	gotErr, gotIn, gotOK, err := lastTaskEndAt(c, int64(len(text)), taskEndChunk)
	if err != nil || gotErr != wantErr || gotIn != wantIn || gotOK != wantOK {
		t.Fatalf("lastTaskEndAt = (%q, %v, %v, %v); want (%q, %v, %v)", gotErr, gotIn, gotOK, err, wantErr, wantIn, wantOK)
	}
	if read := c.read.Load(); read > taskEndChunk {
		t.Errorf("the recap read %d of %d bytes; want at most one %d-byte chunk", read, len(text), taskEndChunk)
	}

	// The control: with no end in the log, the scan reads back to the
	// newest turn start and stops there, still short of the whole file.
	noEnd := sb.String()
	c = &countingReaderAt{r: strings.NewReader(noEnd)}
	if _, _, ok, err := lastTaskEndAt(c, int64(len(noEnd)), taskEndChunk); ok || err != nil {
		t.Fatalf("a log with no end: ok=%v err=%v", ok, err)
	}
	if read := c.read.Load(); read >= int64(len(noEnd)) {
		t.Errorf("a log with no end read %d of %d bytes; want less than the whole file", read, len(noEnd))
	}
}

// One long line costs a few buffers, not one per chunk. A 1 MiB line read
// 4 KiB at a time is 256 chunks, and a buffer copied per chunk allocates on
// each of them.
func TestLastTaskEndAtGrowsItsBufferGeometrically(t *testing.T) {
	long := eventLines(t, []Event{
		NewEvent("task_end", map[string]any{"step": float64(1), "error": strings.Repeat("e", 1<<20)}),
	})[0]
	r := strings.NewReader(long)
	var gotErr string
	allocs := testing.AllocsPerRun(3, func() {
		gotErr, _, _, _ = lastTaskEndAt(r, int64(len(long)), 4<<10)
	})
	if len(gotErr) != 1<<20 {
		t.Fatalf("the long end read back with a %d-byte error; want %d", len(gotErr), 1<<20)
	}
	if allocs > 64 {
		t.Errorf("one 1 MiB line took %.0f allocations over 256 chunks; want a few buffers", allocs)
	}
}

// The newline search covers each byte about once. A 1 MiB line read 4 KiB at
// a time is 256 chunks, and a search over the whole unfinished line on each
// chunk covers about 128 MiB.
func TestLastTaskEndAtSearchesEachByteOnce(t *testing.T) {
	long := eventLines(t, []Event{
		NewEvent("task_end", map[string]any{"step": float64(1), "error": strings.Repeat("e", 1<<20)}),
	})[0]
	var searched int
	orig := lastNewline
	lastNewline = func(b []byte, c byte) int {
		searched += len(b)
		return orig(b, c)
	}
	t.Cleanup(func() { lastNewline = orig })

	gotErr, _, ok, err := lastTaskEndAt(strings.NewReader(long), int64(len(long)), 4<<10)
	if err != nil || !ok || len(gotErr) != 1<<20 {
		t.Fatalf("the long end read back as ok=%v err=%v with a %d-byte error", ok, err, len(gotErr))
	}
	if searched > 2*len(long) {
		t.Errorf("the newline search covered %d bytes of a %d-byte log; want at most twice the log", searched, len(long))
	}
}

// A file that shrinks under the reader is an error, not a verdict.
func TestLastTaskEndAtReportsAShortRead(t *testing.T) {
	text := strings.Join(eventLines(t, taskEndCases()["ran to its end"]), "")
	_, _, ok, err := lastTaskEndAt(strings.NewReader(text), int64(len(text))+10, 64)
	if ok || err == nil {
		t.Fatalf("ok=%v err=%v; want an error", ok, err)
	}
	if !strings.Contains(err.Error(), fmt.Sprint(len(text)+10)) {
		t.Errorf("the error %q does not name the size", err)
	}
}
