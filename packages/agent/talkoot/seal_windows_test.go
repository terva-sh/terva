//go:build windows

package talkoot

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"terva.sh/terva/packages/testsupport"
)

// 🚨 The failure of the public ci on v0.142.2. A reader held the room head
// open, the rename of the next head was refused with "Access is denied", and
// the append it sealed failed: a routine started no run. The head must now
// land once the reader is done.
func TestTheHeadWaitsForAReaderOfTheOldHead(t *testing.T) {
	dir := testsupport.TempDir(t)
	if err := CreateRoom(dir); err != nil {
		t.Fatal(err)
	}
	k, _, err := loadKey(dir)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, HeadFile)
	reader, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	closed := false
	defer func() {
		if !closed {
			_ = reader.Close()
		}
	}()

	// The control: this system refuses a rename over the head while the
	// reader is open. Without it the test would pass on a system that has no
	// refusal to wait for.
	other := filepath.Join(dir, "other.head")
	if err := os.WriteFile(other, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(other, path); err == nil {
		t.Skip("this system renames over a file that a reader holds open")
	}

	held := 150 * time.Millisecond
	done := make(chan struct{})
	go func() {
		defer close(done)
		time.Sleep(held)
		_ = reader.Close()
	}()
	start := time.Now()
	err = writeHead(dir, k, 1, "last")
	took := time.Since(start)
	<-done
	closed = true
	if err != nil {
		t.Fatalf("the head write failed while a reader held the old head: %v", err)
	}
	if took < held/2 {
		t.Fatalf("the head write returned after %s, before the reader was done at %s", took, held)
	}
	h, reason := readHead(dir, k)
	if reason != "" {
		t.Fatalf("the new head does not read: %s", reason)
	}
	if h.Count != 1 || h.Last != "last" {
		t.Fatalf("the head holds count %d, last %q; want 1, %q", h.Count, h.Last, "last")
	}
	if _, err := os.Stat(filepath.Join(dir, HeadTempFile)); !os.IsNotExist(err) {
		t.Fatalf("the temporary head is still there: %v", err)
	}
}
