package session

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"terva.sh/terva/packages/provider"
	"terva.sh/terva/packages/testsupport"
)

// The goal tenant round-trips opaque bytes and leaves the draft alone.
func TestTheGoalTenantKeepsTheDraft(t *testing.T) {
	path := statePath(t)
	state := LoadSessionState(path)
	if err := state.SetComposer(ComposerDraft{Text: "half a thought"}); err != nil {
		t.Fatal(err)
	}
	state.SetGoal(json.RawMessage(`{"objective":"pass","state":"running"}`))
	if err := SaveSessionState(path, state); err != nil {
		t.Fatal(err)
	}
	state = LoadSessionState(path)
	b, ok := state.Goal()
	if !ok || !strings.Contains(string(b), `"objective":"pass"`) {
		t.Fatalf("goal read back as %s (present=%v)", b, ok)
	}
	if d, ok := state.Composer(); !ok || d.Text != "half a thought" {
		t.Fatal("the goal's write lost the draft")
	}
	state.SetGoal(nil)
	if err := SaveSessionState(path, state); err != nil {
		t.Fatal(err)
	}
	if _, ok := LoadSessionState(path).Goal(); ok {
		t.Fatal("a cleared goal read back as present")
	}
}

// A goal row lands in the session file and the loader skips it, so the
// rebuilt transcript is unchanged.
func TestAGoalRowIsWrittenAndSkippedOnLoad(t *testing.T) {
	tmp := testsupport.TempDir(t)
	sess, err := NewSession(tmp, tmp, "p", "m", "test")
	if err != nil {
		t.Fatal(err)
	}
	if err := sess.AppendMessage(provider.Message{Role: provider.RoleUser, Content: []provider.Content{provider.TextBlock{Text: "hi"}}}); err != nil {
		t.Fatal(err)
	}
	if err := sess.AppendGoal(GoalRecord{Event: "rung", Attempt: 2, Rung: 2}); err != nil {
		t.Fatal(err)
	}
	path := sess.Path
	sess.Close()

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"type":"goal"`) || !strings.Contains(string(raw), `"rung":2`) {
		t.Fatalf("session file has no goal row:\n%s", raw)
	}
	reopened, msgs, err := OpenSession(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if len(msgs) != 1 {
		t.Fatalf("reload rebuilt %d messages, want 1", len(msgs))
	}
}
