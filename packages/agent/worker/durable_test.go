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
'{"type":"reasoning_delta","delta":"think"}' \
'{"type":"text_delta","delta":"hi"}' \
'{"type":"tool_use_args","id":"c2","delta":"{}"}' \
'{"type":"tool_result","id":"c1"}'`), nil
		},
	}
	a := teamAgent(t, "durable-w1")
	// The live side: OnEvent is how a live view hears a worker's events,
	// and it must still hear every progress event that the log drops.
	var mu sync.Mutex
	var progress int
	heard := map[string]int{}
	a.SetOnEvent(func(ev swarm.Event) {
		mu.Lock()
		defer mu.Unlock()
		heard[ev.Type]++
		if ev.Type == "tool_progress" {
			progress++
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
	for _, typ := range []string{"tool_progress", "reasoning_delta", "text_delta", "tool_use_args"} {
		if bytes.Contains(b, []byte(`"type":"`+typ+`"`)) {
			t.Errorf("the log holds a %s line:\n%s", typ, b)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if progress != 2 {
		t.Errorf("OnEvent heard %d tool_progress events; want both", progress)
	}
	for _, typ := range []string{"reasoning_delta", "text_delta", "tool_use_args"} {
		if heard[typ] != 1 {
			t.Errorf("OnEvent heard %d %s events; want 1", heard[typ], typ)
		}
	}
}
