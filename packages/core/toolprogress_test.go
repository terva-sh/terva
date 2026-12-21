package core

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"testing"
	"time"

	"terva.sh/terva/packages/provider"
)

// TKT-01M8T2NGCR: one bash call in a sub-agent sent 494,719 tool_progress
// events in about 50 seconds. The agent now passes on at most one text per
// progressInterval for each call, and the last event before the result holds
// the latest text.

// fakeTimer is a timer that the test fires by hand.
type fakeTimer struct {
	f       func()
	stopped bool
}

func (t *fakeTimer) Stop() bool { t.stopped = true; return true }

// fakeProgress is a coalescer on a clock the test moves, with the texts it
// sent and the timers it asked for.
type fakeProgress struct {
	c      *progressCoalescer
	clock  time.Time
	sent   []string
	timers []*fakeTimer
}

func newFakeProgress() *fakeProgress {
	f := &fakeProgress{clock: time.Unix(1_000_000, 0)}
	f.c = newProgressCoalescer(func(s string) { f.sent = append(f.sent, s) })
	f.c.now = func() time.Time { return f.clock }
	f.c.after = func(_ time.Duration, fn func()) stopper {
		t := &fakeTimer{f: fn}
		f.timers = append(f.timers, t)
		return t
	}
	return f
}

func (f *fakeProgress) advance(d time.Duration) { f.clock = f.clock.Add(d) }

// fireLast runs the newest timer, the way time.AfterFunc would.
func (f *fakeProgress) fireLast(t *testing.T) {
	t.Helper()
	if len(f.timers) == 0 {
		t.Fatal("the coalescer asked for no timer, so a waiting text has no way out")
	}
	f.timers[len(f.timers)-1].f()
}

func TestProgressSendsTheFirstTextAtOnce(t *testing.T) {
	f := newFakeProgress()
	f.c.progress("one")
	if fmt.Sprint(f.sent) != "[one]" {
		t.Fatalf("sent %q; want the first text at once", f.sent)
	}
}

func TestProgressHoldsABurstAndSendsTheLatestWhenTheIntervalEnds(t *testing.T) {
	f := newFakeProgress()
	f.c.progress("a")
	for i := range 1000 {
		f.advance(time.Microsecond)
		f.c.progress(fmt.Sprint("b", i))
	}
	if len(f.sent) != 1 {
		t.Fatalf("a burst inside one interval sent %d texts; want only the first", len(f.sent))
	}
	if len(f.timers) != 1 {
		t.Fatalf("the burst asked for %d timers; want one", len(f.timers))
	}
	f.advance(progressInterval)
	f.fireLast(t)
	if fmt.Sprint(f.sent) != "[a b999]" {
		t.Fatalf("sent %q; want the first text and then the latest one", f.sent)
	}
}

func TestProgressPassesTextsThatArriveAnIntervalApart(t *testing.T) {
	f := newFakeProgress()
	for i := range 5 {
		f.c.progress(fmt.Sprint(i))
		f.advance(progressInterval)
	}
	if fmt.Sprint(f.sent) != "[0 1 2 3 4]" {
		t.Fatalf("sent %q; want every text, because none came inside the interval", f.sent)
	}
}

func TestProgressCloseSendsTheWaitingTextAndThenNothing(t *testing.T) {
	f := newFakeProgress()
	f.c.progress("a")
	f.advance(time.Millisecond)
	f.c.progress("latest")
	f.c.close()
	if fmt.Sprint(f.sent) != "[a latest]" {
		t.Fatalf("sent %q; want close to send the waiting text", f.sent)
	}
	if !f.timers[0].stopped {
		t.Error("close left the trailing timer running")
	}

	// A late timer and a late write from a goroutine the tool left behind
	// both come after the result, so neither sends.
	f.fireLast(t)
	f.advance(time.Hour)
	f.c.progress("after the result")
	f.c.close()
	if fmt.Sprint(f.sent) != "[a latest]" {
		t.Fatalf("sent %q after close; want nothing more", f.sent)
	}
}

func TestProgressCloseWithNothingWaitingSendsNothing(t *testing.T) {
	f := newFakeProgress()
	f.c.progress("a")
	f.c.close()
	if fmt.Sprint(f.sent) != "[a]" {
		t.Fatalf("sent %q; close sent a text twice", f.sent)
	}
}

// A timer from an earlier wait must not send a text that a later send already
// took. The second wait has its own timer.
func TestProgressAStaleTimerSendsNothing(t *testing.T) {
	f := newFakeProgress()
	f.c.progress("a")
	f.c.progress("b") // waits, timer 1
	f.advance(progressInterval)
	f.c.progress("c") // the interval passed, so c goes out at once and takes b's place
	f.c.progress("d") // waits, timer 2
	f.timers[0].f()
	if fmt.Sprint(f.sent) != "[a c]" {
		t.Fatalf("sent %q; the stale timer sent a text", f.sent)
	}
	f.advance(progressInterval)
	f.fireLast(t)
	if fmt.Sprint(f.sent) != "[a c d]" {
		t.Fatalf("sent %q; want the second timer to send d", f.sent)
	}
}

// floodTool writes n progress texts as fast as it can, and leaves one goroutine
// behind that writes after Execute returned.
type floodTool struct {
	n    int
	late chan struct{}
	done chan struct{}
}

func (t *floodTool) Name() string            { return "flood" }
func (t *floodTool) Description() string     { return "floods progress" }
func (t *floodTool) Schema() json.RawMessage { return json.RawMessage(`{"type":"object"}`) }
func (t *floodTool) Execute(_ context.Context, _ json.RawMessage, progress func(string)) (ToolResult, error) {
	for i := range t.n {
		progress(fmt.Sprint("line ", i))
	}
	go func() {
		<-t.late
		progress("written after the result")
		close(t.done)
	}()
	return ToolResult{Content: []provider.Content{provider.TextBlock{Text: "ok"}}}, nil
}

func TestRunOneToolCoalescesAProgressFlood(t *testing.T) {
	tool := &floodTool{n: 200_000, late: make(chan struct{}), done: make(chan struct{})}
	var mu sync.Mutex
	var texts []string
	sink := func(ev AgentEvent) {
		if p, ok := ev.(EvToolProgress); ok {
			mu.Lock()
			texts = append(texts, p.Text)
			mu.Unlock()
		}
	}
	ag := &Agent{gate: AllowAll}
	call := provider.ToolCallBlock{ID: "c1", Name: "flood", Arguments: json.RawMessage(`{}`)}

	start := time.Now()
	ag.runOneTool(context.Background(), call, Registry{"flood": tool}, sink)
	took := time.Since(start)

	mu.Lock()
	got := append([]string(nil), texts...)
	mu.Unlock()
	// One text at once, one per interval after it, and the one close sends.
	limit := 2 + int(took/progressInterval)
	if len(got) > limit {
		t.Errorf("%d writes in %v sent %d tool_progress events; want at most %d", tool.n, took, len(got), limit)
	}
	if want := fmt.Sprint("line ", tool.n-1); len(got) == 0 || got[len(got)-1] != want {
		t.Fatalf("the last tool_progress before the result is %q; want the latest text %q", last(got), want)
	}

	close(tool.late)
	<-tool.done
	mu.Lock()
	defer mu.Unlock()
	if len(texts) != len(got) {
		t.Errorf("a write after the result sent %q", texts[len(got):])
	}
}

func last(s []string) string {
	if len(s) == 0 {
		return ""
	}
	return s[len(s)-1]
}
