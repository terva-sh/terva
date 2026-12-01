package watchexec

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// waitGone fails the test when pid still runs five seconds from now. A
// zombie that waits for its reaper counts as gone.
func waitGone(t *testing.T, pid int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
		if err != nil || strings.Contains(string(stat), ") Z ") {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("process %d outlived its check", pid)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func readPid(t *testing.T, path string) (int, bool) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		return 0, false
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil {
		t.Fatalf("no pid in %q", raw)
	}
	t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })
	return pid, true
}

// A process that the command put in the background is killed when the check
// ends, even when the shell exits with success.
func TestABackgroundProcessEndsWithItsCheck(t *testing.T) {
	need(t)
	work, state, _ := dirs(t)
	out, err := run(t, Command{Command: "sleep 30 >/dev/null 2>&1 & echo $!", Dir: work, StateDir: state})
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(out)))
	if err != nil {
		t.Fatalf("no pid in %q", out)
	}
	t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })
	waitGone(t, pid)
}

// escapeCmd starts a process in a session of its own, which writes its pid
// to pidFile and sleeps, and waits up to five seconds for the pid.
func escapeCmd(pidFile string) string {
	return "setsid sh -c 'echo $$ > " + pidFile + "; exec sleep 30' </dev/null >/dev/null 2>&1 & " +
		"i=0; while [ ! -s " + pidFile + " ] && [ $i -lt 50 ]; do sleep 0.1; i=$((i+1)); done; true"
}

// 🚨 A process that leaves the command's group would outlive the check. The
// filter refuses setsid and setpgid, so no process outlives it: either the
// setsid tool fails and starts nothing, or its child stays in the group and
// dies with the check.
//
// ⚠️ The test judges the outcome and not setsid's exit status. busybox's
// setsid forks and returns at once, whatever setsid(2) answered, and
// util-linux's setsid exits at its refusal.
func TestACommandCannotLeaveItsProcessGroup(t *testing.T) {
	need(t)
	if _, err := exec.LookPath("setsid"); err != nil {
		t.Skip("no setsid binary")
	}
	work, state, outside := dirs(t)
	// The positive control: with no confinement the same command leaves a
	// process behind, so a missing pid below is the filter's work.
	ctl := filepath.Join(outside, "pid")
	if out, err := exec.Command("sh", "-c", escapeCmd(ctl)).CombinedOutput(); err != nil {
		t.Fatalf("the control did not run: %v %s", err, out)
	}
	if pid, ok := readPid(t, ctl); !ok {
		t.Skip("setsid left no process even with no confinement")
	} else if err := syscall.Kill(pid, 0); err != nil {
		t.Skipf("the control's process did not outlive its shell: %v", err)
	}
	pidFile := filepath.Join(state, "pid")
	if _, err := run(t, Command{Command: escapeCmd(pidFile), Dir: work, StateDir: state, Timeout: 10 * time.Second}); err != nil {
		t.Fatal(err)
	}
	if pid, ok := readPid(t, pidFile); ok {
		waitGone(t, pid)
	}
}

// 🚨 The order of a platform that cannot wait without a reap, macOS's: the
// command runs to its end, prints its output, and its background process
// still dies after the reap. A kill before the wait would kill the command.
func TestTheOrderWithNoWaitBeforeTheReap(t *testing.T) {
	need(t)
	old := awaitExit
	awaitExit = func(*exec.Cmd) bool { return false }
	t.Cleanup(func() { awaitExit = old })
	work, state, _ := dirs(t)
	out, err := run(t, Command{Command: "sleep 30 >/dev/null 2>&1 & sleep 0.2; echo $!", Dir: work, StateDir: state})
	if err != nil {
		t.Fatalf("the command must run to its end: %v", err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(out)))
	if err != nil {
		t.Fatalf("no pid in %q", out)
	}
	t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })
	waitGone(t, pid)
}
