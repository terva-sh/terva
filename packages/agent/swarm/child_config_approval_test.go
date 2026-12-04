package swarm_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"terva.sh/terva/packages/agent/build"
	"terva.sh/terva/packages/agent/mode"
	"terva.sh/terva/packages/agent/permissions"
	"terva.sh/terva/packages/agent/swarm"
	"terva.sh/terva/packages/core/permission"
	"terva.sh/terva/packages/testsupport"
)

// childGate builds the confirm gate a swarm child builds, from the argv the
// supervisor really hands it. It parses that argv with the child's own
// ParseArgs and calls the same HeadlessConfirmGate that runSwarmAgentMode
// calls, so the test reads the precedence the child process reads.
func childGate(t *testing.T) (build.Args, *permission.ConfirmGate) {
	t.Helper()
	cwd := testsupport.TempDir(t)
	argv := swarm.DefaultChildArgs("/terva", &swarm.Agent{Dir: cwd, Task: "audit the auth path"}, "/s.json", "/in.sock")
	args, err := build.ParseArgs(argv[1:])
	if err != nil {
		t.Fatalf("child argv does not parse: %v\n%v", err, argv)
	}
	if args.Mode != mode.SwarmAgent {
		t.Fatalf("child argv parsed to mode %q, want %q: %v", args.Mode, mode.SwarmAgent, argv)
	}
	gate, _ := permissions.HeadlessConfirmGate(args.PermInputs())
	return args, gate
}

// TestConfigApprovalReachesSwarmChild settles the open path in
// TKT-01M43JRED6. ResolveApprovalMode ranks config.json's approval above the
// mode's posture, and the child's argv carries no --approval to outrank it.
// So a user who sets approval in config pushes it into every swarm child.
// The child has no confirmer, so each call that mode would ask about is
// refused. The parent never sees the question.
//
// 🚨 This test pins the leak as it stands, not a behavior anyone chose.
// TKT-01M8JJFWP6 makes a child take its parent's mode and ignore the config
// value. That ticket inverts the second half of this test.
func TestConfigApprovalReachesSwarmChild(t *testing.T) {
	t.Run("no config: the child runs yolo with no gate", func(t *testing.T) {
		// Positive control. Without it, a gate that every child builds would
		// make the leak case below pass for the wrong reason.
		t.Setenv("TERVA_HOME", testsupport.TempDir(t))
		args, gate := childGate(t)
		if got := permissions.EffectiveApprovalMode(args.PermInputs()); got != permission.ApprovalYolo {
			t.Fatalf("child approval mode = %s, want yolo from modePosture", got)
		}
		if gate != nil {
			t.Fatal("a child with no config built a gate; the yolo fast path builds none")
		}
	})

	t.Run("config approval ask: the child refuses what it would ask", func(t *testing.T) {
		home := testsupport.TempDir(t)
		t.Setenv("TERVA_HOME", home)
		if err := os.WriteFile(filepath.Join(home, "config.json"), []byte(`{"approval":"ask"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		args, gate := childGate(t)
		if got := permissions.EffectiveApprovalMode(args.PermInputs()); got != permission.ApprovalAsk {
			t.Fatalf("child approval mode = %s, want ask: config.json's approval no longer reaches the child, so update TKT-01M43JRED6's finding", got)
		}
		if gate == nil {
			t.Fatal("config approval ask built no gate in the child")
		}
		bashArgs, _ := json.Marshal(map[string]string{"command": "go test ./..."})
		ok, reason, _ := gate.Check(context.Background(), "bash", bashArgs, "go test ./...", "")
		if ok {
			t.Fatal("the child ran bash under config approval ask; the leak case expects a refusal")
		}
		if reason == "" {
			t.Fatal("the child refused bash without a model-readable reason")
		}
	})
}
