package swarm

// The run lock: which process may change an agent's record.
//
// Every terva process loads the same swarm root, so two of them can hold the
// same agent in memory at once. The status each one sees is its own: an agent
// running in one process is "detached" in every other, and detached counts as
// terminal. Without a lock, a second process could archive or remove an agent
// that the first one is running, or resume one the first is archiving.
//
// The lock is a filelock on <root>/locks/<id>.lock. The process that runs an
// agent holds it from just before the runner starts until the runner returns.
// Archive and Remove take it before they touch the record. The OS releases it
// when its holder dies, so a crash never wedges an agent.
//
// 🔑 The lock lives under locks/, beside agents/ and never inside an agent's
// state directory. Archive deletes that directory while it holds the lock,
// which Windows refuses for an open file. And a lock file is never deleted: if
// one process unlinks it while another opens it, the two lock different inodes
// and both believe they hold it. A lock file is zero bytes, one per agent.

import (
	"errors"
	"fmt"
	"path/filepath"

	"terva.sh/terva/packages/filelock"
)

// locksDirName is the lock directory under the swarm root. A sibling of agents/,
// so Reload, which reads agents/*/meta.json, never walks it.
const locksDirName = "locks"

// ErrAgentHeld reports that another holder has the agent's run lock: the agent
// runs, or is being archived or removed, in this terva process or another. The
// holder can be this process's own background sweep, so the text names both.
var ErrAgentHeld = errors.New("it is running, or being archived or removed, in this or another terva process")

// disableRunLock turns the run lock off. Only the race test sets it, in both of
// its processes, to prove that the test detects the race the lock prevents.
var disableRunLock bool

func (f *Swarm) runLockPath(id string) string {
	return filepath.Join(f.cfg.Root, locksDirName, id+".lock")
}

// takeRunLock takes the agent's run lock without waiting. A lock somebody else
// holds returns an error that wraps ErrAgentHeld. A nil lock with a nil error
// means the lock is off (the race test's control only).
func (f *Swarm) takeRunLock(id string) (*filelock.Lock, error) {
	if disableRunLock {
		return nil, nil
	}
	l, ok, err := filelock.TryAcquire(f.runLockPath(id))
	if err != nil {
		return nil, fmt.Errorf("swarm: run lock for agent %s: %w", id, err)
	}
	if !ok {
		return nil, fmt.Errorf("swarm: agent %s: %w", id, ErrAgentHeld)
	}
	return l, nil
}

// setRunLock hands a taken lock to the agent, which releases it when its runner
// returns (see Swarm.run).
func (a *Agent) setRunLock(l *filelock.Lock) {
	a.mu.Lock()
	a.runLock = l
	a.mu.Unlock()
}

// releaseRunLock drops the agent's run lock. Safe to call twice, and on an
// agent that never held one.
func (a *Agent) releaseRunLock() {
	a.mu.Lock()
	l := a.runLock
	a.runLock = nil
	a.mu.Unlock()
	l.Release()
}
