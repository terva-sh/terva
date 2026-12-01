package workspace

import (
	"context"

	"terva.sh/terva/packages/agent/watchexec"
	"terva.sh/terva/packages/i18n"
)

// 🔑 The operating system runs a watcher's command read-only (TKT-01M7N389B).
// The runner is set here, and watchHost decides at each firing whether this
// host can confine the command. The list of routines gives its reason.
//
// 🚨 The test is not made here. init runs before main calls
// watchexec.MaybeChild, and Available refuses a binary that has not called it.
func init() {
	watchExec = runWatchCommand
}

// watchHost reports whether this host runs a watcher's command. A test that
// puts a script in place of watchExec puts a yes here too.
var watchHost = func() bool {
	ok, _ := watchexec.Available()
	return ok
}

func runWatchCommand(ctx context.Context, c watchCommand) ([]byte, error) {
	return watchexec.Run(ctx, watchexec.Command{
		Command:   c.Command,
		Dir:       c.Dir,
		StateDir:  c.StateDir,
		Timeout:   c.Timeout,
		MaxOutput: c.MaxOutput,
	})
}

// watcherWhyNot is the problem that the list shows on a watcher in a host
// that runs no watcher command.
func watcherWhyNot() string {
	if _, why := watchexec.Available(); why != "" {
		return i18n.T("A watcher does not run on this host: %s.", why)
	}
	return i18n.T("A watcher does not run on this host.")
}
