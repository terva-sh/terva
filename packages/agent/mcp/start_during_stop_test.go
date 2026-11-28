//go:build !windows

package mcp

import (
	"context"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"terva.sh/terva/packages/agent/internal/procgroup/procgrouptest"
	"terva.sh/terva/packages/testsupport"
)

// TestStopAllEndsAStartOneInItsHandshake holds a StartOne inside its handshake
// while StopAll runs. StopAll has no client to stop yet. The server never
// answers, so only StopAll can end the start, and the server must not outlive
// the manager or join it afterwards. The caller's context has no deadline,
// like the workspace's live toggle.
func TestStopAllEndsAStartOneInItsHandshake(t *testing.T) {
	dir := testsupport.TempDir(t)
	// The server records its pid and ignores its stdin.
	script := "echo \"$$\" > server.pid\nwhile :; do sleep 0.05; done\n"
	path := filepath.Join(dir, "server.sh")
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	sc := ServerConfig{Command: "/bin/sh", Args: []string{path}}

	m := StartAll(context.Background(), nil, dir, nil)
	t.Cleanup(m.StopAll)
	started := make(chan error, 1)
	go func() { started <- m.StartOne(context.Background(), "late", sc, nil) }()

	pid := waitForChildPID(t, filepath.Join(dir, "server.pid"))
	t.Cleanup(func() {
		if !procgrouptest.Gone(pid) {
			_ = syscall.Kill(pid, syscall.SIGKILL) // don't litter the test host
		}
	})
	m.StopAll()
	// The start's own call timeout is 60s. Only the abort ends it sooner.
	select {
	case err := <-started:
		if err == nil {
			t.Error("StartOne reported success on a manager that StopAll had shut down")
		}
	case <-time.After(stopAllDeadline + 5*time.Second):
		t.Fatal("StopAll did not end the StartOne in its handshake")
	}

	if st := m.Status(); len(st) != 0 {
		t.Errorf("a server started during StopAll stayed registered: %+v", st)
	}
	// StopAll waits for the start, so the poll only absorbs the reap.
	deadline := time.Now().Add(3 * time.Second)
	for !procgrouptest.Gone(pid) {
		if time.Now().After(deadline) {
			t.Fatalf("server pid %d still ran after StopAll and StartOne both returned", pid)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// TestStartOneAfterStopAllRefuses: a stopped manager starts nothing. A server
// that started then would have no StopAll left to stop it.
func TestStartOneAfterStopAllRefuses(t *testing.T) {
	dir := testsupport.TempDir(t)
	// The server marks its spawn and ignores its stdin. A spawned server
	// therefore holds StartOne through the stdio close grace, and the mark is
	// on disk before StartOne returns.
	script := ": > spawned\nwhile :; do sleep 0.05; done\n"
	path := filepath.Join(dir, "server.sh")
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	m := StartAll(context.Background(), nil, dir, nil)
	m.StopAll()
	if err := m.StartOne(context.Background(), "late", ServerConfig{Command: "/bin/sh", Args: []string{path}}, nil); err == nil {
		t.Error("StartOne succeeded after StopAll")
	}
	if _, err := os.Stat(filepath.Join(dir, "spawned")); err == nil {
		t.Error("StartOne after StopAll spawned the server")
	}
	if st := m.Status(); len(st) != 0 {
		m.StopAll()
		t.Errorf("StartOne after StopAll registered a server: %+v", st)
	}
}
