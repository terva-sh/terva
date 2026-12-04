package swarm

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"terva.sh/terva/packages/provider"
)

// heldRunner is a runner that runs until its context ends, so a resumed
// agent stays running and keeps its run lock.
func heldRunner(a *Agent) Runner {
	return RunnerFunc(func(ctx context.Context, _ Sink) error { <-ctx.Done(); return ctx.Err() })
}

// stoppedAgentOnDisk leaves one stopped agent's record under a fresh root and
// returns the root and the id. The swarm that wrote it is shut down, so the
// record is all that is left, as after a terva that exited.
func stoppedAgentOnDisk(t *testing.T) (root, id string) {
	t.Helper()
	f := archiveSwarm(t)
	a := spawnStopped(t, f, "a stopped agent")
	f.StopAllAndWait(time.Second)
	return f.cfg.Root, a.ID
}

// reloaded is a swarm that loaded root the way a terva process does at boot.
func reloaded(t *testing.T, root string) *Swarm {
	t.Helper()
	f := New(Config{Root: root, RepoRoot: root, NewRunner: heldRunner})
	if _, errs := f.Reload(); len(errs) > 0 {
		t.Fatalf("reload: %v", errs)
	}
	t.Cleanup(func() { f.StopAllAndWait(time.Second) })
	return f
}

// Two swarms on one root stand in for two terva processes in the tests below:
// a filelock excludes a second open handle in the same process as it excludes
// another process (packages/filelock). The two-process test after them proves
// the same thing across a real process boundary.

func TestArchiveRefusesAnAgentAnotherSwarmRuns(t *testing.T) {
	root, id := stoppedAgentOnDisk(t)
	runner, sweeper := reloaded(t, root), reloaded(t, root)
	if _, err := runner.Resume(context.Background(), id); err != nil {
		t.Fatalf("resume: %v", err)
	}
	// The sweeper loaded the agent as detached, which counts as terminal.
	err := sweeper.Archive(id)
	if !errors.Is(err, ErrAgentHeld) {
		t.Fatalf("archive of an agent another swarm runs = %v, want ErrAgentHeld", err)
	}
	if _, err := os.Stat(metaPath(sweeper.agentStateDir(id))); err != nil {
		t.Errorf("the refused archive touched the live record: %v", err)
	}
	if err := sweeper.Remove(id); !errors.Is(err, ErrAgentHeld) {
		t.Errorf("remove of an agent another swarm runs = %v, want ErrAgentHeld", err)
	}
}

func TestResumeRefusesAnAgentAnotherSwarmArchived(t *testing.T) {
	root, id := stoppedAgentOnDisk(t)
	archiver, stale := reloaded(t, root), reloaded(t, root)
	if err := archiver.Archive(id); err != nil {
		t.Fatalf("archive: %v", err)
	}
	// stale still holds the agent from its own Reload.
	_, err := stale.Resume(context.Background(), id)
	if err == nil || !strings.Contains(err.Error(), "no longer on disk") {
		t.Fatalf("resume of an archived agent = %v, want a refusal that says it is gone", err)
	}
	if _, err := os.Stat(stale.agentStateDir(id)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the refused resume rebuilt a live record beside the archive: %v", err)
	}
	// The refusal dropped the lock it took.
	l, err := stale.takeRunLock(id)
	if err != nil {
		t.Fatalf("a refused resume kept the run lock: %v", err)
	}
	l.Release()
}

// A recap books spend after the run ends, outside the run lock. If another
// process archived the agent meanwhile, the booking must not rebuild the
// agent's directory around one event line.
func TestMarkBookedDoesNotRebuildAnArchivedAgent(t *testing.T) {
	root, id := stoppedAgentOnDisk(t)
	archiver, stale := reloaded(t, root), reloaded(t, root)
	if err := archiver.Archive(id); err != nil {
		t.Fatalf("archive: %v", err)
	}
	stale.Get(id).MarkBooked(provider.Usage{InputTokens: 10, CostUSD: 0.01})
	if _, err := os.Stat(stale.agentStateDir(id)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the booking rebuilt the archived agent's directory: %v", err)
	}
}

// A runner that has returned leaves the lock free, and it is free before done
// closes, because Remodel waits on done and resumes at once.
func TestTheRunLockIsFreeWhenDoneCloses(t *testing.T) {
	f := archiveSwarm(t)
	a, err := f.SpawnReq(context.Background(), SpawnRequest{Task: "short", SessionID: "s"})
	if err != nil {
		t.Fatal(err)
	}
	_ = f.Stop(a.ID)
	a.Wait()
	l, err := f.takeRunLock(a.ID)
	if err != nil {
		t.Fatalf("the run lock is still held after done closed: %v", err)
	}
	l.Release()
}

// The archive half of the rename gap. An archive whose rename landed and whose
// process died before the live copy went must not fail every sweep after it.
func TestArchiveFinishesARunThatStoppedAfterItsRename(t *testing.T) {
	f := archiveSwarm(t)
	a := spawnStopped(t, f, "renamed, then the process died")
	src, dst := f.agentStateDir(a.ID), f.agentArchiveDir(a.ID)
	if err := writeArchive(context.Background(), src, dst); err != nil {
		t.Fatal(err)
	}

	if err := f.Archive(a.ID); err != nil {
		t.Fatalf("archive over a finished rename = %v, want nil", err)
	}
	if _, err := os.Stat(src); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the live copy survived: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dst, "events.jsonl.gz")); err != nil {
		t.Errorf("the archive did not survive: %v", err)
	}
	if f.Get(a.ID) != nil {
		t.Error("the agent is still in the swarm")
	}
}

// An archive that is NOT this record's (another meta.json) keeps today's
// refusal, and the live record stays.
func TestArchiveKeepsALiveRecordAnotherArchiveDoesNotMatch(t *testing.T) {
	f := archiveSwarm(t)
	a := spawnStopped(t, f, "an archive of something else")
	src, dst := f.agentStateDir(a.ID), f.agentArchiveDir(a.ID)
	if err := writeArchive(context.Background(), src, dst); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(metaPath(dst), []byte(`{"id":"someone else"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := f.Archive(a.ID); err == nil || !strings.Contains(err.Error(), "already archived") {
		t.Fatalf("archive over a different archive = %v, want already archived", err)
	}
	if _, err := os.Stat(metaPath(src)); err != nil {
		t.Errorf("the live record was removed: %v", err)
	}
}

// Shutdown during a background archive. The archive stops inside the gzip, the
// live record is untouched, nothing is left in the archive tree, and
// StopAllAndWait returns only after the sweep goroutine has.
func TestShutdownStopsABackgroundArchiveAndLeavesTheAgent(t *testing.T) {
	f := archiveSwarm(t)
	a := spawnStopped(t, f, "big log")
	log := filepath.Join(f.agentStateDir(a.ID), "events.jsonl")
	// Many reads' worth, so the cancel lands in the middle of the copy.
	body := strings.Repeat(`{"type":"stdout","text":"`+strings.Repeat("x", 200)+`"}`+"\n", 20000)
	if err := os.WriteFile(log, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	// Age the agent past the retention window.
	f.cfg.Now = func() time.Time { return time.Now().Add(30 * 24 * time.Hour) }

	inCopy, release := make(chan struct{}), make(chan struct{})
	calls := 0
	archiveCopyHook = func() {
		calls++
		if calls == 1 {
			close(inCopy)
			<-release
		}
	}
	t.Cleanup(func() { archiveCopyHook = nil })

	f.SweepRetentionInBackground(7 * 24 * time.Hour)
	// Reaching here while the copy is blocked is the proof that the call does
	// not wait for the archive.
	select {
	case <-inCopy:
	case <-time.After(10 * time.Second):
		t.Fatal("the background sweep never started the archive")
	}

	stopped := make(chan struct{})
	go func() { f.StopAllAndWait(time.Second); close(stopped) }()
	deadline := time.Now().Add(10 * time.Second)
	for f.ctx.Err() == nil {
		if time.Now().After(deadline) {
			t.Fatal("StopAllAndWait never cancelled the swarm context")
		}
		time.Sleep(time.Millisecond)
	}
	select {
	case <-stopped:
		t.Fatal("StopAllAndWait returned while the sweep was still in its copy")
	default:
	}
	close(release)
	select {
	case <-stopped:
	case <-time.After(10 * time.Second):
		t.Fatal("StopAllAndWait did not return after the archive stopped")
	}

	// The copy stopped at the first read after the cancel. A copy that ran on to
	// the end of the log makes about 130 reads here, and the check after the
	// file loop would still hide that it did.
	if calls > 2 {
		t.Errorf("the archive read on after the cancel: %d reads, want the copy to stop at once", calls)
	}

	got, err := os.ReadFile(log)
	if err != nil || string(got) != body {
		t.Errorf("the live event log changed (err %v, %d bytes, want %d)", err, len(got), len(body))
	}
	dst := f.agentArchiveDir(a.ID)
	for _, p := range []string{dst, dst + ".partial"} {
		if _, err := os.Stat(p); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s exists after a cancelled archive: %v", filepath.Base(p), err)
		}
	}
	if f.Get(a.ID) == nil {
		t.Error("a cancelled archive dropped the agent from the swarm")
	}
}

// The race across a real process boundary. This process archives; a helper
// process (this test binary, re-executed) resumes the same agent. The hook
// starts the helper after Archive's status check and before it writes, which is
// the unsafe order. With the lock, the helper's resume refuses and the agent
// ends archived. The control subtest turns the lock off in both processes and
// requires the bad outcome, so a pass means the lock works and not that the
// timing missed the window.
func TestArchiveAndResumeExcludeAcrossProcesses(t *testing.T) {
	for _, tc := range []struct {
		name   string
		noLock bool
	}{
		{name: "with the run lock"},
		{name: "control without the run lock", noLock: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, id := stoppedAgentOnDisk(t)
			archiver := reloaded(t, root)
			disableRunLock = tc.noLock
			t.Cleanup(func() { disableRunLock = false })

			var helper *exec.Cmd
			var helperIn io.WriteCloser
			var helperSaid string
			archiveCheckedHook = func(string) {
				helper, helperIn, helperSaid = startResumeHelper(t, root, id, tc.noLock)
			}
			t.Cleanup(func() { archiveCheckedHook = nil })

			archiveErr := archiver.Archive(id)
			if helper == nil {
				t.Fatalf("the hook never ran; archive returned %v", archiveErr)
			}
			_, liveErr := os.Stat(metaPath(archiver.agentStateDir(id)))
			_, archErr := os.Stat(archiver.agentArchiveDir(id))
			archived := archiveErr == nil && archErr == nil
			running := strings.HasPrefix(helperSaid, "RESUMED")
			_ = helperIn.Close()
			_ = helper.Wait()

			if tc.noLock {
				// The control: the race this test exists to catch must show.
				if !archived || !running {
					t.Fatalf("without the lock the test did not see the race: archived=%v running=%v (helper said %q)",
						archived, running, helperSaid)
				}
				return
			}
			if running {
				t.Fatalf("the helper resumed an agent this process was archiving (helper said %q)", helperSaid)
			}
			if !strings.Contains(helperSaid, ErrAgentHeld.Error()) {
				t.Errorf("the helper refused for another reason: %q", helperSaid)
			}
			if !archived {
				t.Errorf("the archive did not land: archive=%v stat=%v", archiveErr, archErr)
			}
			if !errors.Is(liveErr, os.ErrNotExist) {
				t.Errorf("the live record survived the archive: %v", liveErr)
			}
		})
	}
}

// startResumeHelper starts the helper process and returns once it reports the
// result of its resume. A resumed helper keeps running, and so keeps the run
// lock, until its stdin closes.
func startResumeHelper(t *testing.T, root, id string, noLock bool) (*exec.Cmd, io.WriteCloser, string) {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestRunLockHelperProcess$", "-test.v")
	cmd.Env = append(os.Environ(),
		"SWARM_RUNLOCK_HELPER_ROOT="+root,
		"SWARM_RUNLOCK_HELPER_ID="+id,
		fmt.Sprintf("SWARM_RUNLOCK_HELPER_NOLOCK=%v", noLock))
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	sc := bufio.NewScanner(out)
	for sc.Scan() {
		line := sc.Text()
		if strings.HasPrefix(line, "RESUMED") || strings.HasPrefix(line, "REFUSED") {
			go func() { _, _ = io.Copy(io.Discard, out) }()
			return cmd, in, line
		}
	}
	_ = in.Close()
	_ = cmd.Wait()
	t.Fatalf("the helper exited without reporting its resume: %v", sc.Err())
	return nil, nil, ""
}

// TestRunLockHelperProcess is the second process of the race test, not a test
// of its own. It skips unless the race test started it.
func TestRunLockHelperProcess(t *testing.T) {
	root, id := os.Getenv("SWARM_RUNLOCK_HELPER_ROOT"), os.Getenv("SWARM_RUNLOCK_HELPER_ID")
	if root == "" || id == "" {
		t.Skip("started only by TestArchiveAndResumeExcludeAcrossProcesses")
	}
	disableRunLock = os.Getenv("SWARM_RUNLOCK_HELPER_NOLOCK") == "true"
	f := New(Config{Root: root, RepoRoot: root, NewRunner: heldRunner})
	if _, errs := f.Reload(); len(errs) > 0 {
		fmt.Printf("REFUSED reload: %v\n", errs)
		return
	}
	if _, err := f.Resume(context.Background(), id); err != nil {
		fmt.Printf("REFUSED %v\n", err)
		return
	}
	fmt.Println("RESUMED")
	// Hold the agent, and its lock, until the race test is done looking.
	_, _ = io.Copy(io.Discard, os.Stdin)
	f.StopAllAndWait(time.Second)
}
