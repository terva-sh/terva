//go:build !linux && !darwin

package watchexec

import (
	"context"
	"errors"
	"os"
	"os/exec"
	goruntime "runtime"
)

func runtime() string { return goruntime.GOOS }

func available() (bool, string) {
	return false, "a watcher runs only on Linux with Landlock and on macOS, because nothing on " + goruntime.GOOS + " keeps its command from writing to the disk"
}

func command(context.Context, Command) (*exec.Cmd, error) {
	return nil, errors.New("no watcher runs on " + goruntime.GOOS)
}

func group(*exec.Cmd) {}

func killGroup(*exec.Cmd) error { return nil }

func awaitExit(*exec.Cmd) bool { return false }

func childMain(string, string) { os.Exit(126) }
