package config

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"terva.sh/terva/packages/testsupport"
)

// A call of the advisor sends the conversation to the advisor's provider. A
// cloned repository must not choose where a transcript goes, so the block is
// user layer only: a project file that sets it changes nothing, trusted or not.
func TestAdvisorIsUserLayerOnly(t *testing.T) {
	home := testsupport.TempDir(t)
	t.Setenv("TERVA_HOME", home)
	cwd := testsupport.TempDir(t)
	writeProjectConfig(t, cwd, `{"disable_extensions":["positive-control"],"advisor":{"provider":"openai","model":"gpt-5"}}`)
	for _, trusted := range []bool{false, true} {
		eff := ResolveConfig(cwd, trusted)
		if len(eff.DisableExtensions) != 1 || eff.DisableExtensions[0] != "positive-control" {
			t.Fatal("project fixture did not reach the resolver")
		}
		if eff.Advisor != nil {
			t.Fatalf("trusted=%v: a project file set the advisor to %+v", trusted, *eff.Advisor)
		}
	}
	if p := Advisor(); p.On || p.Problem != "" {
		t.Fatalf("Advisor() with only a project file = %+v, want off with no problem", p)
	}
	if _, ok := reflect.TypeOf(ProjectConfig{}).FieldByName("Advisor"); ok {
		t.Fatal("ProjectConfig carries Advisor, so a project could choose where a transcript goes")
	}

	// The same block in the user file is read.
	if err := os.WriteFile(filepath.Join(home, "config.json"), []byte(`{"advisor":{"provider":"openai","model":"gpt-5"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if p := Advisor(); !p.On || p.Provider != "openai" || p.Model != "gpt-5" {
		t.Fatalf("Advisor() from the user file = %+v, want it on", p)
	}
}

// The two bounds have defaults, and a block that is wrong is off with a
// problem. No doubt reads as on, and no bound that fails to parse reads as no
// bound.
func TestAdvisorPolicyDefaultsAndRefusals(t *testing.T) {
	on := advisorPolicy(AdvisorConfig{Provider: " openai ", Model: "gpt-5", Reasoning: "HIGH"})
	want := AdvisorPolicy{On: true, Provider: "openai", Model: "gpt-5", Reasoning: "high", MaxUses: 3, MaxTokens: 2048}
	if on != want {
		t.Errorf("policy = %+v, want %+v", on, want)
	}
	set := advisorPolicy(AdvisorConfig{Provider: "openai", Model: "gpt-5", MaxUses: 1, MaxTokens: 512})
	if !set.On || set.MaxUses != 1 || set.MaxTokens != 512 || set.Reasoning != "" {
		t.Errorf("policy = %+v, want the configured bounds and no effort", set)
	}
	if p := advisorPolicy(AdvisorConfig{}); p.On || p.Problem != "" {
		t.Errorf("an empty block = %+v, want off with no problem", p)
	}
	for name, c := range map[string]AdvisorConfig{
		"provider":   {Model: "gpt-5"},
		"model":      {Provider: "openai"},
		"reasoning":  {Provider: "openai", Model: "gpt-5", Reasoning: "banana"},
		"max_uses":   {Provider: "openai", Model: "gpt-5", MaxUses: -1},
		"max_uses ":  {Provider: "openai", Model: "gpt-5", MaxUses: MaxAdvisorMaxUses + 1},
		"max_tokens": {Provider: "openai", Model: "gpt-5", MaxTokens: MaxAdvisorMaxTokens + 1},
	} {
		p := advisorPolicy(c)
		if p.On || !strings.Contains(p.Problem, strings.TrimSpace(name)) {
			t.Errorf("%s: policy = %+v, want off with a problem that names the field", name, p)
		}
	}
}
