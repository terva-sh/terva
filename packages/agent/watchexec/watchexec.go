// Package watchexec runs a watcher's command with the disk read-only, except
// for one state directory (decision 0029 rule 6, TKT-01M7N389B).
//
// The operating system holds the line, and terva holds none of it. On Linux
// the binary starts itself again, takes a Landlock rule set and a seccomp
// filter in that child, and then starts the shell. Landlock holds a file's
// contents and names, and the filter holds its mode, owner, times and
// extended attributes. On macOS the shell starts under sandbox-exec with the
// same rule. Every other platform runs no watcher, and [Available] says why.
//
// 🚨 Read-only describes the files alone. The network and local sockets stay
// open, because a watcher such as `tea` or `just forge-runs` reads a server.
// A command can still ask another program to change something, a forge or
// the daemon itself, and a command can read any file that the person can
// read. The person's approval of the
// command is what bounds both.
//
// This is the first step of roadmap item B1, for this one child process. The
// bash tool does not run under it.
package watchexec

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"terva.sh/terva/packages/agent/procenv"
)

// Command is one run of a watcher's command.
type Command struct {
	// Command is the shell text, exactly as the person approved it.
	Command string
	// Dir is the directory that the command starts in.
	Dir string
	// StateDir is the one directory that the command may write to. It must
	// exist. Run makes a tmp directory inside it, and TMPDIR names it.
	StateDir string
	// Timeout bounds the run. Zero leaves the context as the one bound.
	Timeout time.Duration
	// MaxOutput is the count of bytes of standard output that the caller
	// reads. Run keeps one byte more, so the caller can see an output above
	// the limit. Zero keeps all of it.
	MaxOutput int
}

// childArg is the first argument of the re-started binary on Linux. Nothing
// else gives it, so a binary that sees it is the watcher's child.
const childArg = "__terva-watch-child"

// stderrKeep is the count of bytes of standard error that a failure quotes.
const stderrKeep = 4 << 10

// hooked is set when MaybeChild ran in this process and found no child.
//
// 🚨 On Linux the child is this binary. A binary that never calls MaybeChild
// would run its own main with the child's arguments, and with no rule set at
// all. So Available and Run refuse in such a binary: a missing call fails
// closed, in an embedder and in a test binary alike.
var hooked bool

// MaybeChild turns this process into a watcher's child when the arguments
// say so, and does not return then. Call it first in main, and first in the
// TestMain of a package whose tests run a real watcher.
func MaybeChild() {
	hooked = true
	if len(os.Args) >= 4 && os.Args[1] == childArg {
		childMain(os.Args[2], os.Args[3])
	}
}

var (
	availOnce sync.Once
	availOK   bool
	availWhy  string
)

// Available reports whether this host can run a watcher's command. When it
// cannot, why says so in one sentence for a person.
//
// ⚠️ Call it after main started. A package's init runs before main calls
// MaybeChild, and it would read a binary with no child entry.
func Available() (ok bool, why string) {
	if !hooked && runtime() == "linux" {
		return false, "this terva binary does not start a watcher's child, because its main does not call watchexec.MaybeChild"
	}
	availOnce.Do(func() { availOK, availWhy = available() })
	return availOK, availWhy
}

// Run runs c and returns its standard output. An error is a command that
// failed, ran past its time, or could not start under the confinement.
func Run(ctx context.Context, c Command) ([]byte, error) {
	if ok, why := Available(); !ok {
		return nil, errors.New(why)
	}
	if strings.TrimSpace(c.Command) == "" {
		return nil, errors.New("the command is empty")
	}
	if !filepath.IsAbs(c.StateDir) {
		return nil, fmt.Errorf("the state directory %q is not an absolute path", c.StateDir)
	}
	if fi, err := os.Stat(c.StateDir); err != nil || !fi.IsDir() {
		return nil, fmt.Errorf("the state directory %q is not a directory", c.StateDir)
	}
	// 🔑 The tmp directory starts empty at each run, so what one run left
	// there does not grow from check to check.
	tmp := filepath.Join(c.StateDir, "tmp")
	if err := os.RemoveAll(tmp); err != nil {
		return nil, fmt.Errorf("the tmp directory does not clear: %w", err)
	}
	if err := os.MkdirAll(tmp, 0o700); err != nil {
		return nil, fmt.Errorf("the tmp directory does not open: %w", err)
	}
	if c.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, c.Timeout)
		defer cancel()
	}
	cmd, err := command(ctx, c)
	if err != nil {
		return nil, err
	}
	cmd.Dir = c.Dir
	cmd.Env = append(procenv.Inherited(), "TMPDIR="+tmp)
	cmd.Stdin = nil
	out := &capped{max: c.MaxOutput + 1, unlimited: c.MaxOutput <= 0}
	errOut := &tail{max: stderrKeep}
	cmd.Stdout, cmd.Stderr = out, errOut
	// 🔑 A process that the command left behind can hold the pipes open. The
	// wait then ends this long after the kill, and not when that process does.
	cmd.WaitDelay = 2 * time.Second
	group(cmd)
	if err = cmd.Start(); err == nil {
		// 🚨 A process that the command put in the background lives on after
		// the shell exits. It goes with the check, whatever the result.
		//
		// Where the platform can wait without a reap, the kill comes before
		// the reap, while the group id is still the command's. Elsewhere the
		// reap comes first. A kill before the shell exits would kill the
		// command itself.
		if awaitExit(cmd) {
			_ = killGroup(cmd)
			err = cmd.Wait()
		} else {
			err = cmd.Wait()
			_ = killGroup(cmd)
		}
	}
	switch {
	case ctx.Err() == context.DeadlineExceeded:
		return out.Bytes(), fmt.Errorf("the command ran longer than its limit%s", quote(errOut))
	case ctx.Err() != nil:
		return out.Bytes(), ctx.Err()
	case err != nil:
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return out.Bytes(), fmt.Errorf("the command exited with status %d%s", ee.ExitCode(), quote(errOut))
		}
		return out.Bytes(), fmt.Errorf("the command did not run: %w", err)
	}
	return out.Bytes(), nil
}

// quote is the last line of what the command wrote to standard error, as a
// clause of an error message.
func quote(t *tail) string {
	s := strings.TrimSpace(t.String())
	if s == "" {
		return ""
	}
	if i := strings.LastIndexByte(s, '\n'); i >= 0 {
		s = s[i+1:]
	}
	if len(s) > 200 {
		s = s[:200] + "…"
	}
	return ": " + s
}

// capped keeps the first max bytes and drops the rest. It never fails a
// write, so a command that prints too much is not killed by a broken pipe.
type capped struct {
	buf       bytes.Buffer
	max       int
	unlimited bool
}

func (c *capped) Write(p []byte) (int, error) {
	if c.unlimited {
		return c.buf.Write(p)
	}
	if room := c.max - c.buf.Len(); room > 0 {
		c.buf.Write(p[:min(room, len(p))])
	}
	return len(p), nil
}

func (c *capped) Bytes() []byte { return c.buf.Bytes() }

// tail keeps the last max bytes.
type tail struct {
	buf []byte
	max int
}

func (t *tail) Write(p []byte) (int, error) {
	t.buf = append(t.buf, p...)
	if len(t.buf) > t.max {
		t.buf = t.buf[len(t.buf)-t.max:]
	}
	return len(p), nil
}

func (t *tail) String() string { return string(t.buf) }
