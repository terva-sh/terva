package watchexec

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"terva.sh/terva/packages/testsupport"
)

// 🔑 On Linux the child is this test binary, started again with the child
// argument. MaybeChild turns it into the confined shell.
func TestMain(m *testing.M) {
	MaybeChild()
	os.Exit(m.Run())
}

func need(t *testing.T) {
	t.Helper()
	if ok, why := Available(); !ok {
		t.Skip(why)
	}
}

// dirs makes a work directory, a state directory, and a directory outside
// both that the command must not change.
func dirs(t *testing.T) (work, state, outside string) {
	root := testsupport.TempDir(t)
	work, state, outside = filepath.Join(root, "work"), filepath.Join(root, "state"), filepath.Join(root, "outside")
	for _, d := range []string{work, state, outside} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	return work, state, outside
}

func run(t *testing.T, c Command) ([]byte, error) {
	t.Helper()
	if c.Timeout == 0 {
		c.Timeout = 30 * time.Second
	}
	return Run(context.Background(), c)
}

func TestACommandPrintsInItsDirectory(t *testing.T) {
	need(t)
	work, state, _ := dirs(t)
	if err := os.WriteFile(filepath.Join(work, "f.txt"), []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := run(t, Command{Command: "cat f.txt; echo; pwd", Dir: work, StateDir: state})
	if err != nil {
		t.Fatal(err)
	}
	if want := "hello\n" + work + "\n"; string(out) != want {
		// The temp root may sit behind a link.
		real, _ := filepath.EvalSymlinks(work)
		if string(out) != "hello\n"+real+"\n" {
			t.Fatalf("output %q, want %q", out, want)
		}
	}
}

// 🚨 Criterion 3 of TKT-01M7N389B: a command that writes outside its state
// directory fails, and the file is not there afterwards.
func TestACommandCannotWriteOutsideItsState(t *testing.T) {
	need(t)
	work, state, outside := dirs(t)
	victim := filepath.Join(outside, "victim.txt")
	if err := os.WriteFile(victim, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, cmd := range map[string]string{
		"a new file":        "echo x > " + filepath.Join(outside, "new.txt"),
		"an append":         "echo x >> " + victim,
		"a remove":          "rm -f " + victim,
		"a truncate":        "truncate -s 0 " + victim,
		"a directory":       "mkdir " + filepath.Join(outside, "d"),
		"a file in the cwd": "echo x > here.txt",
		"a link":            "ln -s " + victim + " " + filepath.Join(outside, "l"),
		"a rename":          "mv " + victim + " " + filepath.Join(state, "stolen.txt"),
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := run(t, Command{Command: cmd, Dir: work, StateDir: state}); err == nil {
				t.Fatalf("%q wrote outside the state directory and succeeded", cmd)
			}
		})
	}
	if b, err := os.ReadFile(victim); err != nil || string(b) != "keep" {
		t.Fatalf("the file outside changed: %q %v", b, err)
	}
	for _, p := range []string{filepath.Join(outside, "new.txt"), filepath.Join(outside, "d"), filepath.Join(outside, "l"), filepath.Join(work, "here.txt"), filepath.Join(state, "stolen.txt")} {
		if _, err := os.Lstat(p); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s exists after a refused write: %v", p, err)
		}
	}
}

// A positive control for the test above: the same writes inside the state
// directory, to /dev/null and to TMPDIR all succeed.
func TestACommandWritesItsStateAndDevNull(t *testing.T) {
	need(t)
	work, state, _ := dirs(t)
	cmd := "echo a > " + filepath.Join(state, "s.txt") + " && mkdir " + filepath.Join(state, "d") +
		` && echo b > "$TMPDIR/t.txt" && echo c 2>/dev/null >/dev/null && cat ` + filepath.Join(state, "s.txt") + ` >&2 && echo ok`
	out, err := run(t, Command{Command: cmd, Dir: work, StateDir: state})
	if err != nil || strings.TrimSpace(string(out)) != "ok" {
		t.Fatalf("out %q, err %v", out, err)
	}
	if b, _ := os.ReadFile(filepath.Join(state, "tmp", "t.txt")); string(b) != "b\n" {
		t.Fatalf("TMPDIR is not the state's tmp directory: %q", b)
	}
}

func TestAFailedCommandSaysWhy(t *testing.T) {
	need(t)
	work, state, _ := dirs(t)
	_, err := run(t, Command{Command: "echo partial; echo it broke >&2; exit 3", Dir: work, StateDir: state})
	if err == nil || !strings.Contains(err.Error(), "status 3") || !strings.Contains(err.Error(), "it broke") {
		t.Fatalf("err %v", err)
	}
}

func TestACommandPastItsLimitIsKilled(t *testing.T) {
	need(t)
	work, state, _ := dirs(t)
	began := time.Now()
	// The background sleep holds the pipe, and the group kill must reach it.
	_, err := run(t, Command{Command: "sleep 30 & sleep 30", Dir: work, StateDir: state, Timeout: 300 * time.Millisecond})
	if err == nil || !strings.Contains(err.Error(), "longer than its limit") {
		t.Fatalf("err %v", err)
	}
	if d := time.Since(began); d > 10*time.Second {
		t.Fatalf("the kill took %s", d)
	}
}

func TestOutputAboveTheLimitKeepsOneByteMore(t *testing.T) {
	need(t)
	work, state, _ := dirs(t)
	out, err := run(t, Command{Command: "head -c 100000 /dev/zero", Dir: work, StateDir: state, MaxOutput: 10})
	if err != nil || len(out) != 11 {
		t.Fatalf("len %d, err %v", len(out), err)
	}
}

func TestTheEnvironmentLosesLoaderKeys(t *testing.T) {
	need(t)
	work, state, _ := dirs(t)
	t.Setenv("LD_PRELOAD", "/nonexistent.so")
	t.Setenv("BASH_ENV", "/nonexistent")
	out, err := run(t, Command{Command: `echo "[$LD_PRELOAD][$BASH_ENV]"`, Dir: work, StateDir: state})
	if err != nil || strings.TrimSpace(string(out)) != "[][]" {
		t.Fatalf("out %q, err %v", out, err)
	}
}

func TestAStateThatIsNoDirectoryIsRefused(t *testing.T) {
	need(t)
	work, _, _ := dirs(t)
	if _, err := run(t, Command{Command: "true", Dir: work, StateDir: filepath.Join(work, "missing")}); err == nil {
		t.Fatal("a missing state directory must be refused")
	}
}

// 🚨 Landlock does not cover metadata. The seccomp filter refuses a change of
// a file's mode, times or owner outside the state directory, and the file
// keeps what it had.
func TestACommandCannotChangeMetadataOutsideItsState(t *testing.T) {
	need(t)
	if runtime() != "linux" {
		t.Skip("the seccomp filter is Linux's")
	}
	work, state, outside := dirs(t)
	victim := filepath.Join(outside, "victim.txt")
	if err := os.WriteFile(victim, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(victim)
	if err != nil {
		t.Fatal(err)
	}
	for name, cmd := range map[string]string{
		"a chmod": "chmod 0644 " + victim,
		"a touch": "touch -m -d 2001-01-01 " + victim,
		"a chown": "chown $(id -u):$(id -g) " + victim,
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := run(t, Command{Command: cmd, Dir: work, StateDir: state}); err == nil {
				t.Fatalf("%q changed metadata outside the state directory and succeeded", cmd)
			}
		})
	}
	after, err := os.Stat(victim)
	if err != nil {
		t.Fatal(err)
	}
	if after.Mode() != before.Mode() || !after.ModTime().Equal(before.ModTime()) {
		t.Fatalf("the file's metadata changed: %v %v -> %v %v", before.Mode(), before.ModTime(), after.Mode(), after.ModTime())
	}
}

// The tmp directory starts empty at each run.
func TestTheTmpDirectoryStartsEmpty(t *testing.T) {
	need(t)
	work, state, _ := dirs(t)
	if _, err := run(t, Command{Command: `echo x > "$TMPDIR/left"`, Dir: work, StateDir: state}); err != nil {
		t.Fatal(err)
	}
	out, err := run(t, Command{Command: `ls -A "$TMPDIR"`, Dir: work, StateDir: state})
	if err != nil || strings.TrimSpace(string(out)) != "" {
		t.Fatalf("the tmp directory kept %q: %v", out, err)
	}
}

// 🚨 A binary that never called MaybeChild runs no watcher, because its own
// main would take the child's arguments with no rule set.
func TestABinaryWithNoChildEntryRunsNoWatcher(t *testing.T) {
	if runtime() != "linux" {
		t.Skip("only Linux starts the binary again")
	}
	hooked = false
	t.Cleanup(func() { hooked = true })
	if ok, why := Available(); ok || !strings.Contains(why, "MaybeChild") {
		t.Fatalf("Available must refuse: %v %q", ok, why)
	}
	work, state, _ := dirs(t)
	if _, err := run(t, Command{Command: "true", Dir: work, StateDir: state}); err == nil || !strings.Contains(err.Error(), "MaybeChild") {
		t.Fatalf("Run must refuse: %v", err)
	}
}

// ioUringHelper is set in the environment of the test binary that a command
// starts again, so the binary tries io_uring and reports the result.
const ioUringHelper = "WATCHEXEC_TEST_IO_URING"

// 🚨 io_uring changes metadata with no call that the filter sees, so the
// filter refuses io_uring itself. The command runs this test binary, and the
// binary tries io_uring_setup inside the confinement.
func TestACommandCannotUseIoUring(t *testing.T) {
	need(t)
	if runtime() != "linux" {
		t.Skip("the seccomp filter is Linux's")
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	work, state, _ := dirs(t)
	t.Setenv(ioUringHelper, "1")
	out, err := run(t, Command{Command: self + " -test.run=^TestIoUringHelper$", Dir: work, StateDir: state})
	if err != nil {
		t.Fatalf("the helper did not run: %v %q", err, out)
	}
	if !strings.Contains(string(out), "io_uring_setup: operation not permitted") {
		t.Fatalf("io_uring must be refused with EPERM, got %q", out)
	}
}

// TestIoUringHelper runs only inside the command of TestACommandCannotUseIoUring.
func TestIoUringHelper(t *testing.T) {
	if os.Getenv(ioUringHelper) == "" {
		t.Skip("a helper for TestACommandCannotUseIoUring")
	}
	ioUringTry()
}

// 🚨 chattr changes a regular file's inode flags through an ioctl, and
// Landlock's device right does not cover it. The filter refuses the request.
func TestACommandCannotChangeInodeFlags(t *testing.T) {
	need(t)
	if runtime() != "linux" {
		t.Skip("the seccomp filter is Linux's")
	}
	if _, err := exec.LookPath("chattr"); err != nil {
		t.Skip("no chattr binary")
	}
	work, state, outside := dirs(t)
	victim := filepath.Join(outside, "victim.txt")
	if err := os.WriteFile(victim, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	// The positive control: the flag sets outside the confinement. tmpfs and
	// some others refuse every flag, and the test would prove nothing there.
	if out, err := exec.Command("chattr", "+d", victim).CombinedOutput(); err != nil || !hasNodump(t, victim) {
		t.Skipf("this filesystem takes no inode flag: %v %s", err, out)
	}
	if out, err := exec.Command("chattr", "-d", victim).CombinedOutput(); err != nil || hasNodump(t, victim) {
		t.Fatalf("chattr -d: %v %s", err, out)
	}
	// ⚠️ busybox's chattr exits 0 when its ioctl fails, so the test reads
	// the flag and not the exit status.
	_, _ = run(t, Command{Command: "chattr +d " + victim, Dir: work, StateDir: state})
	if hasNodump(t, victim) {
		t.Fatal("chattr set a flag on a file outside the state directory")
	}
}

// hasNodump reports whether the file carries the nodump flag, as lsattr
// prints it: a column of flag letters before the name.
func hasNodump(t *testing.T, path string) bool {
	t.Helper()
	out, err := exec.Command("lsattr", path).Output()
	if err != nil {
		t.Skipf("lsattr does not read the flags: %v", err)
	}
	f := strings.Fields(string(out))
	return len(f) > 0 && strings.Contains(f[0], "d")
}

// selfDeleteHelper is set in the environment of a copy of this test binary.
// The copy removes its own file, and then runs a command.
const selfDeleteHelper = "WATCHEXEC_TEST_SELF_DELETE"

// 🚨 The child is this process's own file, and not the path it was started
// from. An update in place can put another binary at the path. A copy of the
// test binary removes itself, and its watcher still runs, confined.
func TestTheChildIsTheRunningBinaryAndNotItsPath(t *testing.T) {
	need(t)
	if runtime() != "linux" {
		t.Skip("only Linux starts the binary again")
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	work, state, outside := dirs(t)
	cp := filepath.Join(outside, "copy.test")
	if err := os.WriteFile(cp, raw, 0o700); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(cp, "-test.run=^TestSelfDeleteHelper$", "-test.v")
	cmd.Env = append(os.Environ(), selfDeleteHelper+"="+work+"|"+state+"|"+filepath.Join(outside, "x"))
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("the copy failed: %v\n%s", err, out)
	}
	for _, want := range []string{"run: ok", "write outside: refused"} {
		if !strings.Contains(string(out), want) {
			t.Fatalf("want %q in\n%s", want, out)
		}
	}
	if _, err := os.Stat(cp); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the copy did not remove itself: %v", err)
	}
}

// TestSelfDeleteHelper runs only in the copy that
// TestTheChildIsTheRunningBinaryAndNotItsPath starts.
func TestSelfDeleteHelper(t *testing.T) {
	v := os.Getenv(selfDeleteHelper)
	if v == "" {
		t.Skip("a helper for TestTheChildIsTheRunningBinaryAndNotItsPath")
	}
	parts := strings.Split(v, "|")
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(self); err != nil {
		t.Fatal(err)
	}
	out, err := Run(context.Background(), Command{Command: "echo ok", Dir: parts[0], StateDir: parts[1], Timeout: 30 * time.Second})
	fmt.Printf("run: %s %v\n", strings.TrimSpace(string(out)), err)
	if _, err := Run(context.Background(), Command{Command: "echo x > " + parts[2], Dir: parts[0], StateDir: parts[1], Timeout: 30 * time.Second}); err != nil {
		fmt.Println("write outside: refused")
	}
}
