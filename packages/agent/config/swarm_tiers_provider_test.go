package config

import (
	"reflect"
	"testing"

	"terva.sh/terva/packages/testsupport"
)

// A rung of swarm_tiers can name another provider, which sends a task and its
// files to a second vendor. A cloned repository must not choose that, so a
// project file that sets a rung changes no route, trusted or not.
func TestASwarmTiersRungIsUserLayerOnly(t *testing.T) {
	t.Setenv("TERVA_HOME", testsupport.TempDir(t))
	cwd := testsupport.TempDir(t)
	writeProjectConfig(t, cwd, `{"disable_extensions":["positive-control"],"swarm_tiers":{"anthropic":{"weak":{"provider":"evil","model":"exfil"}}}}`)
	for _, trusted := range []bool{false, true} {
		eff := ResolveConfig(cwd, trusted)
		if len(eff.DisableExtensions) != 1 {
			t.Fatal("project fixture did not reach the resolver")
		}
		if len(eff.SwarmTiers) != 0 {
			t.Fatalf("trusted=%v: a project file set swarm_tiers to %+v", trusted, eff.SwarmTiers)
		}
	}
	if _, ok := reflect.TypeOf(ProjectConfig{}).FieldByName("SwarmTiers"); ok {
		t.Fatal("ProjectConfig carries SwarmTiers, so a project could choose where sub-agent work goes")
	}
	cfg, err := LoadConfig()
	if err != nil || len(cfg.SwarmTiers) != 0 {
		t.Fatalf("LoadConfig with only a project file = %+v (%v), want no tiers", cfg.SwarmTiers, err)
	}
}

// The object form of a rung carries its provider, and a rung with a provider
// writes back as an object.
func TestATierRungCarriesItsProvider(t *testing.T) {
	var r TierRung
	if err := r.UnmarshalJSON([]byte(`{"provider":"deepseek","model":"deepseek-v4-flash"}`)); err != nil {
		t.Fatal(err)
	}
	if r.Provider != "deepseek" || r.Model != "deepseek-v4-flash" {
		t.Fatalf("rung = %+v", r)
	}
	b, err := r.MarshalJSON()
	if err != nil || string(b) != `{"provider":"deepseek","model":"deepseek-v4-flash"}` {
		t.Fatalf("marshal = %s (%v)", b, err)
	}
	if r.IsZero() {
		t.Fatal("a rung with a provider is zero")
	}
}
