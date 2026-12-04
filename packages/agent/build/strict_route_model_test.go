package build

import (
	"strings"
	"testing"

	"terva.sh/terva/packages/testsupport"
)

// A route that names a provider and no model refuses at once. Resolve would
// otherwise pick that provider's default model, which nobody named.
func TestAStrictRouteWithNoModelRefuses(t *testing.T) {
	t.Setenv("TERVA_HOME", testsupport.TempDir(t))
	cwd := testsupport.TempDir(t)
	if _, err := ResolveStrictRoute("anthropic", " ", cwd); err == nil || !strings.Contains(err.Error(), "no model") {
		t.Errorf("ResolveStrictRoute err = %v, want a refusal of the missing model", err)
	}
	if err := CheckTierRoute(cwd)("anthropic", ""); err == nil || !strings.Contains(err.Error(), "no model") {
		t.Errorf("CheckTierRoute err = %v, want a refusal of the missing model", err)
	}
}
