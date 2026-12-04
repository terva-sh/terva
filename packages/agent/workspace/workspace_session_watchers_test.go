package workspace

// Session watchers (TKT-01M8JK186). Each test runs a real daemon workspace, a
// real timer service over a clock the test moves, and a script in place of
// the watcher's command.

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"terva.sh/terva/packages/agent/config"
	"terva.sh/terva/packages/agent/ctrlproto"
	"terva.sh/terva/packages/agent/tools"
	"terva.sh/terva/packages/core"
	"terva.sh/terva/packages/provider"
	"terva.sh/terva/packages/testsupport"
)

// watchProvider records each request, and answers ok. A request that holds
// a watcher's text and bashOn calls bash with bash first.
type watchProvider struct {
	mu     sync.Mutex
	bodies []string
	bashOn string
	bash   string
}

func (p *watchProvider) serve(rw http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	body := string(raw)
	p.mu.Lock()
	p.bodies = append(p.bodies, body)
	bashOn, bash := p.bashOn, p.bash
	p.mu.Unlock()
	rw.Header().Set("Content-Type", "text/event-stream")
	if bash != "" && askedSince(body, bashOn) {
		args, _ := json.Marshal(map[string]string{"command": bash})
		fmt.Fprintf(rw, "data: {\"choices\":[{\"index\":0,\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"call_w%d\",\"type\":\"function\",\"function\":{\"name\":\"bash\",\"arguments\":%s}}]},\"finish_reason\":null}]}\n\n", strings.Count(body, `"role":"tool"`), strconv.Quote(string(args)))
		fmt.Fprint(rw, "data: {\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"tool_calls\"}]}\n\n")
		fmt.Fprint(rw, "data: [DONE]\n\n")
		return
	}
	okProvider(rw, r)
}

func (p *watchProvider) requests() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.bodies...)
}

// watchersConfig writes the user configuration with the session_watchers
// key, or with no key when key is empty.
func watchersConfig(t *testing.T, key string) {
	t.Helper()
	text := `{}`
	if key != "" {
		text = `{"session_watchers": ` + key + `}`
	}
	if err := os.WriteFile(filepath.Join(os.Getenv("TERVA_HOME"), "config.json"), []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

type watchFixture struct {
	w     *Workspace
	s     *wsSession
	clock *stepClock
	cwd   string
	p     *watchProvider
	ws    *watchScript
}

// localNoon is noon on the local day of now. The watcher keys its daily caps
// on the local date, and sessionWatcherFired reads the real clock while the
// tests charge spend on the fake one. Both must fall on the same day. A fake
// clock that started at time.Now() crossed midnight after one 11-minute step
// when a run began after 23:49, and the day's spend reset (TKT-01M8X7AB65).
// Noon leaves room for dozens of steps, and Ends, set from the fake clock,
// stays ahead of the real one.
func localNoon(now time.Time) time.Time {
	y, m, d := now.In(time.Local).Date()
	return time.Date(y, m, d, 12, 0, 0, 0, time.Local)
}

// watchDaemon is a daemon with session watchers on, a script for the
// command, and one session that had one turn.
func watchDaemon(t *testing.T, outs ...string) *watchFixture {
	t.Helper()
	f := &watchFixture{ws: watching(t, outs...), p: &watchProvider{}}
	f.cwd = timersHome(t)
	watchersConfig(t, `{"per_session": 2, "turns_per_day": 2, "spend_usd_per_day": 1}`)
	f.clock = &stepClock{now: localNoon(time.Now())}
	f.w = openTimerDaemon2(t, f.cwd, f.clock, f.p.serve)
	f.s = f.session(t)
	return f
}

func openTimerDaemon2(t *testing.T, cwd string, clock *stepClock, prov http.HandlerFunc) *Workspace {
	t.Helper()
	w := openTalkootWorkspaceWith(t, cwd, prov)
	w.timers.clock = clock
	w.LoadTimers()
	if w.Timers() == nil {
		t.Fatalf("the daemon runs no timer service: %q", w.timers.problem)
	}
	return w
}

// session makes a session and gives it one turn, so its file is on disk.
func (f *watchFixture) session(t *testing.T) *wsSession {
	t.Helper()
	info, err := f.w.CreateSession(t.Context(), ctrlproto.CreateOpts{})
	if err != nil {
		t.Fatal(err)
	}
	s, err := f.w.resolve(info.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.w.Prompt(t.Context(), s.id, ctrlproto.PromptParams{Text: "Watch the CI run of the import."}); err != nil {
		t.Fatal(err)
	}
	waitTalkoot(t, "the person's turn", func() bool { return !s.busy() && len(f.p.requests()) >= 1 })
	return s
}

var ciPlan = tools.WatchPlan{Command: "just forge-runs 5 | grep -v 'in progress'", Schedule: "every 10m", Ends: 48 * time.Hour, TurnsPerDay: 2, SpendUSDPerDay: 1, Reason: "the CI run of the import ends"}

func (f *watchFixture) set(t *testing.T, p tools.WatchPlan) tools.WatcherInfo {
	t.Helper()
	if p.Dir == "" {
		p.Dir = f.s.cwd
	}
	info, err := f.w.setSessionWatcher(f.s, p, f.clock.Now())
	if err != nil {
		t.Fatal(err)
	}
	return info
}

// check moves the clock past the next check, and waits until the daemon took
// the result of check number n, counted from 1.
func (f *watchFixture) check(t *testing.T, n int) {
	t.Helper()
	f.clock.advance(11 * time.Minute)
	pollTimers(t, f.w.Timers())
	waitTalkoot(t, "the result of a check", func() bool {
		f.w.swatch.mu.Lock()
		defer f.w.swatch.mu.Unlock()
		return len(f.ws.checks()) >= n && len(f.w.swatch.running) == 0
	})
	waitTalkoot(t, "an idle session", func() bool { return !f.s.busy() })
}

func (f *watchFixture) record(t *testing.T, id string) sessionWatcher {
	t.Helper()
	r, err := f.w.loadSessionWatcher(f.s.id, id)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func (f *watchFixture) file(t *testing.T, id, name string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(f.w.sessionWatcherDir(f.s.id, id), name))
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// lastUser returns the session's last user message.
func lastUser(t *testing.T, s *wsSession) (text, source string) {
	t.Helper()
	msgs := s.agent.Messages()
	for i := len(msgs) - 1; i >= 0; i-- {
		if core.IsUserTurn(msgs[i]) {
			return watchMessageText(msgs[i]), msgs[i].Meta[core.MetaSource]
		}
	}
	t.Fatal("the session holds no user message")
	return "", ""
}

// 🚨 An unchanged output spends no model call. The command that runs is the
// command of the plan, in the session's directory, with the watcher's state
// directory as its one place to write.
func TestASessionWatcherThatSeesNoChangeStartsNoTurn(t *testing.T) {
	f := watchDaemon(t, "run 41: in progress\n")
	info := f.set(t, ciPlan)
	before := len(f.p.requests())
	for n := 1; n <= 3; n++ {
		f.check(t, n)
	}
	if got := len(f.p.requests()) - before; got != 0 {
		t.Fatalf("an output that did not change made %d model requests", got)
	}
	state := filepath.Join(f.w.sessionWatcherDir(f.s.id, info.ID), watcherStateDir)
	for _, c := range f.ws.checks() {
		if c.Command != ciPlan.Command || c.Dir != f.s.cwd || c.StateDir != state {
			t.Fatalf("the check must run the plan's command in the session's directory: %+v", c)
		}
	}
	if got := f.file(t, info.ID, watcherSeenFile); got != "run 41: in progress" {
		t.Fatalf("the first check keeps its output: %q", got)
	}
}

// 🚨 A changed output queues a text from the watcher's source into the idle
// session, a turn starts, and the text points at both outputs.
func TestASessionWatcherChangeStartsATurnThatPointsAtBothOutputs(t *testing.T) {
	f := watchDaemon(t, "run 41: in progress\n", "run 41: failed\n")
	info := f.set(t, ciPlan)
	f.check(t, 1)
	before := len(f.p.requests())
	f.check(t, 2)
	waitTalkoot(t, "the watcher's turn", func() bool { return len(f.p.requests()) > before && !f.s.busy() })
	text, source := lastUser(t, f.s)
	if source != watcherSourceChange {
		t.Fatalf("the change entered the session from source %q, want %q", source, watcherSourceChange)
	}
	changes := filepath.Join(f.w.sessionWatcherDir(f.s.id, info.ID), watcherChangesDir)
	oldPath, newPath := watcherChangePaths(changes, 1)
	for _, want := range []string{"[watcher " + info.ID + "]", oldPath, newPath, ciPlan.Reason} {
		if !strings.Contains(text, want) {
			t.Fatalf("the watcher's text does not name %q:\n%s", want, text)
		}
	}
	if raw, _ := os.ReadFile(oldPath); string(raw) != "run 41: in progress" {
		t.Fatalf("the old file holds %q", raw)
	}
	if raw, _ := os.ReadFile(newPath); string(raw) != "run 41: failed" {
		t.Fatalf("the new file holds %q", raw)
	}
	if got := f.file(t, info.ID, watcherSeenFile); got != "run 41: failed" {
		t.Fatalf("the seen output did not move on after the turn started: %q", got)
	}
	if r := f.record(t, info.ID); r.Turns != 1 {
		t.Fatalf("the watcher counts %d turns today, want 1", r.Turns)
	}
	// 🔑 The read tool marks the change files as outside data.
	if src, ok := f.w.outsideDataFile(newPath); !ok || src != watcherSource {
		t.Fatalf("the read tool does not mark a session watcher's file: %q %v", src, ok)
	}
}

// 🔑 A change goes only into an idle session. While a turn works, the change
// waits and leaves no files, and the next check finds it again.
func TestASessionWatcherChangeWaitsForAnIdleSession(t *testing.T) {
	f := watchDaemon(t, "a\n", "b\n")
	info := f.set(t, ciPlan)
	f.check(t, 1)
	f.s.mu.Lock()
	f.s.turnCancel = func(error) {}
	f.s.mu.Unlock()
	f.clock.advance(11 * time.Minute)
	pollTimers(t, f.w.Timers())
	waitTalkoot(t, "the second check", func() bool {
		f.w.swatch.mu.Lock()
		defer f.w.swatch.mu.Unlock()
		return len(f.ws.checks()) >= 2 && len(f.w.swatch.running) == 0
	})
	if got := f.file(t, info.ID, watcherSeenFile); got != "a" {
		t.Fatalf("a change that a busy session did not take moved the seen output: %q", got)
	}
	if entries, _ := os.ReadDir(filepath.Join(f.w.sessionWatcherDir(f.s.id, info.ID), watcherChangesDir)); len(entries) != 0 {
		t.Fatalf("a change that waits left %d files", len(entries))
	}
	f.s.mu.Lock()
	f.s.turnCancel = nil
	f.s.mu.Unlock()
	f.check(t, 3)
	if _, source := lastUser(t, f.s); source != watcherSourceChange {
		t.Fatalf("the next check of an idle session did not queue the change: source %q", source)
	}
}

// 🚨 A watcher's turns stop at its cap for the day. A change at the cap
// starts nothing, and the seen output stays for the next day.
func TestASessionWatcherStopsAtItsTurnsForTheDay(t *testing.T) {
	f := watchDaemon(t, "a\n", "b\n", "c\n")
	p := ciPlan
	p.TurnsPerDay = 1
	info := f.set(t, p)
	f.check(t, 1)
	f.check(t, 2)
	if r := f.record(t, info.ID); r.Turns != 1 {
		t.Fatalf("the first change counts %d turns, want 1", r.Turns)
	}
	before := len(f.p.requests())
	f.check(t, 3)
	if got := len(f.p.requests()) - before; got != 0 {
		t.Fatalf("a change past the cap made %d model requests", got)
	}
	if got := f.file(t, info.ID, watcherSeenFile); got != "b" {
		t.Fatalf("a change past the cap moved the seen output: %q", got)
	}
}

// 🚨 The spend cap: what a watcher's turns spent counts against its day, and
// a turn that passes it stops at its next step.
func TestASessionWatcherStopsAtItsSpendForTheDay(t *testing.T) {
	f := watchDaemon(t, "a\n")
	info := f.set(t, ciPlan)
	now := f.clock.Now()
	if over, _ := f.w.sessionWatcherOver(f.s.id, info.ID, 0.5, now); over {
		t.Fatal("half the spend reads as over")
	}
	f.w.chargeSessionWatcher(f.s.id, info.ID, 0.6, now)
	if over, _ := f.w.sessionWatcherOver(f.s.id, info.ID, 0.5, now); !over {
		t.Fatal("a turn that brings the day past the cap does not read as over")
	}
	if r := f.record(t, info.ID); r.capped() != "" {
		t.Fatalf("a day under the cap reads as capped: %q", r.capped())
	}
	f.w.chargeSessionWatcher(f.s.id, info.ID, 0.5, now)
	if r := f.record(t, info.ID); r.capped() == "" {
		t.Fatal("a day at the cap starts more turns")
	}
	// The next day starts at zero.
	if over, _ := f.w.sessionWatcherOver(f.s.id, info.ID, 0.5, now.Add(24*time.Hour)); over {
		t.Fatal("the spend of one day counts against the next")
	}

	// The stop: a turn whose usage passes the cap is cancelled at its next
	// step, one time.
	cancelled := 0
	f.s.mu.Lock()
	f.s.turnCancel = func(error) { cancelled++ }
	f.s.mu.Unlock()
	f.s.watch.mu.Lock()
	f.s.watch.charge, f.s.watch.costAt = info.ID, 0
	f.s.watch.mu.Unlock()
	f.s.watchEvent(core.EvUsage{Cumulative: f.s.agent.Cost()})
	f.s.watchEvent(core.EvToolCall{})
	f.s.watchEvent(core.EvToolCall{})
	f.s.mu.Lock()
	f.s.turnCancel = nil
	f.s.mu.Unlock()
	if cancelled != 1 {
		t.Fatalf("a turn past the cap was cancelled %d times, want 1", cancelled)
	}
}

// 🚨 A failed command pauses the watcher, its timer goes, and the session
// gets a turn that says why.
func TestAFailedSessionWatcherPausesAndTellsTheSession(t *testing.T) {
	f := watchDaemon(t, "a\n")
	f.ws.fails[1] = fmt.Errorf("the command exited with status 2: gh: not logged in")
	info := f.set(t, ciPlan)
	f.check(t, 1)
	before := len(f.p.requests())
	f.check(t, 2)
	waitTalkoot(t, "the turn that reads the pause", func() bool { return len(f.p.requests()) > before && !f.s.busy() })
	r := f.record(t, info.ID)
	if _, ok := f.w.Timers().Get(sessionWatcherOwner, info.ID); ok {
		t.Fatal("a paused watcher keeps its timer")
	}
	if !strings.Contains(r.Paused, "its command failed") {
		t.Fatalf("the pause does not say why: %q", r.Paused)
	}
	// 🚨 The failure's own text, which a server can write, stays in a file
	// that the read tool marks as outside data.
	text, source := lastUser(t, f.s)
	if source != watcherSourcePaused || !strings.Contains(text, "its command failed") || !strings.Contains(text, r.PausedFile) {
		t.Fatalf("the session did not hear of the pause: %q from %q", text, source)
	}
	if strings.Contains(text, "not logged in") {
		t.Fatalf("the failure's own text reached the prompt: %q", text)
	}
	if got := f.file(t, info.ID, watcherPausedFile); !strings.Contains(got, "not logged in") {
		t.Fatalf("the file of the pause holds %q", got)
	}
	if _, ok := f.w.outsideDataFile(r.PausedFile); !ok {
		t.Fatal("the read tool does not mark the file of the pause as outside data")
	}
	if list := f.w.sessionWatchers(f.s.id); len(list) != 1 || list[0].Paused == "" {
		t.Fatalf("the list does not show the paused watcher: %+v", list)
	}
}

// 🚨 A turn that a watcher started cannot merge. A person's turn after it
// can, and the guard reads the turn at each call.
func TestASessionWatcherTurnCannotMerge(t *testing.T) {
	f := watchDaemon(t, "a\n", "b\n")
	f.p.mu.Lock()
	// A recipe that the merge rule names. In the test directory no justfile
	// is there, so the person's run of it only fails.
	f.p.bashOn, f.p.bash = "[watcher w-", "just pr-merge 12"
	f.p.mu.Unlock()
	f.set(t, ciPlan)
	f.check(t, 1)
	before := len(f.p.requests())
	f.check(t, 2)
	waitTalkoot(t, "the watcher's turn", func() bool { return len(f.p.requests()) >= before+2 && !f.s.busy() })
	reqs := f.p.requests()
	if last := reqs[len(reqs)-1]; !strings.Contains(last, mergeDenied) {
		t.Fatalf("the merge of a watcher's turn was not refused:\n%s", last)
	}
	if !f.s.watch.led.Load() {
		t.Fatal("the session does not read as led by its watcher")
	}
	merge := json.RawMessage(`{"command":"just pr-merge 12"}`)
	if why := f.s.mergeGuard(t.Context(), "bash", merge); !strings.Contains(why, mergeDenied) {
		t.Fatalf("the guard of a session that its watcher leads lets a merge pass: %q", why)
	}
	// A person's text makes the session attended again. The guard is asked
	// straight, so no merge command runs in the test.
	before = len(f.p.requests())
	if err := f.w.Prompt(t.Context(), f.s.id, ctrlproto.PromptParams{Text: "Thanks, I will look."}); err != nil {
		t.Fatal(err)
	}
	waitTalkoot(t, "the person's turn", func() bool { return len(f.p.requests()) > before && !f.s.busy() })
	if f.s.watch.led.Load() {
		t.Fatal("a person's text left the session led by its watcher")
	}
	if why := f.s.mergeGuard(t.Context(), "bash", merge); why != "" {
		t.Fatalf("a person's turn was refused by the unattended merge rule: %q", why)
	}
}

// A turn that a watcher started sets no watcher, and its sub-agents carry
// the mark of unattended work.
func TestASessionWatcherTurnSetsNoWatcher(t *testing.T) {
	f := watchDaemon(t, "a\n")
	if err := f.w.sessionWatchReady(f.s); err != nil {
		t.Fatalf("a person's session cannot set a watcher: %v", err)
	}
	if f.s.spawnMark() != nil {
		t.Fatal("a person's turn marks its sub-agents as unattended")
	}
	f.s.watch.led.Store(true)
	if err := f.w.sessionWatchReady(f.s); err == nil {
		t.Fatal("a watcher's turn may set a watcher")
	}
	if m := f.s.spawnMark(); m == nil || !strings.HasPrefix(m.Chain, "watcher:") {
		t.Fatalf("a watcher's turn gives its sub-agents the mark %+v", m)
	}
}

// 🚨 A watcher survives a restart of the daemon, and a check after the
// restart still finds the change.
func TestASessionWatcherSurvivesARestart(t *testing.T) {
	f := watchDaemon(t, "a\n", "b\n")
	info := f.set(t, ciPlan)
	f.check(t, 1)
	sid := f.s.id
	if err := f.w.Close(); err != nil {
		t.Fatal(err)
	}
	w2 := openTimerDaemon2(t, f.cwd, f.clock, f.p.serve)
	if _, ok := w2.Timers().Get(sessionWatcherOwner, info.ID); !ok {
		t.Fatal("the watcher's timer is gone after the restart")
	}
	f.w = w2
	f.clock.advance(11 * time.Minute)
	pollTimers(t, w2.Timers())
	waitTalkoot(t, "the session that the change opened", func() bool { return w2.existing(sid) != nil })
	f.s = w2.existing(sid)
	waitTalkoot(t, "the watcher's turn", func() bool {
		if f.s.busy() {
			return false
		}
		_, source := lastUser(t, f.s)
		return source == watcherSourceChange
	})
}

// 🚨 Deleting or archiving a session removes its watchers: the timer, and
// the files.
func TestDeletingOrArchivingASessionCancelsItsWatchers(t *testing.T) {
	f := watchDaemon(t, "a\n")
	info := f.set(t, ciPlan)
	dir := f.w.sessionWatcherDir(f.s.id, info.ID)
	if err := f.w.DeleteSession(t.Context(), f.s.id); err != nil {
		t.Fatal(err)
	}
	if _, ok := f.w.Timers().Get(sessionWatcherOwner, info.ID); ok {
		t.Fatal("a deleted session's watcher keeps its timer")
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("a deleted session's watcher keeps its files: %v", err)
	}

	f.s = f.session(t)
	info = f.set(t, ciPlan)
	if _, err := f.w.ArchiveSession(t.Context(), f.s.id); err != nil {
		t.Fatal(err)
	}
	if _, ok := f.w.Timers().Get(sessionWatcherOwner, info.ID); ok {
		t.Fatal("an archived session's watcher keeps its timer")
	}
}

// The person's cap on the watchers of one session holds, and a cancel frees
// a place.
func TestASessionHoldsAtMostItsWatchers(t *testing.T) {
	f := watchDaemon(t, "a\n")
	a := f.set(t, ciPlan)
	f.set(t, ciPlan)
	if _, err := f.w.setSessionWatcher(f.s, ciPlan, f.clock.Now()); err == nil {
		t.Fatal("a session set a third watcher past a cap of 2")
	}
	if _, err := f.w.cancelSessionWatcher(f.s.id, a.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.w.cancelSessionWatcher(f.s.id, a.ID); err == nil {
		t.Fatal("a cancel of a cancelled watcher reports success")
	}
	f.set(t, ciPlan)
}

// 🚨 The tools are absent while the key is off. A host with no timer service,
// such as the in-process terminal, says that watchers need the daemon.
func TestTheWatchToolsNeedTheKeyAndTheDaemon(t *testing.T) {
	watching(t, "a\n")
	cwd := timersHome(t)
	watchersConfig(t, "")
	w := openTalkootWorkspaceWith(t, cwd, okProvider)
	info, err := w.CreateSession(t.Context(), ctrlproto.CreateOpts{})
	if err != nil {
		t.Fatal(err)
	}
	s, err := w.resolve(info.ID)
	if err != nil {
		t.Fatal(err)
	}
	if reg := s.agent.ToolsSnapshot(); reg["watch"] != nil || reg["watchers"] != nil {
		t.Fatal("the watch tools are there with the key off")
	}

	watchersConfig(t, `{"per_session": 1}`)
	info, err = w.CreateSession(t.Context(), ctrlproto.CreateOpts{})
	if err != nil {
		t.Fatal(err)
	}
	s, err = w.resolve(info.ID)
	if err != nil {
		t.Fatal(err)
	}
	tool, ok := s.agent.ToolsSnapshot()["watch"].(*tools.WatchTool)
	if !ok || s.agent.ToolsSnapshot()["watchers"] == nil {
		t.Fatal("the watch tools are absent with the key on")
	}
	err = w.sessionWatchReady(s)
	if err == nil || !strings.Contains(err.Error(), "need the terva daemon") {
		t.Fatalf("a host with no timers does not say that watchers need the daemon: %v", err)
	}
	args, _ := json.Marshal(map[string]string{"command": "true", "schedule": "every 10m", "reason": "x"})
	if got := tool.Preview(args, 120); !strings.Contains(got, "need the terva daemon") {
		t.Fatalf("the approval of a call that must fail does not say so: %q", got)
	}
}

// The pane lists the session's watchers only while it has one, and its
// cancel button removes the watcher.
func TestTheWatchersPaneListsAndCancels(t *testing.T) {
	f := watchDaemon(t, "a\n")
	offered := func() bool {
		for _, m := range f.s.surfaceList() {
			if m.ID == watchersSurfaceID {
				return m.Kind == "widgets" && m.Actions
			}
		}
		return false
	}
	if offered() {
		t.Fatal("a session with no watcher offers the pane")
	}
	info := f.set(t, ciPlan)
	if !offered() {
		t.Fatal("a session with a watcher does not offer the pane")
	}
	sf, err := f.s.surface(watchersSurfaceID)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(sf.Widgets)
	for _, want := range []string{info.ID, ciPlan.Command, ciPlan.Reason, `"action_id":"cancel:` + info.ID + `"`} {
		if !strings.Contains(string(raw), want) {
			t.Fatalf("the pane does not show %q: %s", want, raw)
		}
	}
	if err := f.s.surfaceAction(watchersSurfaceID, "action", map[string]string{"id": "cancel:w-000000000000"}); err == nil {
		t.Fatal("a cancel of a watcher that is not there reports success")
	}
	if err := f.s.surfaceAction(watchersSurfaceID, "action", map[string]string{"id": "cancel:" + info.ID}); err != nil {
		t.Fatal(err)
	}
	if _, ok := f.w.Timers().Get(sessionWatcherOwner, info.ID); ok || offered() {
		t.Fatal("the pane's cancel left the watcher in place")
	}
}

// 🚨 Through the real runner: a session watcher's command runs confined,
// may write its state directory and nothing else, and a changed file starts
// a turn of the session.
func TestARealSessionWatcherStartsATurnWhenAFileChanges(t *testing.T) {
	f := watchDaemon(t, "unused\n")
	realRunner(t)
	src := filepath.Join(testsupport.TempDir(t), "status.txt")
	if err := os.WriteFile(src, []byte("run 41: in progress\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	p := ciPlan
	// The command tries to write beside the file it reads. The rule refuses
	// that write, and the error goes nowhere, so the check still prints.
	p.Command = "cat " + src + "; echo x > " + src + ".scribble 2>/dev/null; echo ok > \"$TMPDIR/own\" && cat \"$TMPDIR/own\""
	info := f.set(t, p)
	waitCheck := func(what string) {
		f.clock.advance(11 * time.Minute)
		f.w.Timers().Poll()
		waitTalkoot(t, what, func() bool {
			f.w.swatch.mu.Lock()
			defer f.w.swatch.mu.Unlock()
			_, err := os.Stat(filepath.Join(f.w.sessionWatcherDir(f.s.id, info.ID), watcherSeenFile))
			return err == nil && len(f.w.swatch.running) == 0
		})
		waitTalkoot(t, "an idle session", func() bool { return !f.s.busy() })
	}
	waitCheck("the first check")
	if got := f.file(t, info.ID, watcherSeenFile); got != "run 41: in progress\nok" {
		t.Fatalf("the first check keeps what the command printed: %q", got)
	}
	if _, err := os.Stat(src + ".scribble"); !os.IsNotExist(err) {
		t.Fatalf("a watcher's command wrote outside its state directory: %v", err)
	}
	if err := os.WriteFile(src, []byte("run 41: failed\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	before := len(f.p.requests())
	waitCheck("the second check")
	waitTalkoot(t, "the watcher's turn", func() bool { return len(f.p.requests()) > before && !f.s.busy() })
	if _, source := lastUser(t, f.s); source != watcherSourceChange {
		t.Fatalf("a changed file did not start a turn from the watcher: source %q", source)
	}
}

// 🚨 The key is read at each firing. A person who turns watchers off stops
// each one at its next time, and a lowered cap binds at once.
func TestTurningTheKeyOffStopsTheWatchers(t *testing.T) {
	f := watchDaemon(t, "a\n", "b\n")
	info := f.set(t, ciPlan)
	f.check(t, 1)
	watchersConfig(t, "")
	f.clock.advance(11 * time.Minute)
	pollTimers(t, f.w.Timers())
	time.Sleep(50 * time.Millisecond)
	f.w.swatch.mu.Lock()
	running := len(f.w.swatch.running)
	f.w.swatch.mu.Unlock()
	if n := len(f.ws.checks()); n != 1 || running != 0 {
		t.Fatalf("with the key off a check ran: %d checks, %d at work", n, running)
	}
	if _, ok := f.w.Timers().Get(sessionWatcherOwner, info.ID); !ok {
		t.Fatal("turning the key off removed the watcher, and it should wait for the key")
	}
	// The key comes back with a spend cap below the approval's, and the day
	// already spent more. The change waits.
	watchersConfig(t, `{"per_session": 2, "turns_per_day": 1, "spend_usd_per_day": 0.01}`)
	f.w.chargeSessionWatcher(f.s.id, info.ID, 0.02, f.clock.Now())
	before := len(f.p.requests())
	f.check(t, 2)
	if got := len(f.p.requests()) - before; got != 0 {
		t.Fatalf("a change past a cap that the key lowered made %d model requests", got)
	}
}

// 🚨 The watcher that leads the session stays its charge for the turns after
// its own, such as a turn that a report on sub-agents starts, until a person
// writes.
func TestTheLeadingWatcherIsChargedUntilAPersonWrites(t *testing.T) {
	f := watchDaemon(t, "a\n")
	info := f.set(t, ciPlan)
	r := f.record(t, info.ID)
	f.s.observeWatch(provider.Message{Role: provider.RoleUser, Meta: map[string]string{core.MetaSource: watcherSourceChange},
		Content: []provider.Content{provider.TextBlock{Text: sessionWatcherChangeText(r, "/a", "/b")}}})
	f.s.watchTurnBegin()
	f.s.observeWatch(provider.Message{Role: provider.RoleUser, Meta: map[string]string{core.MetaSource: ctrlproto.QueueSourceSwarmRecap},
		Content: []provider.Content{provider.TextBlock{Text: "[auto-swarm update] done"}}})
	f.s.watch.mu.Lock()
	charge := f.s.watch.charge
	f.s.watch.mu.Unlock()
	if charge != info.ID || !f.s.watch.led.Load() {
		t.Fatalf("a report turn in a watcher's work is charged to %q, led=%v", charge, f.s.watch.led.Load())
	}
	if m := f.s.spawnMark(); m == nil || m.Chain != "watcher:"+info.ID {
		t.Fatalf("a sub-agent of that turn gets the mark %+v", m)
	}
	f.s.observeWatch(provider.Message{Role: provider.RoleUser, Content: []provider.Content{provider.TextBlock{Text: "thanks"}}})
	f.s.watch.mu.Lock()
	charge = f.s.watch.charge
	f.s.watch.mu.Unlock()
	if charge != "" || f.s.watch.led.Load() {
		t.Fatalf("a person's text left the charge %q, led=%v", charge, f.s.watch.led.Load())
	}
}

// 🚨 A watcher's note that a turn at work reads leaves that turn's authority
// alone. A note that opens a turn, because a queue left it over, leads the
// session: no person started that turn.
func TestAWatcherNoteLeadsOnlyWhenItOpensATurn(t *testing.T) {
	f := watchDaemon(t, "a\n")
	note := func() provider.Message {
		return provider.Message{Role: provider.RoleUser, Meta: map[string]string{core.MetaSource: watcherSourceNote},
			Content: []provider.Content{provider.TextBlock{Text: "[watcher w-0123456789ab] This watcher is paused."}}}
	}
	person := provider.Message{Role: provider.RoleUser, Content: []provider.Content{provider.TextBlock{Text: "merge it"}}}
	f.s.watchTurnBegin()
	f.s.observeWatch(person)
	f.s.observeWatch(note())
	if f.s.watch.led.Load() {
		t.Fatal("a note in the middle of a person's turn took that turn's authority away")
	}
	f.s.watchTurnBegin()
	f.s.observeWatch(note())
	if !f.s.watch.led.Load() {
		t.Fatal("a turn that a left-over note opened reads as a person's")
	}
}

// 🚨 A watcher's turn that cancels its own watcher still stops at the
// watcher's spend. With no budget known at all, it stops at once.
func TestCancellingItsWatcherDoesNotLiftATurnsCap(t *testing.T) {
	f := watchDaemon(t, "a\n")
	info := f.set(t, ciPlan)
	r := f.record(t, info.ID)
	f.s.watchTurnBegin()
	f.s.observeWatch(provider.Message{Role: provider.RoleUser, Meta: map[string]string{core.MetaSource: watcherSourceChange},
		Content: []provider.Content{provider.TextBlock{Text: sessionWatcherChangeText(r, "/a", "/b")}}})
	if _, err := f.w.cancelSessionWatcher(f.s.id, info.ID); err != nil {
		t.Fatal(err)
	}
	stops := func(cost float64) int {
		cancelled := 0
		f.s.mu.Lock()
		f.s.turnCancel = func(error) { cancelled++ }
		f.s.mu.Unlock()
		f.s.watch.mu.Lock()
		f.s.watch.over, f.s.watch.halted, f.s.watch.costAt = false, false, 0
		f.s.watch.mu.Unlock()
		f.s.watchEvent(core.EvUsage{Cumulative: provider.Usage{CostUSD: cost}})
		f.s.watchEvent(core.EvToolCall{})
		f.s.mu.Lock()
		f.s.turnCancel = nil
		f.s.mu.Unlock()
		return cancelled
	}
	if n := stops(0.5); n != 0 {
		t.Fatal("a turn under its cancelled watcher's cap was stopped")
	}
	if n := stops(1.5); n != 1 {
		t.Fatal("cancelling its watcher lifted the turn's cap")
	}
	f.s.watch.mu.Lock()
	f.s.watch.known = false
	f.s.watch.mu.Unlock()
	if n := stops(0.01); n != 1 {
		t.Fatal("a turn whose watcher and budget are both unknown went on")
	}
}

// The approval says so when the session already holds the watchers that the
// key allows.
func TestTheApprovalSaysWhenTheSessionIsFull(t *testing.T) {
	f := watchDaemon(t, "a\n")
	pol := config.SessionWatchers()
	for range pol.PerSession {
		if err := f.w.sessionWatchReady(f.s); err != nil {
			t.Fatalf("a session with room reads as full: %v", err)
		}
		f.set(t, ciPlan)
	}
	err := f.w.sessionWatchReady(f.s)
	if err == nil || !strings.Contains(err.Error(), "and the person allows") {
		t.Fatalf("a full session reads as ready: %v", err)
	}
}

// 🚨 The daemon stores the directory that the approval showed, not the
// session's directory of the moment.
func TestAWatcherKeepsTheDirectoryOfItsApproval(t *testing.T) {
	f := watchDaemon(t, "a\n")
	p := ciPlan
	p.Dir = filepath.Join(f.s.cwd, "sub")
	info := f.set(t, p)
	if r := f.record(t, info.ID); r.Dir != p.Dir {
		t.Fatalf("the watcher runs in %q, and the approval showed %q", r.Dir, p.Dir)
	}
	p.Dir = ""
	if _, err := f.w.setSessionWatcher(f.s, p, f.clock.Now()); err == nil {
		t.Fatal("a plan with no directory set a watcher")
	}
}

// 🚨 A session that opens again reads a watcher's note as leading, since the
// transcript does not say whether the note opened its turn. A person's later
// message still ends that state.
func TestARebuiltSessionReadsANoteAsLeading(t *testing.T) {
	note := provider.Message{Role: provider.RoleUser, Meta: map[string]string{core.MetaSource: watcherSourceNote},
		Content: []provider.Content{provider.TextBlock{Text: "[watcher w-0123456789ab] This watcher is paused."}}}
	person := provider.Message{Role: provider.RoleUser, Content: []provider.Content{provider.TextBlock{Text: "merge it"}}}
	reply := provider.Message{Role: provider.RoleAssistant, Content: []provider.Content{provider.TextBlock{Text: "ok"}}}
	if led, charge := watchLedFromTranscript([]provider.Message{person, reply, note, reply}); !led || charge != "w-0123456789ab" {
		t.Fatalf("a rebuild after a note reads led=%v charge=%q", led, charge)
	}
	if led, _ := watchLedFromTranscript([]provider.Message{note, reply, person}); led {
		t.Fatal("a rebuild after a person's message reads as led")
	}
}

// A turn that a spent watcher leads stops at its start, before a request.
func TestASpentWatchersTurnStopsBeforeItsFirstRequest(t *testing.T) {
	f := watchDaemon(t, "a\n")
	info := f.set(t, ciPlan)
	r := f.record(t, info.ID)
	f.s.observeWatch(provider.Message{Role: provider.RoleUser, Meta: map[string]string{core.MetaSource: watcherSourceChange},
		Content: []provider.Content{provider.TextBlock{Text: sessionWatcherChangeText(r, "/a", "/b")}}})
	starts := func() int {
		cancelled := 0
		f.s.watchTurnBegin()
		f.s.mu.Lock()
		f.s.turnCancel = func(error) { cancelled++ }
		f.s.mu.Unlock()
		f.s.watchEvent(core.EvTurnStart{Step: 1})
		f.s.mu.Lock()
		f.s.turnCancel = nil
		f.s.mu.Unlock()
		return cancelled
	}
	if n := starts(); n != 0 {
		t.Fatal("a watcher with spend left stopped its turn")
	}
	f.w.chargeSessionWatcher(f.s.id, info.ID, r.SpendUSDPerDay, f.clock.Now())
	if n := starts(); n != 1 {
		t.Fatal("a turn of a spent watcher went on to its first request")
	}
}

// 🚨 The pane shows a failure's text with no bidi override or escape in it.
func TestThePaneCleansTheTextOfAFailure(t *testing.T) {
	f := watchDaemon(t, "a\n")
	f.ws.fails[1] = fmt.Errorf("exit 2: \u202egnp.exe \x1b]8;;http://x\x07link")
	info := f.set(t, ciPlan)
	f.check(t, 1)
	f.check(t, 2)
	waitTalkoot(t, "the pause", func() bool { return f.record(t, info.ID).Paused != "" })
	var text string
	var walk func([]ctrlproto.Widget)
	walk = func(ws []ctrlproto.Widget) {
		for _, w := range ws {
			text += w.Text + "\n"
			walk(w.Children)
		}
	}
	walk(f.w.watchersWidgets(f.s.id))
	if !strings.Contains(text, "gnp.exe") {
		t.Fatalf("the pane does not show the failure: %q", text)
	}
	if strings.ContainsAny(text, "\u202e\x1b\x07") {
		t.Fatalf("the pane shows a control or bidi character: %q", text)
	}
}

// 🚨 A person who writes in the middle of a watcher's turn takes the lead,
// and what the turn spent until then still books to the watcher.
func TestAPersonsMessageBooksTheWatchersSpendSoFar(t *testing.T) {
	f := watchDaemon(t, "a\n")
	info := f.set(t, ciPlan)
	r := f.record(t, info.ID)
	f.s.watchTurnBegin()
	f.s.observeWatch(provider.Message{Role: provider.RoleUser, Meta: map[string]string{core.MetaSource: watcherSourceChange},
		Content: []provider.Content{provider.TextBlock{Text: sessionWatcherChangeText(r, "/a", "/b")}}})
	f.s.watch.mu.Lock()
	base := f.s.watch.costAt
	f.s.watch.mu.Unlock()
	f.s.watchEvent(core.EvUsage{Cumulative: provider.Usage{CostUSD: base + 0.4}})
	f.s.observeWatch(provider.Message{Role: provider.RoleUser, Content: []provider.Content{provider.TextBlock{Text: "stop, I take it"}}})
	if got := f.record(t, info.ID).Spent; got < 0.39 || got > 0.41 {
		t.Fatalf("the watcher's day holds $%.2f, want the $0.40 that its turn spent before the person wrote", got)
	}
	f.s.watchTurnEnd()
	if got := f.record(t, info.ID).Spent; got > 0.41 {
		t.Fatalf("the person's part of the turn booked to the watcher: $%.2f", got)
	}
}

// 🚨 A person who writes into a watcher's turn that reached its cap goes on:
// the watcher's stop does not reach the person's part of the turn.
func TestAPersonContinuesATurnThatItsWatchersCapStopped(t *testing.T) {
	f := watchDaemon(t, "a\n")
	info := f.set(t, ciPlan)
	r := f.record(t, info.ID)
	f.s.watchTurnBegin()
	f.s.observeWatch(provider.Message{Role: provider.RoleUser, Meta: map[string]string{core.MetaSource: watcherSourceChange},
		Content: []provider.Content{provider.TextBlock{Text: sessionWatcherChangeText(r, "/a", "/b")}}})
	f.s.watch.mu.Lock()
	base := f.s.watch.costAt
	f.s.watch.mu.Unlock()
	f.s.watchEvent(core.EvUsage{Cumulative: provider.Usage{CostUSD: base + r.SpendUSDPerDay + 0.1}})
	f.s.observeWatch(provider.Message{Role: provider.RoleUser, Content: []provider.Content{provider.TextBlock{Text: "go on, I am here"}}})
	cancelled := 0
	f.s.mu.Lock()
	f.s.turnCancel = func(error) { cancelled++ }
	f.s.mu.Unlock()
	f.s.watchEvent(core.EvToolCall{})
	f.s.mu.Lock()
	f.s.turnCancel = nil
	f.s.mu.Unlock()
	if cancelled != 0 {
		t.Fatal("the watcher's cap stopped a turn that a person now leads")
	}
}
