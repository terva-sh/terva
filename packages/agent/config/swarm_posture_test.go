package config

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"terva.sh/terva/packages/testsupport"
)

// swarm_posture changes how much a session spends through sub-agents. A cloned
// repository must not choose that, so the key is user layer only: a project
// file that sets it changes nothing, trusted or not.
func TestSwarmPostureIsUserLayerOnly(t *testing.T) {
	home := testsupport.TempDir(t)
	t.Setenv("TERVA_HOME", home)
	cwd := testsupport.TempDir(t)
	writeProjectConfig(t, cwd, `{"disable_extensions":["positive-control"],"swarm_posture":"delegate"}`)
	for _, trusted := range []bool{false, true} {
		eff := ResolveConfig(cwd, trusted)
		if len(eff.DisableExtensions) != 1 || eff.DisableExtensions[0] != "positive-control" {
			t.Fatal("project fixture did not reach the resolver")
		}
		if eff.SwarmPosture != "" {
			t.Fatalf("trusted=%v: a project file set the posture to %q", trusted, eff.SwarmPosture)
		}
	}
	if got := SwarmPosture(); got != SwarmPostureParallel {
		t.Fatalf("SwarmPosture() with only a project file = %q, want parallel", got)
	}
	if _, ok := reflect.TypeOf(ProjectConfig{}).FieldByName("SwarmPosture"); ok {
		t.Fatal("ProjectConfig carries SwarmPosture, so a project could choose the posture")
	}

	// The same key in the user file is read.
	if err := os.WriteFile(filepath.Join(home, "config.json"), []byte(`{"swarm_posture":" Orchestrator "}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := SwarmPosture(); got != SwarmPostureOrchestrator {
		t.Fatalf("SwarmPosture() from the user file = %q, want orchestrator", got)
	}
}

// A value that names no posture keeps the parallel default.
func TestAnUnknownSwarmPostureIsParallel(t *testing.T) {
	home := testsupport.TempDir(t)
	t.Setenv("TERVA_HOME", home)
	if err := os.WriteFile(filepath.Join(home, "config.json"), []byte(`{"swarm_posture":"orchestrater"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := SwarmPosture(); got != SwarmPostureParallel {
		t.Fatalf("SwarmPosture() = %q, want parallel", got)
	}
}

// The delegate posture reads from the user file, in any case and with spaces.
func TestTheDelegatePostureIsRead(t *testing.T) {
	home := testsupport.TempDir(t)
	t.Setenv("TERVA_HOME", home)
	if err := os.WriteFile(filepath.Join(home, "config.json"), []byte(`{"swarm_posture":" Delegate "}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := SwarmPosture(); got != SwarmPostureDelegate {
		t.Fatalf("SwarmPosture() = %q, want delegate", got)
	}
}

// The delegate fallback is active only while the session would hold the
// delegate text: auto-swarm on and its nudge on.
func TestTheDelegatePostureIsActiveOnlyWithTheNudge(t *testing.T) {
	for _, c := range []struct {
		cfg  string
		want bool
	}{
		{`{"auto_swarm_enabled": true, "swarm_posture": "delegate"}`, true},
		{`{"auto_swarm_enabled": true, "auto_swarm_nudge": false, "swarm_posture": "delegate"}`, false},
		{`{"auto_swarm_enabled": false, "swarm_posture": "delegate"}`, false},
		{`{"auto_swarm_enabled": true, "swarm_posture": "orchestrator"}`, false},
	} {
		home := testsupport.TempDir(t)
		t.Setenv("TERVA_HOME", home)
		if err := os.WriteFile(filepath.Join(home, "config.json"), []byte(c.cfg), 0o600); err != nil {
			t.Fatal(err)
		}
		if got := DelegatePostureActive(); got != c.want {
			t.Errorf("%s: DelegatePostureActive() = %v, want %v", c.cfg, got, c.want)
		}
	}
}
