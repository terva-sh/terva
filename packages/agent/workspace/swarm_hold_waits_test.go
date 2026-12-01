package workspace

import (
	"strings"
	"testing"
	"time"
)

// TKT-01M8HVVTN: on brokkr the coordinator read three completion reports and
// still could not say what the hold waited for. The hold now names each open
// entry with the age of its last event, after the unchanged prohibition.
func TestSwarmHoldNamesTheEntriesItWaitsFor(t *testing.T) {
	start, release := make(chan struct{}), make(chan struct{})
	defer close(release)
	s, _, f, clock := stallSession(t, start, release, nil)

	done, doneEntry := spawnTracked(t, s, f, "finishes")
	silent, _ := spawnTracked(t, s, f, "silent")
	close(start)
	waitUntil(t, "the finished entry closes", func() bool { return entryDone(s, doneEntry) })
	waitUntil(t, "the grep opens", func() bool { return len(silent.OpenTools()) == 1 })

	// The clock starts before the child's last event, so it is set from that
	// event. A plain Add would leave the age a hair under 45m, and whole
	// minutes round it down.
	_, _, last := silent.Progress()
	clock.Store(last.Add(45 * time.Minute).UnixNano())
	open, hold := s.swarmGuardHoldOpen()
	if !hold {
		t.Fatal("the hold did not fire with an open entry")
	}
	msg := swarmHoldMessage(open, s.swarmNow())

	if !strings.HasPrefix(msg, swarmHoldTag+" "+swarmHoldBody) {
		t.Fatalf("the tag and the unchanged body must open the hold:\n%s", msg)
	}
	list := msg[len(swarmHoldTag+" "+swarmHoldBody):]
	if !strings.Contains(list, "agent "+silent.ID+": last event 45m ago") {
		t.Errorf("the hold does not name the open entry with its age:\n%s", list)
	}
	if !strings.Contains(list, "Activity: tool: grep") {
		t.Errorf("the hold does not carry the open entry's activity:\n%s", list)
	}
	if strings.Contains(list, done.ID) {
		t.Errorf("the hold names the finished entry %s:\n%s", done.ID, list)
	}

	// The hold still fires once per batch.
	if _, again := s.swarmGuardHoldOpen(); again {
		t.Fatal("the hold fired a second time for the same batch")
	}
}

// An entry with no activity gets the short line, and no entry gets no list,
// so the hold reads as it did before the change.
func TestSwarmHoldWaitBlockShapes(t *testing.T) {
	if got := swarmHoldWaitBlock(nil, time.Now()); got != "" {
		t.Fatalf("no entries gave a block: %q", got)
	}
	if got := swarmHoldMessage(nil, time.Now()); got != swarmWaitGateMessage() {
		t.Fatalf("a hold with no entries changed its text:\n%s", got)
	}
}
