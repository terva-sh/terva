package watchexec

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
)

func runtime() string { return "darwin" }

const sandboxExec = "/usr/bin/sandbox-exec"

func available() (bool, string) {
	if _, err := os.Stat(sandboxExec); err != nil {
		return false, "a watcher needs " + sandboxExec + ", and this Mac does not have it"
	}
	return true, ""
}

// profile is the sandbox rule: every write refused, except beneath state and
// to /dev/null. The network and every read stay open.
func profile(state string) string {
	// The kernel matches the real path. /var is a link to /private/var, and
	// a rule on the link would match nothing.
	if real, err := filepath.EvalSymlinks(state); err == nil {
		state = real
	}
	q := strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(state)
	return fmt.Sprintf(`(version 1)
(allow default)
(deny file-write*)
(allow file-write* (subpath "%s"))
(allow file-write* (literal "/dev/null"))
`, q)
}

func command(ctx context.Context, c Command) (*exec.Cmd, error) {
	return exec.CommandContext(ctx, sandboxExec, "-p", profile(c.StateDir), "/bin/sh", "-c", c.Command), nil
}

func group(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return killGroup(cmd) }
}

// awaitExit does not wait on macOS, which has no WNOWAIT, so Run reaps the
// shell before it kills the group. That kill can reach a group that took the
// id after the reap.
func awaitExit(*exec.Cmd) bool { return false }

func killGroup(cmd *exec.Cmd) error {
	if cmd.Process == nil {
		return nil
	}
	return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
}

// childMain is never reached on macOS: sandbox-exec starts the shell.
func childMain(string, string) { os.Exit(126) }
