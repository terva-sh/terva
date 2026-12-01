package workspace

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"terva.sh/terva/packages/agent/ctrlproto"
	"terva.sh/terva/packages/agent/swarm"
	"terva.sh/terva/packages/testsupport"
)

// The tasks surface's model action restarts an agent on another model, and
// refuses every change it cannot carry out before it stops anything.
func TestTaskActionModelMovesAnAgentToAnotherModel(t *testing.T) {
	sw := scopeSwarm(t)
	w := &Workspace{ctx: context.Background(), swarm: sw}
	defer sw.StopAllAndWait(time.Second)

	a, err := sw.SpawnReq(context.Background(), swarm.SpawnRequest{Task: "work", Model: "claude-opus-5-5", Provider: "anthropic"})
	if err != nil {
		t.Fatal(err)
	}
	if err := w.taskAction("s1", "model", map[string]string{"id": a.ID, "model": "gpt-5", "provider": "openai", "reasoning": "LOW"}); err != nil {
		t.Fatalf("model: %v", err)
	}
	got := sw.Get(a.ID)
	if got.Model != "gpt-5" || got.Provider != "openai" || got.Reasoning != "low" {
		t.Errorf("agent runs %s/%s at %q, want openai/gpt-5 at low", got.Provider, got.Model, got.Reasoning)
	}
}

func TestTaskActionModelRefusals(t *testing.T) {
	sw := scopeSwarm(t)
	w := &Workspace{ctx: context.Background(), swarm: sw}
	defer sw.StopAllAndWait(time.Second)

	native, err := sw.Spawn(context.Background(), "native")
	if err != nil {
		t.Fatal(err)
	}
	claude, err := sw.SpawnReq(context.Background(), swarm.SpawnRequest{Task: "foreign", Backend: "claude", Model: "claude-opus-5-5"})
	if err != nil {
		t.Fatal(err)
	}
	member, err := sw.SpawnReq(context.Background(), swarm.SpawnRequest{Task: "member", Dir: testsupport.TempDir(t), Approval: "auto-edit"})
	if err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name string
		args map[string]string
		code string
		want string
	}{
		{"blank model", map[string]string{"id": native.ID, "model": " "}, ctrlproto.CodeBadRequest, "missing model"},
		{"bad effort", map[string]string{"id": native.ID, "model": "gpt-5", "reasoning": "banana"}, ctrlproto.CodeBadRequest, "reasoning"},
		{"unknown agent", map[string]string{"id": "nobody", "model": "gpt-5"}, ctrlproto.CodeNotFound, "nobody"},
		{"claude, unmappable", map[string]string{"id": claude.ID, "model": "gpt-5"}, ctrlproto.CodeBadRequest, "opus, sonnet or haiku"},
		{"talkoot member", map[string]string{"id": member.ID, "model": "gpt-5"}, ctrlproto.CodeBadRequest, "roster"},
	}
	for _, c := range cases {
		err := w.taskAction("s1", "model", c.args)
		var ce *ctrlproto.Error
		if !errors.As(err, &ce) || ce.Code != c.code || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err = %v, want code %s naming %q", c.name, err, c.code, c.want)
		}
	}
	for _, a := range []*swarm.Agent{native, claude, member} {
		if st := sw.Get(a.ID).Status(); st != swarm.StatusRunning && st != swarm.StatusPending {
			t.Errorf("a refused change left %s %s, want it running", a.ID, st)
		}
	}

	// A family alias crosses to a claude worker, so that change goes through.
	if err := w.taskAction("s1", "model", map[string]string{"id": claude.ID, "model": "claude-sonnet-5-5"}); err != nil {
		t.Errorf("claude to a sonnet: %v", err)
	}
}
