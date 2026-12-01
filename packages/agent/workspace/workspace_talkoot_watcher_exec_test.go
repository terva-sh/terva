package workspace

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"terva.sh/terva/packages/agent/talkoot"
	"terva.sh/terva/packages/agent/tools"
	"terva.sh/terva/packages/agent/watchexec"
	"terva.sh/terva/packages/testsupport"
)

// These tests run a watcher's command through the real runner, so the
// operating system confines it. The other watcher tests put a script in its
// place.

// hostWatchExec is the runner that the workspace set for this host. TestMain
// takes it away, and realRunner puts it back for one test.
var hostWatchExec func(ctx context.Context, c watchCommand) ([]byte, error)

// realRunner puts the host's runner in place for one test. Call it before
// the daemon starts.
func realRunner(t *testing.T) {
	t.Helper()
	if ok, why := watchexec.Available(); !ok {
		t.Skip(why)
	}
	if hostWatchExec == nil {
		t.Fatal("this host runs a watcher's command, and the workspace did not set the runner")
	}
	old := watchExec
	watchExec = hostWatchExec
	t.Cleanup(func() { watchExec = old })
}

// waitWatcherIdle waits until no check of the team is at work, and the
// team took what the last one found.
func waitWatcherIdle(t *testing.T, w *Workspace) {
	t.Helper()
	run, err := w.talkootRunOf("crew")
	if err != nil {
		t.Fatal(err)
	}
	waitTalkoot(t, "the end of a check", func() bool {
		run.watchMu.Lock()
		defer run.watchMu.Unlock()
		return len(run.watching) == 0
	})
	settleRuns(t, w)
	settleRuns(t, w)
}

func TestARealWatcherStartsARunWhenAFileChanges(t *testing.T) {
	realRunner(t)
	src := filepath.Join(testsupport.TempDir(t), "status.txt")
	if err := os.WriteFile(src, []byte("run 41: success\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	p := &runScript{reply: "Run 42 failed."}
	w, seat, clock, _, release := runCrew(t, p, true)
	defer release()
	rid := approved(t, w, seat, talkoot.RoutineAsk{Kind: talkoot.RoutineWatcher, Schedule: "every 15m", Command: "cat " + src})
	fire(t, w, clock, 16*time.Minute)
	waitTalkoot(t, "the first output", func() bool {
		_, err := os.Stat(filepath.Join(talkoot.Dir(), "crew", "watch", rid, watcherSeenFile))
		return err == nil
	})
	waitWatcherIdle(t, w)
	if got := watcherFile(t, rid, watcherSeenFile); got != "run 41: success" {
		t.Fatalf("the first check keeps what the command printed: %q", got)
	}
	fire(t, w, clock, 16*time.Minute)
	waitWatcherIdle(t, w)
	if n := len(runRoots(t)) + len(p.runs()); n != 0 {
		t.Fatalf("an unchanged file started %d runs or model calls", n)
	}
	if err := os.WriteFile(src, []byte("run 41: success\nrun 42: failure\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	fire(t, w, clock, 16*time.Minute)
	select {
	case <-p.entered:
	case <-time.After(15 * time.Second):
		t.Fatalf("the changed file started no run: %+v", routineOf(t, w, rid))
	}
	if n := len(runRoots(t)); n != 1 {
		t.Fatalf("a change starts one run, got %d", n)
	}
	// The run reads the change through the read tool of its session, and
	// that read carries the mark of outside data.
	changes := filepath.Join(talkoot.Dir(), "crew", "watch", rid, watcherChangesDir)
	entries, err := os.ReadDir(changes)
	if err != nil || len(entries) == 0 {
		t.Fatalf("the change has no files: %v", err)
	}
	s := w.existing(routineOf(t, w, rid).RunSession)
	if s == nil {
		t.Fatal("the run's session is not live")
	}
	rt, ok := s.agent.ToolsSnapshot()["read"].(*tools.ReadTool)
	if !ok || rt.OutsideData == nil {
		t.Fatal("the run's read tool has no mark of outside data")
	}
	if src, ok := rt.OutsideData(filepath.Join(changes, entries[0].Name())); !ok || src != watcherSource {
		t.Fatalf("a change file must read as data of the watcher: %q %v", src, ok)
	}
	if _, ok := rt.OutsideData(src); ok {
		t.Fatal("a file outside the team's watch directory must not carry the mark")
	}
}

// 🚨 Criterion 3 of TKT-01M7N389B through the daemon: a command that writes
// outside its state directory fails, the file is not there, and the watcher
// pauses with the cause.
func TestARealWatcherThatWritesOutsideItsStatePauses(t *testing.T) {
	realRunner(t)
	victim := filepath.Join(testsupport.TempDir(t), "written.txt")
	w, seat, clock, _, _ := runCrew(t, &runScript{reply: "Checked."}, false)
	rid := approved(t, w, seat, talkoot.RoutineAsk{Kind: talkoot.RoutineWatcher, Schedule: "every 15m", Command: "echo x > " + victim})
	fire(t, w, clock, 16*time.Minute)
	waitTalkoot(t, "the pause", func() bool { return routineOf(t, w, rid).Status == talkoot.RoutinePaused })
	if r := routineOf(t, w, rid); !strings.Contains(r.Reason, "its command failed") {
		t.Fatalf("the watcher pauses because its command failed: %+v", r)
	}
	if _, err := os.Stat(victim); !os.IsNotExist(err) {
		t.Fatalf("the command wrote outside its state directory: %v", err)
	}
}
