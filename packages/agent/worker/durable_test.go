package worker

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"runtime"
	"sync"
	"testing"
	"time"

	"terva.sh/terva/packages/agent/swarm"
)

// TKT-01M8T2N0MW: a foreign backend's translated events reach events.jsonl
// through the same predicate as the native runner's, so its tool_progress
// stays out of the log too.
func TestAWorkersProgressStaysOutOfTheLog(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("scripts a POSIX shell child")
	}
	if testing.Short() {
		t.Skip("spawns a child process")
	}
	backend := Backend{
		Name:          "fake-progress",
		SelfAssembles: true,
		Translate: func(line []byte) []Event {
			var m map[string]any
			if json.Unmarshal(line, &m) != nil {
				return nil
			}
			typ, _ := m["type"].(string)
			delete(m, "type")
			return []Event{{Type: typ, Data: m}}
		},
		Command: func(Dispatch) (*exec.Cmd, error) {
			return exec.Command("sh", "-c", `printf '%s\n' \
'{"type":"tool_call","id":"c1","name":"bash"}' \
'{"type":"tool_progress","id":"c1","text":"step 1"}' \
'{"type":"tool_progress","id":"c1","text":"step 2"}' \
'{"type":"tool_result","id":"c1"}'`), nil
		},
	}
	a := teamAgent(t, "durable-w1")
	// The live side: OnEvent is how a live view hears a worker's events,
	// and it must still hear every progress event that the log drops.
	var mu sync.Mutex
	var progress int
	a.SetOnEvent(func(ev swarm.Event) {
		if ev.Type == "tool_progress" {
			mu.Lock()
			progress++
			mu.Unlock()
		}
	})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := NewRunner(a, backend, loadedRepo(t), nil).Run(ctx, nopSink{}); err != nil {
		t.Fatalf("run: %v", err)
	}

	b, err := os.ReadFile(a.EventLogPath)
	if err != nil {
		t.Fatal(err)
	}
	// Control: the log holds the call and its result, so the worker's
	// events did reach it.
	for _, want := range []string{`"type":"tool_call"`, `"type":"tool_result"`} {
		if !bytes.Contains(b, []byte(want)) {
			t.Fatalf("the log lacks %s, so the worker's events never reached it:\n%s", want, b)
		}
	}
	if bytes.Contains(b, []byte(`"type":"tool_progress"`)) {
		t.Errorf("the log holds a tool_progress line:\n%s", b)
	}
	mu.Lock()
	defer mu.Unlock()
	if progress != 2 {
		t.Errorf("OnEvent heard %d tool_progress events; want both", progress)
	}
}
