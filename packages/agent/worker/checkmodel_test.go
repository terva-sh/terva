package worker

import (
	"strings"
	"testing"
)

// A model change refuses an id the claude backend would drop, and names the
// ids it takes. The terva backends pass every id through.
func TestCheckModel(t *testing.T) {
	for _, m := range []string{"claude-opus-5-5", "claude-sonnet-5-5", "claude-haiku-5-5", "opus"} {
		if err := CheckModel(BackendClaude, m); err != nil {
			t.Errorf("claude refused %q: %v", m, err)
		}
	}
	for _, m := range []string{"gpt-5", "kimi-k3", ""} {
		err := CheckModel(BackendClaude, m)
		if err == nil || !strings.Contains(err.Error(), "opus, sonnet or haiku") {
			t.Errorf("claude on %q = %v, want a refusal that names the families", m, err)
		}
	}
	for _, b := range []string{BackendTerva, BackendTervaPortable} {
		if err := CheckModel(b, "gpt-5"); err != nil {
			t.Errorf("%s refused gpt-5: %v", b, err)
		}
	}
	if err := CheckModel("nonesuch", "gpt-5"); err == nil {
		t.Error("an unknown backend was accepted")
	}
}
