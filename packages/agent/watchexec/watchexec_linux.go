package watchexec

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	goruntime "runtime"
	"syscall"
	"unsafe"

	"golang.org/x/sys/unix"
)

func runtime() string { return "linux" }

// minABI is the oldest Landlock version that can hold the line. Version 3
// added the truncate right. Without it, truncate(2) empties any file that the
// person can write.
const minABI = 3

// rulesetAttr is the kernel's struct landlock_ruleset_attr up to the scoped
// field (version 6). A kernel that knows fewer fields accepts the larger size
// while the fields it does not know are zero.
type rulesetAttr struct {
	fs, net, scoped uint64
}

// landlockABI returns the kernel's Landlock version, or 0 when it has none.
func landlockABI() int {
	v, _, errno := unix.Syscall(unix.SYS_LANDLOCK_CREATE_RULESET, 0, 0, unix.LANDLOCK_CREATE_RULESET_VERSION)
	if errno != 0 {
		return 0
	}
	return int(v)
}

func available() (bool, string) {
	abi := landlockABI()
	switch {
	case abi == 0:
		return false, "a watcher needs Landlock, and this Linux kernel has it off or does not have it"
	case abi < minABI:
		return false, fmt.Sprintf("a watcher needs Landlock version %d (Linux 6.2), and this kernel has version %d", minABI, abi)
	case !seccompArc:
		return false, "a watcher needs a list of the calls that change a file's metadata, and terva has none for " + goruntime.GOARCH
	}
	if _, err := os.Stat(selfExe); err != nil {
		return false, "a watcher starts terva again through " + selfExe + ", and it does not read here"
	}
	return true, ""
}

// writeAccess is every right that changes the disk, for the kernel's version.
func writeAccess(abi int) uint64 {
	a := uint64(unix.LANDLOCK_ACCESS_FS_WRITE_FILE |
		unix.LANDLOCK_ACCESS_FS_REMOVE_DIR |
		unix.LANDLOCK_ACCESS_FS_REMOVE_FILE |
		unix.LANDLOCK_ACCESS_FS_MAKE_CHAR |
		unix.LANDLOCK_ACCESS_FS_MAKE_DIR |
		unix.LANDLOCK_ACCESS_FS_MAKE_REG |
		unix.LANDLOCK_ACCESS_FS_MAKE_SOCK |
		unix.LANDLOCK_ACCESS_FS_MAKE_FIFO |
		unix.LANDLOCK_ACCESS_FS_MAKE_BLOCK |
		unix.LANDLOCK_ACCESS_FS_MAKE_SYM)
	if abi >= 2 {
		a |= unix.LANDLOCK_ACCESS_FS_REFER
	}
	if abi >= 3 {
		a |= unix.LANDLOCK_ACCESS_FS_TRUNCATE
	}
	if abi >= 5 {
		// An ioctl on a device can change it, as a write can.
		a |= unix.LANDLOCK_ACCESS_FS_IOCTL_DEV
	}
	return a
}

// selfExe names the file of the running binary.
//
// 🚨 Not os.Executable. That is a path, and an update in place or a
// rollback can put another binary there while the daemon runs. A binary from
// before this package does not call MaybeChild, and it would run the command
// with no rule set. The kernel resolves /proc/self/exe to the file that this
// process runs, even after the path names another one.
const selfExe = "/proc/self/exe"

func command(ctx context.Context, c Command) (*exec.Cmd, error) {
	cmd := exec.CommandContext(ctx, selfExe, childArg, c.StateDir, c.Command)
	cmd.Args[0] = "terva"
	return cmd, nil
}

// group puts the command in a process group of its own, and the cancel kills
// the whole group, so a pipeline does not outlive its time.
func group(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return killGroup(cmd) }
}

// awaitExit blocks until the shell exits, leaves it unreaped, and reports
// that it waited. A zombie keeps its process group id, so a kill of the group
// after this cannot reach a group that took the id after a reap. A test puts
// a function that does not wait in its place, to run the order of macOS.
var awaitExit = func(cmd *exec.Cmd) bool {
	var info unix.Siginfo
	for {
		err := unix.Waitid(unix.P_PID, cmd.Process.Pid, &info, unix.WEXITED|unix.WNOWAIT, nil)
		if err != unix.EINTR {
			return err == nil
		}
	}
}

// killGroup kills every process that is left in the command's group.
func killGroup(cmd *exec.Cmd) error {
	if cmd.Process == nil {
		return nil
	}
	return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
}

// childMain confines this process and replaces it with the shell. It never
// returns.
//
// 🚨 A child that cannot confine itself runs nothing. It exits with 126, so
// the parent sees a failed command and the watcher pauses.
func childMain(state, text string) {
	// 🔑 Landlock, no_new_privs and execve all act on one thread. The lock
	// keeps the three on the same one.
	goruntime.LockOSThread()
	if err := confine(state); err != nil {
		fmt.Fprintf(os.Stderr, "terva watcher: the confinement failed, so the command does not run: %v\n", err)
		os.Exit(126)
	}
	err := syscall.Exec("/bin/sh", []string{"sh", "-c", text}, os.Environ())
	fmt.Fprintf(os.Stderr, "terva watcher: /bin/sh does not start: %v\n", err)
	os.Exit(127)
}

// confine makes the disk read-only for this thread and each process that it
// starts, except state and /dev/null. Landlock holds the contents and the
// names, and the seccomp filter holds the metadata (seccomp_linux.go).
func confine(state string) error {
	abi := landlockABI()
	if abi < minABI {
		return fmt.Errorf("the kernel's Landlock version is %d, and a watcher needs %d", abi, minABI)
	}
	write := writeAccess(abi)
	attr := rulesetAttr{fs: write}
	if abi >= 6 {
		// The command cannot signal a process outside its own domain, such
		// as the daemon.
		attr.scoped = unix.LANDLOCK_SCOPE_SIGNAL
	}
	fd, _, errno := unix.Syscall(unix.SYS_LANDLOCK_CREATE_RULESET, uintptr(unsafe.Pointer(&attr)), unsafe.Sizeof(attr), 0)
	if errno != 0 {
		return fmt.Errorf("landlock_create_ruleset: %w", errno)
	}
	defer unix.Close(int(fd))
	if err := allow(int(fd), state, write); err != nil {
		return err
	}
	// A command such as `git status 2>/dev/null` must still run.
	if err := allow(int(fd), "/dev/null", unix.LANDLOCK_ACCESS_FS_WRITE_FILE|unix.LANDLOCK_ACCESS_FS_TRUNCATE); err != nil {
		return err
	}
	if err := unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); err != nil {
		return fmt.Errorf("no_new_privs: %w", err)
	}
	if err := refuseMetadata(); err != nil {
		return err
	}
	if _, _, errno := unix.Syscall(unix.SYS_LANDLOCK_RESTRICT_SELF, fd, 0, 0); errno != 0 {
		return fmt.Errorf("landlock_restrict_self: %w", errno)
	}
	return nil
}

// allow lets the rights in access act beneath path.
func allow(ruleset int, path string, access uint64) error {
	pfd, err := unix.Open(path, unix.O_PATH|unix.O_CLOEXEC, 0)
	if err != nil {
		return fmt.Errorf("open %s: %w", path, err)
	}
	defer unix.Close(pfd)
	rule := unix.LandlockPathBeneathAttr{Allowed_access: access, Parent_fd: int32(pfd)}
	if _, _, errno := unix.Syscall6(unix.SYS_LANDLOCK_ADD_RULE, uintptr(ruleset), unix.LANDLOCK_RULE_PATH_BENEATH, uintptr(unsafe.Pointer(&rule)), 0, 0, 0); errno != 0 {
		return fmt.Errorf("landlock_add_rule %s: %w", path, errno)
	}
	return nil
}
