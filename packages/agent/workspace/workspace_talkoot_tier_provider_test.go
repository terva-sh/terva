package workspace

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"terva.sh/terva/packages/agent/talkoot"
	"terva.sh/terva/packages/testsupport"
)

// A talkoot member with a tier whose rung names another provider is seated on
// that provider and model. A rung whose provider has no credential keeps the
// member from starting, and the error names the rung.
func TestATalkootMemberTierFollowsTheProviderOfItsRung(t *testing.T) {
	home := testsupport.TempDir(t)
	t.Setenv("TERVA_HOME", home)
	t.Setenv("ANTHROPIC_API_KEY", "host-key")
	cfg := `{"swarm_tiers": {"anthropic": {"weak": {"provider": "openai", "model": "gpt-5"}}}}`
	if err := os.WriteFile(filepath.Join(home, "config.json"), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	w := &Workspace{ctx: context.Background(), diag: func(string) {}, provider: "anthropic", model: "claude-sonnet-4-5", cwd: testsupport.TempDir(t)}

	t.Setenv("OPENAI_API_KEY", "")
	if _, _, _, err := w.memberModel(talkoot.Member{ID: "m", Tier: "weak"}); err == nil || !strings.Contains(err.Error(), "swarm_tiers.anthropic.weak") {
		t.Fatalf("a rung with no credential gave %v, want a refusal that names the rung", err)
	}
	t.Setenv("OPENAI_API_KEY", "rung-key")
	prov, model, _, err := w.memberModel(talkoot.Member{ID: "m", Tier: "weak"})
	if err != nil {
		t.Fatal(err)
	}
	if prov != "openai" || model != "gpt-5" {
		t.Errorf("member = %s/%s, want openai/gpt-5", prov, model)
	}
}

// A session whose host ladder has a rung on another provider names it: in
// status.get, and as a read-only item of its settings surface, which the TUI
// badge and the web panel read. With auto-swarm off too. The surface refuses a
// change, and a ladder on the host alone shows nothing.
func TestASessionNamesTheOtherProviderOfItsLadder(t *testing.T) {
	for _, c := range []struct{ name, cfg, want string }{
		{"auto-swarm on", `{"auto_swarm_enabled": true, "swarm_tiers": {"openai": {"weak": {"provider": "anthropic", "model": "claude-haiku-4-5"}}}}`, "anthropic"},
		{"auto-swarm off", `{"auto_swarm_enabled": false, "swarm_tiers": {"openai": {"weak": {"provider": "anthropic", "model": "claude-haiku-4-5"}}}}`, "anthropic"},
		{"host only", `{"auto_swarm_enabled": true}`, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			w, s := advisorSession(t, c.cfg)
			res, err := w.SessionStatus(context.Background(), s.id)
			if err != nil {
				t.Fatalf("SessionStatus: %v", err)
			}
			it, ok := settingsItem(s.settingsView(), "tier_providers")
			if c.want == "" {
				if strings.Contains(res.Text, "another provider") || ok {
					t.Errorf("a ladder on the host shows a provider: text %q, item %+v", res.Text, it)
				}
				if !strings.Contains(string(res.Details), `"tier_providers":[]`) {
					t.Errorf("details want an empty tier_providers list: %s", res.Details)
				}
				return
			}
			if !strings.Contains(res.Text, "swarm tiers on another provider: "+c.want) {
				t.Errorf("the status report does not name %s:\n%s", c.want, res.Text)
			}
			if !ok || it.Value != c.want || it.Group != "security" {
				t.Fatalf("tier_providers item = %+v (present %v), want %s in the security group", it, ok, c.want)
			}
			if err := s.settingsAction("set", map[string]string{"key": "tier_providers", "value": "x"}); err == nil || !strings.Contains(err.Error(), "user config.json") {
				t.Errorf("a change from the surface gave %v, want a refusal that names the user file", err)
			}
		})
	}
}
