package tools

import (
	"errors"
	"strings"
	"testing"
)

// A level 1 panel whose ladder seats a member on a rung of another provider
// checks that route first. A route that cannot run refuses the panel and names
// the setting. A nil check refuses every such seat, and other levels pass.
func TestLevel1SeatsOnAnotherProviderAreChecked(t *testing.T) {
	tiers := SwarmTierMap{"kimi": {
		"weak":   {Provider: "deepseek", Model: "deepseek-v4-flash"},
		"medium": {Model: "k3-mini"},
		"strong": {Model: "k3"},
	}}
	var checked []string
	ok := func(p, m string) error { checked = append(checked, p+"/"+m); return nil }
	if err := CheckLevel1Seats(1, "kimi", "", tiers, ok); err != nil {
		t.Fatalf("a route that runs refused: %v", err)
	}
	if strings.Join(checked, ",") != "deepseek/deepseek-v4-flash" {
		t.Errorf("checked = %v, want the deepseek rung alone", checked)
	}
	noCred := func(p, _ string) error { return errors.New(`no credential for provider "` + p + `"`) }
	for _, check := range []func(string, string) error{noCred, nil} {
		err := CheckLevel1Seats(1, "kimi", "kimi", tiers, check)
		if err == nil || !strings.Contains(err.Error(), "swarm_tiers.kimi.weak") {
			t.Errorf("err = %v, want a refusal that names swarm_tiers.kimi.weak", err)
		}
	}
	unresolved := SwarmTierMap{"kimi": {"weak": {Provider: "nofamily"}, "medium": {Model: "k3-mini"}, "strong": {Model: "k3"}}}
	if err := CheckLevel1Seats(1, "kimi", "", unresolved, ok); err == nil || !strings.Contains(err.Error(), "no model") {
		t.Errorf("err = %v, want a refusal of a rung with no model", err)
	}
	if err := CheckLevel1Seats(2, "kimi", "", tiers, noCred); err != nil {
		t.Errorf("level 2 was checked: %v", err)
	}
}
