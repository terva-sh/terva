package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"terva.sh/terva/packages/agent/swarm"
	"terva.sh/terva/packages/session"
	"terva.sh/terva/packages/testsupport"
)

// lifecycleChildLog is a sub-agent that finished one task, took a second, and
// died in it with two calls in flight. It is the shape of the 940294 hang: the
// log stops after tool calls, with no task_end and no agent_stopped.
const lifecycleChildLog = `{"time":"2026-11-27T00:20:00Z","type":"agent_ready","model":"m1"}
{"time":"2026-11-27T00:20:01Z","type":"turn_start","step":1}
{"time":"2026-11-27T00:20:02Z","type":"user_message","message":{}}
{"time":"2026-11-27T00:20:03Z","type":"turn_start","step":1}
{"time":"2026-11-27T00:20:04Z","type":"turn_end","stop":"end_turn"}
{"time":"2026-11-27T00:20:05Z","type":"task_end","step":1,"error":""}
{"time":"2026-11-27T00:20:06Z","type":"turn_start","step":2}
{"time":"2026-11-27T00:20:07Z","type":"user_message","message":{}}
{"time":"2026-11-27T00:20:08Z","type":"turn_start","step":1}
{"time":"2026-11-27T00:20:09Z","type":"tool_call","id":"call_done","name":"read"}
{"time":"2026-11-27T00:20:10Z","type":"tool_result","id":"call_done"}
{"time":"2026-11-27T00:20:11Z","type":"tool_call","id":"call_grep_1","name":"grep"}
{"time":"2026-11-27T00:20:12Z","type":"tool_call","id":"call_bash_2","name":"bash"}
`

func lifecycleFixture(t *testing.T, log string) (*SessionInspectTool, string) {
	t.Helper()
	home := testsupport.TempDir(t)
	cwd := testsupport.TempDir(t)
	writeSwarmChildFixture(t, home, "child-1", cwd, cwd, "first task", "done", "second task")
	if log != "" {
		if err := os.WriteFile(swarm.AgentEventLogPath(swarm.DefaultRoot(home), "child-1"), []byte(log), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return &SessionInspectTool{TervaHome: home, CWD: cwd, Sandbox: NewSandbox(cwd)}, home
}

func runInspect(t *testing.T, tool *SessionInspectTool, args string) (string, map[string]any) {
	t.Helper()
	res, err := tool.Execute(context.Background(), json.RawMessage(args), func(string) {})
	if err != nil {
		t.Fatalf("Execute(%s): %v", args, err)
	}
	if res.IsError {
		t.Fatalf("Execute(%s) refused: %s", args, inspectText(t, res))
	}
	det, _ := res.Details.(map[string]any)
	return inspectText(t, res), det
}

// Stats on a sub-agent id reads the event log beside the transcript, and says
// that the newest task has no end. The transcript alone cannot say it.
func TestSessionInspectStatsReportsAChildTaskWithNoEnd(t *testing.T) {
	tool, _ := lifecycleFixture(t, lifecycleChildLog)
	got, det := runInspect(t, tool, `{"session_id":"child-1","stats":true}`)

	for _, want := range []string{
		"sub-agent lifecycle (events.jsonl, 13 events)",
		"tasks: 2 started, 1 ended",
		"newest task: NO END in the log",
		"last event: 2026-11-27 00:20:12 (tool_call)",
		"stopped: no agent_stopped event",
		"tool calls with no result (2):",
		"call_grep_1",
		"call_bash_2",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("stats lacks %q:\n%s", want, got)
		}
	}
	// The read call has its result, so it is not open.
	if strings.Contains(got, "call_done") {
		t.Errorf("a call with a result is listed as open:\n%s", got)
	}
	if line := lineWith(got, "call_bash_2"); !strings.Contains(line, "bash") {
		t.Errorf("an open call must carry its tool name, got %q", line)
	}
	if det["task_starts"] != 2 || det["task_ends"] != 1 || det["newest_task_ended"] != false {
		t.Errorf("details = %+v, want 2 starts, 1 end, newest not ended", det)
	}
	open, _ := det["open_tool_calls"].([]map[string]any)
	if len(open) != 2 || open[0]["id"] != "call_grep_1" || open[1]["name"] != "bash" {
		t.Errorf("open_tool_calls = %+v", det["open_tool_calls"])
	}
}

// A task that ran to its end reads as ended, and an agent_stopped reason shows.
func TestSessionInspectStatsReportsAChildThatEnded(t *testing.T) {
	log := lifecycleChildLog +
		`{"time":"2026-11-27T00:20:13Z","type":"tool_result","id":"call_grep_1"}` + "\n" +
		`{"time":"2026-11-27T00:20:14Z","type":"tool_result","id":"call_bash_2"}` + "\n" +
		`{"time":"2026-11-27T00:20:15Z","type":"task_end","step":2,"error":"","interrupted":true}` + "\n" +
		`{"time":"2026-11-27T00:20:16Z","type":"agent_stopped","reason":"shutdown"}` + "\n"
	tool, _ := lifecycleFixture(t, log)
	got, det := runInspect(t, tool, `{"session_id":"child-1","stats":true}`)
	// The details carry the outcome the text names, so a caller that reads
	// them can tell a stop from a clean end without parsing the text.
	if det["newest_task_ended"] != true || det["newest_task_interrupted"] != true || det["newest_task_error"] != "" {
		t.Errorf("details outcome = %v/%v/%q, want ended, interrupted, no error", det["newest_task_ended"], det["newest_task_interrupted"], det["newest_task_error"])
	}
	if stops, _ := det["stops"].([]string); len(stops) != 1 || stops[0] != "shutdown" {
		t.Errorf("details stops = %v, want [shutdown]", det["stops"])
	}
	for _, want := range []string{"tasks: 2 started, 2 ended", "newest task: stopped before its end", "stopped: shutdown"} {
		if !strings.Contains(got, want) {
			t.Errorf("stats lacks %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "tool calls with no result") {
		t.Errorf("every call has a result, but the report lists open calls:\n%s", got)
	}
}

// A sub-agent with no event log says so, rather than reporting zero tasks.
func TestSessionInspectStatsSaysWhenTheChildLogIsMissing(t *testing.T) {
	tool, _ := lifecycleFixture(t, "")
	got, det := runInspect(t, tool, `{"session_id":"child-1","stats":true}`)
	if !strings.Contains(got, "no events.jsonl beside the transcript") {
		t.Errorf("stats does not name the missing log:\n%s", got)
	}
	if _, ok := det["task_starts"]; ok {
		t.Errorf("a missing log must not report task counts, details = %+v", det)
	}
}

// A project session has no event log, and its stats carry no lifecycle part.
func TestSessionInspectStatsLeavesAProjectSessionAlone(t *testing.T) {
	home := testsupport.TempDir(t)
	cwd := testsupport.TempDir(t)
	writeSessionFixture(t, filepath.Join(session.SessionsDir(home, cwd), "proj-1.jsonl"), cwd, "hello", "hi")
	tool := &SessionInspectTool{TervaHome: home, CWD: cwd, Sandbox: NewSandbox(cwd)}
	got, _ := runInspect(t, tool, `{"session_id":"proj-1","stats":true}`)
	if strings.Contains(got, "lifecycle") {
		t.Errorf("a project session must carry no lifecycle part:\n%s", got)
	}
}

// List mode with the lifecycle kind shows the task starts, the task ends, and
// the stops from the log, and nothing from the transcript.
func TestSessionInspectListsLifecycleRows(t *testing.T) {
	log := lifecycleChildLog +
		`{"time":"2026-11-27T00:20:16Z","type":"agent_stopped","reason":"exit","code":2,"error":"killed"}` + "\n"
	tool, _ := lifecycleFixture(t, log)
	got, det := runInspect(t, tool, `{"session_id":"child-1","event_kinds":["lifecycle"]}`)

	var kinds []string
	for _, l := range strings.Split(got, "\n") {
		if !strings.HasPrefix(l, "[#") {
			continue
		}
		if !strings.Contains(l, "row -] lifecycle") {
			t.Errorf("a non-lifecycle row passed the filter: %q", l)
		}
		f := strings.Fields(l[strings.Index(l, "lifecycle")+len("lifecycle"):])
		kinds = append(kinds, f[0])
	}
	want := "agent_ready,turn_start,task_end,turn_start,agent_stopped"
	if strings.Join(kinds, ",") != want {
		t.Errorf("lifecycle rows = %v, want %s\n%s", kinds, want, got)
	}
	if !strings.Contains(got, "the sub-agent stopped: exit, exit code 2, killed") {
		t.Errorf("the stop row lacks its reason, code and error:\n%s", got)
	}
	if det["total"] != 5 {
		t.Errorf("total = %v, want 5", det["total"])
	}

	// The default listing interleaves the rows with the transcript.
	all, _ := runInspect(t, tool, `{"session_id":"child-1"}`)
	if !strings.Contains(all, "lifecycle") || !strings.Contains(all, "second task") {
		t.Errorf("the default listing must carry both the transcript and the lifecycle rows:\n%s", all)
	}
}

// A child with lifecycle marks but no transcript messages still gets the
// timing diagnosis. The marks must not hide that the transcript is empty.
func TestSessionInspectEmptyChildIgnoresMarks(t *testing.T) {
	home := testsupport.TempDir(t)
	cwd := testsupport.TempDir(t)
	writeSwarmChildFixture(t, home, "child-2", cwd, cwd)
	if err := os.WriteFile(swarm.AgentEventLogPath(swarm.DefaultRoot(home), "child-2"),
		[]byte(lifecycleChildLog), 0o600); err != nil {
		t.Fatal(err)
	}
	tool := &SessionInspectTool{TervaHome: home, CWD: cwd}
	res, err := tool.Execute(context.Background(), json.RawMessage(`{"session_id":"child-2"}`), func(string) {})
	if err != nil {
		t.Fatal(err)
	}
	if got := inspectText(t, res); !strings.Contains(got, "is running but has not completed its first message") {
		t.Errorf("an empty child transcript lost its diagnosis to the marks: %q", got)
	}
}

// A provider error and the lifecycle marks list in one timestamp order. The
// error at :04 falls between the task start at :01 and the task end at :05.
// Both drain points must merge: a stamped message after them all, and the
// final drain when the only message is older than them all.
func TestSessionInspectMergesMarksAndErrorsByTime(t *testing.T) {
	for _, msgAt := range []string{"2026-11-27T00:20:30Z", "2026-11-27T00:19:00Z"} {
		t.Run(msgAt, func(t *testing.T) {
			tool, home := lifecycleFixture(t, lifecycleChildLog)
			path := swarm.AgentSessionPath(swarm.DefaultRoot(home), "child-1")
			body := `{"type":"meta","meta":{"id":"x","cwd":"/w","format_version":2}}` + "\n" +
				`{"type":"message","message":{"role":"user","content":[{"type":"text","text":"go"}],"time":"` + msgAt + `"}}` + "\n"
			if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			writeErrorSidecar(t, path,
				`{"time":"2026-11-27T00:20:04Z","error":"overloaded","provider":"p","model":"m"}`)
			got, _ := runInspect(t, tool, `{"session_id":"child-1","event_kinds":["lifecycle","error"]}`)
			start := strings.Index(got, "step 2, a task starts")
			first := strings.Index(got, "step 1, a task starts")
			errAt := strings.Index(got, "overloaded")
			end := strings.Index(got, "task_end step 1")
			if first < 0 || errAt < 0 || end < 0 || start < 0 {
				t.Fatalf("missing a row (start1=%d err=%d end=%d start2=%d):\n%s", first, errAt, end, start, got)
			}
			if !(first < errAt && errAt < end && end < start) {
				t.Errorf("rows out of time order, want task start, error, task end, next start:\n%s", got)
			}
		})
	}
}

// An evicted call is not a known open call. The count names only the tracked
// calls with no result, and a note names the tracking limit.
func TestSessionInspectStatsDoesNotCountEvictedCalls(t *testing.T) {
	var b strings.Builder
	b.WriteString(`{"time":"2026-11-27T00:20:00Z","type":"turn_start","step":1}` + "\n")
	n := swarm.LifecycleOpenCallCap + 1
	for i := 0; i < n; i++ {
		fmt.Fprintf(&b, `{"time":"2026-11-27T00:20:01Z","type":"tool_call","id":"c%d","name":"bash"}`+"\n", i)
	}
	// Results for the evicted c0 and for every tracked call but the last.
	for i := 0; i < n-1; i++ {
		fmt.Fprintf(&b, `{"time":"2026-11-27T00:20:02Z","type":"tool_result","id":"c%d"}`+"\n", i)
	}
	tool, _ := lifecycleFixture(t, b.String())
	got, det := runInspect(t, tool, `{"session_id":"child-1","stats":true}`)
	if !strings.Contains(got, "tool calls with no result (1):") {
		t.Errorf("want one open call, the evicted one must not count:\n%s", got)
	}
	if strings.Contains(got, "older\n") && strings.Contains(got, "…and") {
		t.Errorf("an evicted call is listed as a hidden open call:\n%s", got)
	}
	if !strings.Contains(got, "1 older calls passed the tracking limit of 1024") {
		t.Errorf("the eviction note is missing:\n%s", got)
	}
	if open, _ := det["open_tool_calls"].([]map[string]any); len(open) != 1 || open[0]["id"] != fmt.Sprintf("c%d", n-1) {
		t.Errorf("open_tool_calls = %+v, want only c%d", det["open_tool_calls"], n-1)
	}
}

func lineWith(s, sub string) string {
	for _, l := range strings.Split(s, "\n") {
		if strings.Contains(l, sub) {
			return l
		}
	}
	return ""
}
