package swarm

import (
	"os"
	"runtime"
	"testing"
)

// growLog makes a's event log n bytes long. Truncate leaves a sparse file,
// so a 65 MiB log costs no disk.
func growLog(t *testing.T, a *Agent, n int64) {
	t.Helper()
	if err := os.Truncate(a.EventLogPath, n); err != nil {
		t.Fatal(err)
	}
}

// LargeLogs lists only the logs above the limit, in creation order, and a
// log exactly at the limit is not large.
func TestLargeLogsListsTheLogsAboveTheLimit(t *testing.T) {
	f := archiveSwarm(t)
	small := spawnStopped(t, f, "small")
	big := spawnStopped(t, f, "big")
	edge := spawnStopped(t, f, "edge")
	bigger := spawnStopped(t, f, "bigger")
	growLog(t, big, LargeLogBytes+1)
	growLog(t, edge, LargeLogBytes)
	growLog(t, bigger, 3*LargeLogBytes)

	got := f.LargeLogs()
	if len(got) != 2 || got[0].ID != big.ID || got[1].ID != bigger.ID {
		t.Fatalf("LargeLogs = %+v; want %s then %s", got, big.ID, bigger.ID)
	}
	if got[0].Task != "big" || got[0].Bytes != LargeLogBytes+1 || got[1].Bytes != 3*LargeLogBytes {
		t.Errorf("LargeLogs = %+v; want the tasks and sizes of the two large logs", got)
	}
	_ = small
}

// The check reads no log: a log the test process cannot read is still
// listed, because os.Stat needs no read permission on the file.
func TestLargeLogsReadsNoLog(t *testing.T) {
	if runtime.GOOS == "windows" || os.Getuid() == 0 {
		t.Skip("a chmod-based unreadable file needs non-root unix")
	}
	f := archiveSwarm(t)
	a := spawnStopped(t, f, "locked")
	growLog(t, a, LargeLogBytes+1)
	if err := os.Chmod(a.EventLogPath, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(a.EventLogPath, 0o600) })
	// The control: the log really cannot be read.
	if _, err := os.ReadFile(a.EventLogPath); err == nil {
		t.Fatal("the locked log is readable, so this test proves nothing")
	}

	got := f.LargeLogs()
	if len(got) != 1 || got[0].ID != a.ID || got[0].Bytes != LargeLogBytes+1 {
		t.Fatalf("LargeLogs = %+v; want the locked log listed with its size", got)
	}
}
