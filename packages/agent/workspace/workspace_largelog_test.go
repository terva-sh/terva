package workspace

import (
	"strings"
	"testing"

	"terva.sh/terva/packages/agent/swarm"
)

func TestLargeLogNoticeNamesOneLog(t *testing.T) {
	got := largeLogNotice([]swarm.LargeLog{{ID: "fix-auth-1a2b", Task: "fix the auth flow", Bytes: 70 << 20}})
	for _, want := range []string{"fix-auth-1a2b", `"fix the auth flow"`, "70 MiB", "/swarm archive fix-auth-1a2b"} {
		if !strings.Contains(got, want) {
			t.Errorf("the notice %q does not contain %q", got, want)
		}
	}
	if strings.Contains(got, "\n") {
		t.Errorf("the notice %q is more than one line", got)
	}
}

// Several logs give one notice with a count, and it names the largest.
func TestLargeLogNoticeCountsSeveralLogs(t *testing.T) {
	got := largeLogNotice([]swarm.LargeLog{
		{ID: "a", Task: "first", Bytes: 65 << 20},
		{ID: "b", Task: strings.Repeat("long task ", 20), Bytes: 5 << 30},
		{ID: "c", Task: "third", Bytes: 80 << 20},
	})
	for _, want := range []string{"3 sub-agent event logs", "64 MiB", "b (", "5.0 GiB", "/swarm archive <id>"} {
		if !strings.Contains(got, want) {
			t.Errorf("the notice %q does not contain %q", got, want)
		}
	}
	if strings.Contains(got, "first") || strings.Contains(got, "third") || strings.Contains(got, "\n") {
		t.Errorf("the notice %q should name only the largest log, on one line", got)
	}
	if strings.Count(got, "long task") > 5 {
		t.Errorf("the notice %q quotes the whole long task", got)
	}
}

func TestLargeLogNoticeIsEmptyWithNoLargeLog(t *testing.T) {
	if got := largeLogNotice(nil); got != "" {
		t.Errorf("largeLogNotice(nil) = %q; want empty", got)
	}
	var w *Workspace = &Workspace{}
	if got := w.LargeLogNotice(); got != "" {
		t.Errorf("a workspace with no swarm gave %q", got)
	}
}
