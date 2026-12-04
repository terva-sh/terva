package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"testing"
)

// One call with targets starts one sub-agent for each target. Each task is
// the template with its own target in place of {target}, and every child
// takes the call's tier, route and rung.
func TestTargetsStartOneSubAgentForEachTarget(t *testing.T) {
	tool, sw := providerTierTool(t, checkNoCred)
	res, err := tool.Execute(context.Background(), json.RawMessage(`{"task":"list the listeners in {target}","tier":"weak","targets":["cmd"," packages ","internal"]}`), nil)
	if err != nil || res.IsError {
		t.Fatalf("Execute: err=%v result=%s", err, resultText(res))
	}
	if !strings.Contains(resultText(res), "started 3 sub-agents") {
		t.Errorf("result does not report three starts:\n%s", resultText(res))
	}
	agents := sw.List()
	if len(agents) != 3 {
		t.Fatalf("%d agents, want 3", len(agents))
	}
	var tasks []string
	for _, a := range agents {
		tasks = append(tasks, a.Task)
		if a.Provider != "deepseek" || a.Model != "deepseek-v4-flash" || a.Tier != "weak" {
			t.Errorf("agent %s runs %s/%s on rung %q, want deepseek/deepseek-v4-flash on weak", a.ID, a.Provider, a.Model, a.Tier)
		}
	}
	sort.Strings(tasks)
	want := []string{"list the listeners in cmd", "list the listeners in internal", "list the listeners in packages"}
	if strings.Join(tasks, "|") != strings.Join(want, "|") {
		t.Errorf("tasks = %q, want %q", tasks, want)
	}
}

// A call that cannot run as a whole is refused before any spawn.
func TestABadTargetsCallStartsNothing(t *testing.T) {
	nine := make([]string, 9)
	for i := range nine {
		nine[i] = fmt.Sprintf("t%d", i)
	}
	nineJSON, _ := json.Marshal(nine)
	for _, c := range []struct{ name, args, want string }{
		{"no placeholder", `{"task":"survey the tree","targets":["a","b"]}`, "{target}"},
		{"too many", `{"task":"survey {target}","targets":` + string(nineJSON) + `}`, "at most 8"},
		{"empty target", `{"task":"survey {target}","targets":["a","  "]}`, "empty"},
		{"repeated target", `{"task":"survey {target}","targets":["a"," a"]}`, "twice"},
		{"with a ticket", `{"task":"survey {target}","targets":["a","b"],"ticket":"TKT-1"}`, "ticket"},
	} {
		t.Run(c.name, func(t *testing.T) {
			tool, sw := providerTierTool(t, checkNoCred)
			res, err := tool.Execute(context.Background(), json.RawMessage(c.args), nil)
			if err != nil || !res.IsError || !strings.Contains(resultText(res), c.want) {
				t.Fatalf("err=%v isError=%v result=%q, want a refusal that names %q", err, res.IsError, resultText(res), c.want)
			}
			if n := len(sw.List()); n != 0 {
				t.Errorf("a refused call started %d sub-agents", n)
			}
		})
	}
}

// A spawn that fails part-way stops the fan-out. The started sub-agent keeps
// running, and the result names the targets with no sub-agent.
func TestAFailurePartWayStopsTheFanOut(t *testing.T) {
	calls := 0
	check := func(string, string) error {
		calls++
		if calls > 1 {
			return errors.New("the route went away")
		}
		return nil
	}
	tool, sw := providerTierTool(t, check)
	res, err := tool.Execute(context.Background(), json.RawMessage(`{"task":"survey {target}","tier":"weak","targets":["a","b","c"]}`), nil)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	text := resultText(res)
	if res.IsError || !strings.Contains(text, "started 1 of 3") || !strings.Contains(text, "b, c") || !strings.Contains(text, "the route went away") {
		t.Errorf("result should report one start, name b and c, and give the reason:\n%s", text)
	}
	if n := len(sw.List()); n != 1 {
		t.Errorf("%d agents, want 1", n)
	}
}

// When no target starts, the call is an error.
func TestAFanOutThatStartsNothingIsAnError(t *testing.T) {
	tool, sw := providerTierTool(t, checkNoCred)
	res, _ := tool.Execute(context.Background(), json.RawMessage(`{"task":"survey {target}","tier":"medium","targets":["a","b"]}`), nil)
	if !res.IsError || !strings.Contains(resultText(res), "no sub-agent started") {
		t.Errorf("result = %q (error %v), want an error that says nothing started", resultText(res), res.IsError)
	}
	if n := len(sw.List()); n != 0 {
		t.Errorf("%d agents, want 0", n)
	}
}

// In an untrusted workspace the person answers the gate once for the call,
// and not once for each target.
func TestAnUntrustedFanOutAsksOnce(t *testing.T) {
	tool, sw := newSpawnToolForTrust(t, false)
	asked := 0
	tool.ConfirmUntrusted = func(context.Context, string) (bool, string) { asked++; return true, "" }
	res, err := tool.Execute(context.Background(), json.RawMessage(`{"task":"survey {target}","targets":["a","b","c"]}`), nil)
	if err != nil || res.IsError {
		t.Fatalf("Execute: err=%v result=%s", err, resultText(res))
	}
	if asked != 1 || len(sw.List()) != 3 {
		t.Errorf("asked %d times for %d agents, want once for 3", asked, len(sw.List()))
	}
}

// An empty targets list beside a template is refused, because the one
// sub-agent it would start would get the literal {target}.
func TestEmptyTargetsWithATemplateIsRefused(t *testing.T) {
	tool, sw := providerTierTool(t, checkNoCred)
	res, err := tool.Execute(context.Background(), json.RawMessage(`{"task":"survey {target}","targets":[]}`), nil)
	if err != nil || !res.IsError || !strings.Contains(resultText(res), "targets is empty") {
		t.Fatalf("err=%v result=%q, want a refusal of the empty list", err, resultText(res))
	}
	if n := len(sw.List()); n != 0 {
		t.Errorf("an empty list with a template started %d sub-agents", n)
	}
}

// An empty targets list beside a plain task is a single spawn, as before.
// Some models send [] for an optional array, and that call is harmless.
func TestEmptyTargetsIsASingleSpawn(t *testing.T) {
	tool, sw := providerTierTool(t, checkNoCred)
	res, err := tool.Execute(context.Background(), json.RawMessage(`{"task":"read the parser","targets":[]}`), nil)
	if err != nil || res.IsError || len(sw.List()) != 1 || !strings.HasPrefix(resultText(res), "spawned sub-agent") {
		t.Fatalf("err=%v result=%q agents=%d, want one plain spawn", err, resultText(res), len(sw.List()))
	}
}
