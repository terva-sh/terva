package config

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"terva.sh/terva/packages/testsupport"
)

// swarm_default_tier decides which model every sub-agent of the session runs
// on. A cloned repository must not choose that, so the key is user layer only:
// a project file that sets it changes nothing, trusted or not.
func TestSwarmDefaultTierIsUserLayerOnly(t *testing.T) {
	home := testsupport.TempDir(t)
	t.Setenv("TERVA_HOME", home)
	cwd := testsupport.TempDir(t)
	writeProjectConfig(t, cwd, `{"disable_extensions":["positive-control"],"swarm_default_tier":"cheap"}`)
	for _, trusted := range []bool{false, true} {
		eff := ResolveConfig(cwd, trusted)
		if len(eff.DisableExtensions) != 1 || eff.DisableExtensions[0] != "positive-control" {
			t.Fatal("project fixture did not reach the resolver")
		}
		if eff.SwarmDefaultTier != "" {
			t.Fatalf("trusted=%v: a project file set the default tier to %q", trusted, eff.SwarmDefaultTier)
		}
	}
	if got := SwarmDefaultTier(); got != "" {
		t.Fatalf("SwarmDefaultTier() with only a project file = %q, want empty", got)
	}
	if _, ok := reflect.TypeOf(ProjectConfig{}).FieldByName("SwarmDefaultTier"); ok {
		t.Fatal("ProjectConfig carries SwarmDefaultTier, so a project could choose the model of every sub-agent")
	}

	// The same key in the user file is read, and the project file beside it
	// does not replace it.
	if err := os.WriteFile(filepath.Join(home, "config.json"), []byte(`{"swarm_default_tier":" Weak "}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := SwarmDefaultTier(); got != "weak" {
		t.Fatalf("SwarmDefaultTier() from the user file = %q, want weak", got)
	}
	if eff := ResolveConfig(cwd, true); eff.SwarmDefaultTier != " Weak " {
		t.Fatalf("the effective configuration holds %q, want the user's own value", eff.SwarmDefaultTier)
	}
}
