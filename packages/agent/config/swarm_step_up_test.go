package config

import (
	"reflect"
	"testing"

	"terva.sh/terva/packages/testsupport"
)

// swarm_step_up raises what a session spends, so a project file cannot set
// it, trusted or not.
func TestSwarmStepUpIsUserLayerOnly(t *testing.T) {
	t.Setenv("TERVA_HOME", testsupport.TempDir(t))
	cwd := testsupport.TempDir(t)
	writeProjectConfig(t, cwd, `{"disable_extensions":["positive-control"],"swarm_step_up":true}`)
	for _, trusted := range []bool{false, true} {
		eff := ResolveConfig(cwd, trusted)
		if len(eff.DisableExtensions) != 1 {
			t.Fatal("project fixture did not reach the resolver")
		}
		if eff.SwarmStepUp {
			t.Fatalf("trusted=%v: a project file turned on the step-up", trusted)
		}
	}
	if _, ok := reflect.TypeOf(ProjectConfig{}).FieldByName("SwarmStepUp"); ok {
		t.Fatal("ProjectConfig carries SwarmStepUp, so a project could turn on the step-up")
	}
}
