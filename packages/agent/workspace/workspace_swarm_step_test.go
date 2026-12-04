package workspace

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"terva.sh/terva/packages/agent/swarm"
	"terva.sh/terva/packages/agent/tools"
	"terva.sh/terva/packages/core"
	"terva.sh/terva/packages/session"
	"terva.sh/terva/packages/testsupport"
)

// stepOutcome is what a fake sub-agent's turn does on one model.
type stepOutcome struct {
	err, class, result string
}

// stepRig is a session with a swarm of fake daemon children. Each child runs
// its task, then reads user turns from its inbox, as a native child does. A
// turn's outcome depends on the model the child runs on.
type stepRig struct {
	s      *wsSession
	f      *swarm.Swarm
	mu     sync.Mutex
	starts []string // the model of each runner start
	turns  []string // the text of each user turn the children received
	// tracked holds a new child's first turn until spawn has tracked it, or
	// the turn can end before the watch hears it.
	tracked chan struct{}
}

func (r *stepRig) startCount() int { return len(r.startList()) }

func (r *stepRig) startList() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.starts...)
}

func (r *stepRig) turnList() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.turns...)
}

// stepLadder is an anthropic ladder under an opus host, which matches the
// strong rung.
var stepLadder = tools.SwarmTierMap{"anthropic": {
	tools.TierCheap: {Model: "claude-haiku-5-5", Reasoning: "minimum"},
	"weak":          {Model: "claude-haiku-5-5"},
	"medium":        {Model: "claude-sonnet-5-5"},
	"strong":        {Model: "claude-opus-5-5"},
}}

// newStepRig builds the rig. userCfg is the user config.json, and projectCfg
// the project's, when not empty.
func newStepRig(t *testing.T, outcomes map[string]stepOutcome, userCfg, projectCfg string, tiers tools.SwarmTierMap, check func(string, string) error) *stepRig {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the fake children read a unix socket inbox")
	}
	home := testsupport.TempDir(t)
	t.Setenv("TERVA_HOME", home)
	if userCfg != "" {
		if err := os.WriteFile(filepath.Join(home, "config.json"), []byte(userCfg), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	cwd := testsupport.TempDir(t)
	if projectCfg != "" {
		if err := os.MkdirAll(filepath.Join(cwd, ".terva"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(cwd, ".terva", "config.json"), []byte(projectCfg), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	sess, err := session.NewSession(cwd, cwd, "anthropic", "claude-opus-5-5", "test")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { sess.Close() })

	r := &stepRig{}
	r.f = swarm.New(swarm.Config{
		Root:      testsupport.TempDir(t),
		RepoRoot:  cwd,
		StopGrace: 50 * time.Millisecond,
		NewRunner: func(a *swarm.Agent) swarm.Runner {
			return swarm.RunnerFunc(func(ctx context.Context, sink swarm.Sink) error {
				l, err := swarm.Listen(a.InboxPath)
				if err != nil {
					return err
				}
				defer l.Close()
				r.mu.Lock()
				r.starts = append(r.starts, a.Model)
				r.mu.Unlock()
				step := 0
				turn := func() {
					step++
					o := outcomes[a.Model]
					if o.result != "" {
						sink.Result(o.result)
					}
					data := map[string]any{"step": float64(step), "error": o.err}
					switch o.class {
					case "":
					case swarm.TurnInterrupted:
						data["interrupted"] = true
					default:
						data["error_class"] = o.class
					}
					swarm.IngestEvent(swarm.NewEvent("task_end", data), nil, sink, a)
				}
				if !a.Resuming {
					r.mu.Lock()
					gate := r.tracked
					r.mu.Unlock()
					select {
					case <-gate:
					case <-ctx.Done():
						return ctx.Err()
					}
					turn()
				}
				for {
					select {
					case <-ctx.Done():
						return ctx.Err()
					case line, ok := <-l.Lines():
						if !ok {
							return nil
						}
						if kind, text := swarm.ParseInboxLine(line); kind == "user" {
							r.mu.Lock()
							r.turns = append(r.turns, text)
							r.mu.Unlock()
							turn()
						}
					}
				}
			})
		},
	})
	t.Cleanup(r.f.StopAll)

	cl := &gatedTurnClient{started: make(chan struct{}, 1), release: make(chan struct{})}
	t.Cleanup(func() { close(cl.release) })
	r.s = recordSession(t, sess, cl, "first", r.f)
	r.s.cwd = cwd
	r.s.trusted.Store(true)
	r.s.setSwarmStepRoute(tools.StepUpRoute{HostProvider: "anthropic", HostModel: "claude-opus-5-5", Tiers: tiers, CheckRoute: check})
	if err := r.s.prompt("start the work", nil, core.UserMessageExtras{}); err != nil {
		t.Fatal(err)
	}
	<-cl.started
	return r
}

// spawn starts one tracked sub-agent on a route, as swarm_spawn would.
func (r *stepRig) spawn(t *testing.T, req swarm.SpawnRequest) *swarm.Agent {
	t.Helper()
	gate := make(chan struct{})
	r.mu.Lock()
	r.tracked = gate
	r.mu.Unlock()
	a, err := r.f.SpawnReq(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	r.s.trackSwarmAgent(a, req.Task)
	close(gate)
	return a
}

const stepOn = `{"swarm_step_up": true}`

var weakReq = swarm.SpawnRequest{Task: "read the parser", Provider: "anthropic", Model: "claude-haiku-5-5", Tier: "weak"}

// A weak sub-agent whose turn fails resumes on the medium model, with its
// session and its worktree, and receives a turn that names the error. When
// that turn fails too, the sub-agent stays failed. The model changes once.
func TestAFailedSubAgentStepsOnceAndThenStaysFailed(t *testing.T) {
	r := newStepRig(t, map[string]stepOutcome{
		"claude-haiku-5-5":  {err: "anthropic: http 400: the tool input did not parse"},
		"claude-sonnet-5-5": {err: "anthropic: http 400: the tool input did not parse again"},
	}, stepOn, "", stepLadder, nil)
	a := r.spawn(t, weakReq)
	recap := waitQueuedRecap(t, r.s)[0]

	if got := r.startList(); len(got) != 2 || got[0] != "claude-haiku-5-5" || got[1] != "claude-sonnet-5-5" {
		t.Fatalf("runner starts = %v, want haiku and then sonnet, one model change", got)
	}
	b := r.f.Get(a.ID)
	if b.Model != "claude-sonnet-5-5" || b.Tier != "medium" || b.SessionPath != a.SessionPath || b.Dir != a.Dir {
		t.Errorf("the resumed agent runs %s (rung %q) in %s on %s; want sonnet on the medium rung, the same session and directory", b.Model, b.Tier, b.Dir, b.SessionPath)
	}
	if turns := r.turnList(); len(turns) != 1 || !strings.Contains(turns[0], "the tool input did not parse") {
		t.Errorf("turns = %q, want one that names the error", turns)
	}
	for _, want := range []string{
		"status: failed",
		"step-up: moved from anthropic claude-haiku-5-5 to anthropic claude-sonnet-5-5, because the turn failed",
		"did not parse again",
	} {
		if !strings.Contains(recap, want) {
			t.Errorf("the recap does not hold %q:\n%s", want, recap)
		}
	}
}

// With the key off, a sub-agent that fails stays failed, as before.
func TestNoStepWhileTheKeyIsOff(t *testing.T) {
	r := newStepRig(t, map[string]stepOutcome{"claude-haiku-5-5": {err: "boom"}}, "", "", stepLadder, nil)
	r.spawn(t, weakReq)
	recap := waitQueuedRecap(t, r.s)[0]
	if n := r.startCount(); n != 1 {
		t.Errorf("runner starts = %d, want 1", n)
	}
	if !strings.Contains(recap, "status: failed") || strings.Contains(recap, "step-up") {
		t.Errorf("recap:\n%s", recap)
	}
}

// A project file that sets the key causes no step, even in a trusted project.
// The same key in the user file steps the same sub-agent.
func TestAProjectFileCannotTurnOnTheStep(t *testing.T) {
	outcomes := map[string]stepOutcome{"claude-haiku-5-5": {err: "boom"}, "claude-sonnet-5-5": {result: "done"}}
	r := newStepRig(t, outcomes, `{}`, stepOn, stepLadder, nil)
	a := r.spawn(t, weakReq)
	waitQueuedRecap(t, r.s)
	if got := r.f.Get(a.ID).Model; got != "claude-haiku-5-5" || r.startCount() != 1 {
		t.Errorf("model %s after %d starts; a project file turned on the step", got, r.startCount())
	}

	// Positive control: the user file.
	r = newStepRig(t, outcomes, stepOn, "", stepLadder, nil)
	a = r.spawn(t, weakReq)
	waitQueuedRecap(t, r.s)
	if got := r.f.Get(a.ID).Model; got != "claude-sonnet-5-5" {
		t.Errorf("model %s; the user file did not turn on the step", got)
	}
}

// A report that does not match its schema steps the sub-agent, and the turn
// names the schema error. A second report that misses the schema ends the
// task, and the recap reports the schema error.
func TestAReportThatMissesItsSchemaStepsOnce(t *testing.T) {
	schema := json.RawMessage(`{"type":"object","required":["verdict"],"properties":{"verdict":{"type":"string"}}}`)
	r := newStepRig(t, map[string]stepOutcome{
		"claude-haiku-5-5":  {result: "I looked, and it seems fine."},
		"claude-sonnet-5-5": {result: "Still no document here."},
	}, stepOn, "", stepLadder, nil)
	req := weakReq
	req.Schema = schema
	r.spawn(t, req)
	recap := waitQueuedRecap(t, r.s)[0]
	if got := r.startList(); len(got) != 2 || got[1] != "claude-sonnet-5-5" {
		t.Fatalf("runner starts = %v, want one step to sonnet", got)
	}
	if turns := r.turnList(); len(turns) != 1 || !strings.Contains(turns[0], "did not match its schema") {
		t.Errorf("turns = %q, want one that names the schema error", turns)
	}
	for _, want := range []string{"because the report did not match its schema", "the contract is not met"} {
		if !strings.Contains(recap, want) {
			t.Errorf("the recap does not hold %q:\n%s", want, recap)
		}
	}
}

// A rate limit, a usage limit, a credential failure and a stop end the task
// with no restart.
func TestTheExcludedFailuresDoNotRestart(t *testing.T) {
	for _, class := range []string{core.TurnErrorRateLimit, core.TurnErrorUsageLimit, core.TurnErrorCredential, swarm.TurnInterrupted} {
		t.Run(class, func(t *testing.T) {
			r := newStepRig(t, map[string]stepOutcome{"claude-haiku-5-5": {err: "x", class: class}}, stepOn, "", stepLadder, nil)
			a := r.spawn(t, weakReq)
			waitQueuedRecap(t, r.s)
			if r.startCount() != 1 || r.f.Get(a.ID).Model != "claude-haiku-5-5" || r.f.Get(a.ID).Step() != nil {
				t.Errorf("starts %d, model %s, mark %+v; want no restart", r.startCount(), r.f.Get(a.ID).Model, r.f.Get(a.ID).Step())
			}
		})
	}
}

// A next rung on a provider with no credential refuses the step. The
// sub-agent does not restart, keeps its model, and carries the mark, so the
// next turn end does not try again. The recap names the rung and the reason.
func TestAStepToARungWithNoCredentialIsRefused(t *testing.T) {
	tiers := tools.SwarmTierMap{"anthropic": {
		"weak":   {Model: "claude-haiku-5-5"},
		"medium": {Provider: "nocred", Model: "nocred-model"},
		"strong": {Model: "claude-opus-5-5"},
	}}
	noCred := func(p, _ string) error { return errors.New(`no credential for provider "` + p + `"`) }
	r := newStepRig(t, map[string]stepOutcome{"claude-haiku-5-5": {err: "boom"}}, stepOn, "", tiers, noCred)
	a := r.spawn(t, weakReq)
	recap := waitQueuedRecap(t, r.s)[0]
	if r.startCount() != 1 || r.f.Get(a.ID) != a || a.Model != "claude-haiku-5-5" {
		t.Fatalf("starts %d; the sub-agent restarted", r.startCount())
	}
	mark := a.Step()
	if mark == nil || !strings.Contains(mark.Refused, "nocred") {
		t.Fatalf("mark = %+v, want a refusal that names nocred", mark)
	}
	if plan, ok := tools.PlanStepUp(a.Snapshot(), "boom", tools.StepUpRoute{HostProvider: "anthropic", HostModel: "claude-opus-5-5", Tiers: tiers, CheckRoute: noCred}); ok {
		t.Errorf("the next turn end would try again: %+v", plan)
	}
	for _, want := range []string{"step-up: refused", "swarm_tiers.anthropic.medium", `no credential for provider "nocred"`} {
		if !strings.Contains(recap, want) {
			t.Errorf("the recap does not hold %q:\n%s", want, recap)
		}
	}
}

// A next rung on another provider resumes the sub-agent on that provider and
// that model.
func TestAStepToARungOnAnotherProviderRunsThere(t *testing.T) {
	tiers := tools.SwarmTierMap{"anthropic": {
		"weak":   {Model: "claude-haiku-5-5"},
		"medium": {Provider: "deepseek", Model: "deepseek-v4-pro"},
		"strong": {Model: "claude-opus-5-5"},
	}}
	r := newStepRig(t, map[string]stepOutcome{"claude-haiku-5-5": {err: "boom"}, "deepseek-v4-pro": {result: "done"}}, stepOn, "", tiers, func(string, string) error { return nil })
	a := r.spawn(t, weakReq)
	waitQueuedRecap(t, r.s)
	b := r.f.Get(a.ID)
	if b.Provider != "deepseek" || b.Model != "deepseek-v4-pro" {
		t.Errorf("the resumed agent runs %s/%s, want deepseek/deepseek-v4-pro", b.Provider, b.Model)
	}
}
