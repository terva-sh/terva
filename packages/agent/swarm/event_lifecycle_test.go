package swarm

import (
	"fmt"
	"strings"
	"testing"
)

// lifecycleLog builds an events.jsonl body, one second apart per event.
func lifecycleLog(lines ...string) string {
	var b strings.Builder
	for i, l := range lines {
		fmt.Fprintf(&b, `{"time":"2026-11-27T00:20:%02d Z",%s}`+"\n", i, l)
	}
	return strings.ReplaceAll(b.String(), " Z", "Z")
}

// The core agent's per-turn turn_start carries "step" exactly like the
// task-level one, so counting every turn_start counts turns, not tasks. The
// 940294 log had ten turn_starts and one task.
func TestScanLifecycleCountsTasksNotTurns(t *testing.T) {
	log := lifecycleLog(
		`"type":"agent_ready","model":"m1"`,
		`"type":"turn_start","step":1`,
		`"type":"user_message","message":{}`,
		`"type":"turn_start","step":1`,
		`"type":"turn_end","stop":"tool_use"`,
		`"type":"turn_start","step":2`,
		`"type":"turn_end","stop":"end_turn"`,
		`"type":"task_end","step":1,"error":""`,
		`"type":"turn_start","step":2`,
		`"type":"user_message","message":{}`,
		`"type":"turn_start","step":1`,
		`"type":"tool_call","id":"a","name":"grep"`,
		`"type":"tool_call","id":"b","name":"bash"`,
		`"type":"tool_result","id":"a"`,
	)
	lc, err := ScanLifecycle(strings.NewReader(log), 0)
	if err != nil {
		t.Fatal(err)
	}
	if lc.TaskStarts != 2 || lc.TaskEnds != 1 {
		t.Fatalf("tasks = %d started, %d ended, want 2 and 1", lc.TaskStarts, lc.TaskEnds)
	}
	// The first task ended. The second did not, and that is the newest.
	if lc.NewestEnded {
		t.Error("the newest task has no end, but it reads as ended")
	}
	if len(lc.OpenCalls) != 1 || lc.OpenCalls[0].ID != "b" || lc.OpenCalls[0].Name != "bash" {
		t.Errorf("open calls = %+v, want only b (bash)", lc.OpenCalls)
	}
	if lc.LastEventType != "tool_result" || lc.LastEvent.Second() != 13 {
		t.Errorf("last event = %s at %v, want tool_result at :13", lc.LastEventType, lc.LastEvent)
	}
	var types []string
	for _, m := range lc.Marks {
		types = append(types, m.Type)
	}
	if got := strings.Join(types, ","); got != "agent_ready,turn_start,task_end,turn_start" {
		t.Errorf("marks = %s, want agent_ready,turn_start,task_end,turn_start", got)
	}
}

// A legacy turn_end with "step" is a task end. A core turn_end with "stop"
// is not, and neither moves the counts.
func TestScanLifecycleEndings(t *testing.T) {
	for _, tc := range []struct {
		name, last  string
		ended, intr bool
		errMsg      string
	}{
		{"task end", `"type":"task_end","step":1,"error":""`, true, false, ""},
		{"legacy end", `"type":"turn_end","step":1,"error":""`, true, false, ""},
		{"error", `"type":"task_end","step":1,"error":"boom"`, true, false, "boom"},
		{"interrupted", `"type":"task_end","step":1,"error":"","interrupted":true`, true, true, ""},
		{"core turn end", `"type":"turn_end","stop":"end_turn"`, false, false, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lc, err := ScanLifecycle(strings.NewReader(lifecycleLog(`"type":"turn_start","step":1`, tc.last,
				`"type":"agent_stopped","reason":"shutdown"`)), 0)
			if err != nil {
				t.Fatal(err)
			}
			if lc.NewestEnded != tc.ended || lc.NewestInterrupted != tc.intr || lc.NewestError != tc.errMsg {
				t.Errorf("ending = %v/%v/%q, want %v/%v/%q", lc.NewestEnded, lc.NewestInterrupted, lc.NewestError, tc.ended, tc.intr, tc.errMsg)
			}
			if want := map[bool]int{true: 1, false: 0}[tc.ended]; lc.TaskEnds != want {
				t.Errorf("task ends = %d, want %d", lc.TaskEnds, want)
			}
			if len(lc.Stops) != 1 || lc.Stops[0] != "shutdown" {
				t.Errorf("stops = %v, want [shutdown]", lc.Stops)
			}
		})
	}
}

// A log past the limit reads a prefix and says so.
func TestScanLifecycleLimit(t *testing.T) {
	log := lifecycleLog(`"type":"turn_start","step":1`, `"type":"task_end","step":1`)
	first := strings.Index(log, "\n") + 1
	lc, err := ScanLifecycle(strings.NewReader(log), int64(first))
	if err != nil {
		t.Fatal(err)
	}
	if !lc.Truncated || lc.Events != 1 || lc.TaskEnds != 0 {
		t.Errorf("got truncated=%v events=%d ends=%d, want true, 1, 0", lc.Truncated, lc.Events, lc.TaskEnds)
	}
	lc, _ = ScanLifecycle(strings.NewReader(log), int64(len(log)))
	if lc.Truncated || lc.Events != 2 {
		t.Errorf("a log of exactly the limit: truncated=%v events=%d, want false, 2", lc.Truncated, lc.Events)
	}
}

// A damaged log of calls with no results keeps the newest calls, bounded.
func TestScanLifecycleBoundsOpenCalls(t *testing.T) {
	var lines []string
	n := 3 * LifecycleOpenCallCap
	for i := 0; i < n; i++ {
		lines = append(lines, fmt.Sprintf(`"type":"tool_call","id":"c%d","name":"bash"`, i))
	}
	var b strings.Builder
	for _, l := range lines {
		b.WriteString("{" + l + "}\n")
	}
	lc, err := ScanLifecycle(strings.NewReader(b.String()), 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(lc.OpenCalls) != LifecycleOpenCallCap || lc.OpenCallsEvicted != n-LifecycleOpenCallCap {
		t.Fatalf("kept %d, evicted %d, want %d and %d", len(lc.OpenCalls), lc.OpenCallsEvicted, LifecycleOpenCallCap, n-LifecycleOpenCallCap)
	}
	if last := lc.OpenCalls[len(lc.OpenCalls)-1].ID; last != fmt.Sprintf("c%d", n-1) {
		t.Errorf("newest open call = %s, want c%d", last, n-1)
	}
}
