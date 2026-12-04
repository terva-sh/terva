package workspace

import (
	"context"
	"encoding/json"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"terva.sh/terva/packages/agent/build"
	"terva.sh/terva/packages/agent/internal/coretest"
	"terva.sh/terva/packages/agent/permissions"
	"terva.sh/terva/packages/core"
	"terva.sh/terva/packages/core/permission"
	"terva.sh/terva/packages/provider"
)

// recordingBash stands in for the session's bash tool and counts its runs.
type recordingBash struct{ runs atomic.Int32 }

func (b *recordingBash) Name() string            { return "bash" }
func (b *recordingBash) Description() string     { return "run a command" }
func (b *recordingBash) Schema() json.RawMessage { return json.RawMessage(`{"type":"object"}`) }
func (b *recordingBash) Execute(context.Context, json.RawMessage, func(string)) (core.ToolResult, error) {
	b.runs.Add(1)
	return core.ToolResult{
		Content: []provider.Content{provider.TextBlock{Text: "$ go test\n\nok\n[exit 0]  Took 1s"}},
		Details: map[string]any{"exit_code": 0, "timed_out": false},
	}, nil
}

// askCounter is the person at the approval prompt. It counts the asks and
// refuses each one.
type askCounter struct{ asks atomic.Int32 }

func (a *askCounter) Confirm(context.Context, string, string) permission.ConfirmDecision {
	a.asks.Add(1)
	return permission.ConfirmDecision{Allow: false, Reason: "the person said no"}
}

// A goal's check gets the approval decision the model's own bash call gets
// in the session's mode, through the session's own gate. The person typed
// the command, but the model can edit what it runs.
func TestTheCheckGetsTheSameApprovalAsTheModelsBash(t *testing.T) {
	cases := []struct {
		mode   permission.ApprovalMode
		asked  bool // the person sees an approval prompt
		ran    bool
		paused bool
	}{
		{permission.ApprovalWorkspace, false, true, false},
		{permission.ApprovalYolo, false, true, false},
		{permission.ApprovalAutoEdit, true, false, true},
		{permission.ApprovalAsk, true, false, true},
		{permission.ApprovalPlan, false, false, true}, // plan refuses bash outright
	}
	for _, c := range cases {
		t.Run(string(c.mode), func(t *testing.T) {
			bash := &recordingBash{}
			asker := &askCounter{}
			gate := build.BuildToolGate(nil, permission.NewPolicyGate(permissions.NewPolicy(c.mode, nil), asker), nil)
			s := newTurnTestSession(t, &goalClient{})
			s.agent = coretest.NewAgentWithGate(&goalClient{}, "fake-model", "", core.Registry{"bash": bash}, gate)

			res := s.runGoalCheck(context.Background(), "go test ./...", time.Minute)
			if got := asker.asks.Load() > 0; got != c.asked {
				t.Errorf("asked the person = %v, want %v", got, c.asked)
			}
			if got := bash.runs.Load() > 0; got != c.ran {
				t.Errorf("ran the command = %v, want %v", got, c.ran)
			}
			if got := res.Denied; got != c.paused {
				t.Errorf("denied = %v, want %v (a denial pauses the goal)", got, c.paused)
			}
			if c.ran && (!res.Ran || !res.Pass || res.Output != "ok") {
				t.Errorf("result %+v, want a pass with the framed output stripped to ok", res)
			}
		})
	}
}

// parkedAsker never answers: it holds the approval until its context ends,
// as a person who walked away does.
type parkedAsker struct{ parked atomic.Int32 }

func (a *parkedAsker) Confirm(ctx context.Context, _ string, _ string) permission.ConfirmDecision {
	a.parked.Add(1)
	<-ctx.Done()
	return permission.ConfirmDecision{Allow: false, Reason: "cancelled"}
}

// The wall clock ends a goal whose check waits on an approval prompt that
// nobody answers. The clock keeps running through approval waits.
func TestTheWallClockEndsAGoalParkedOnAnApproval(t *testing.T) {
	bash := &recordingBash{}
	asker := &parkedAsker{}
	gate := build.BuildToolGate(nil, permission.NewPolicyGate(permissions.NewPolicy(permission.ApprovalAsk, nil), asker), nil)
	s := newGoalSession(t, &goalClient{}, nil)
	s.agent = coretest.NewAgentWithGate(&goalClient{}, "fake-model", "", core.Registry{"bash": bash}, gate)

	// ⚠️ The clock must outlast the start's tree walks and the check's way
	// to the prompt under a loaded test run. At 200ms it sometimes ran out
	// first, and the approval never parked.
	if err := s.startGoal(goalSpec{Objective: "x", Check: "go test", MaxTime: 1500 * time.Millisecond}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the check to park on the approval", func() bool { return asker.parked.Load() > 0 || ended(s.goalSnapshot()) })
	g := waitGoal(t, s, "the goal to end", ended)
	if g.Outcome != "out-of-time" || asker.parked.Load() == 0 || bash.runs.Load() != 0 {
		t.Fatalf("outcome %q, parked %d, ran %d: want out-of-time after a parked approval, and no run",
			g.Outcome, asker.parked.Load(), bash.runs.Load())
	}
}

// timedOutBash reports a run that bash stopped at its timeout.
type timedOutBash struct{ recordingBash }

func (b *timedOutBash) Execute(context.Context, json.RawMessage, func(string)) (core.ToolResult, error) {
	return core.ToolResult{
		Content: []provider.Content{provider.TextBlock{Text: "$ go test\n\nrunning TestSlow\n[exit -1] (timed out after 10m)  Took 10m"}},
		Details: map[string]any{"exit_code": -1, "timed_out": true},
	}, nil
}

// A timed-out check names the timeout and its bound in the output the nudge
// quotes, though the bash trailer that said so is stripped.
func TestATimedOutCheckNamesItsBound(t *testing.T) {
	s := newTurnTestSession(t, &goalClient{})
	s.agent = coretest.NewAgent(&goalClient{}, "fake-model", "", core.Registry{"bash": &timedOutBash{}})
	res := s.runGoalCheck(context.Background(), "go test ./...", 10*time.Minute)
	if !res.Ran || res.Pass || !res.TimedOut {
		t.Fatalf("result %+v, want a run that timed out and did not pass", res)
	}
	if !strings.HasPrefix(res.Output, "check timed out after 10m\n") || !strings.Contains(res.Output, "running TestSlow") {
		t.Fatalf("output %q, want the timeout and its bound, then what the command printed", res.Output)
	}
}

func TestFmtCheckTimeout(t *testing.T) {
	for d, want := range map[time.Duration]string{
		10 * time.Minute: "10m", 90 * time.Second: "1m30s", 45 * time.Second: "45s",
		time.Hour: "1h", 90 * time.Minute: "1h30m",
	} {
		if got := fmtCheckTimeout(d); got != want {
			t.Errorf("fmtCheckTimeout(%v) = %q, want %q", d, got, want)
		}
	}
}
