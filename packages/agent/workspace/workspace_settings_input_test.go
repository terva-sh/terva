package workspace

import (
	"testing"

	"terva.sh/terva/packages/agent/config"
)

// A numeric row carries the bounds of a typed value, so a client can offer a
// field beside the suggestions (TKT-01MABQ3RD46KPH282C2BATQYXP).
func TestNumericSettingsCarryTypedBounds(t *testing.T) {
	capHome(t)
	_, s, _ := chatTestWorkspace(t, "s1")
	view := s.settingsView()
	for key, want := range map[string][2]int{
		stageCapPrefix + config.StageCapSuggest:     {config.MinStageOutputCap, config.MaxStageOutputCap},
		stageCapPrefix + config.StageCapSuggestUser: {config.MinStageOutputCap, config.MaxStageOutputCap},
		stageCapPrefix + config.StageCapDoctor:      {config.MinStageOutputCap, config.MaxStageOutputCap},
		"swarm_stall_minutes":                       {1, maxSwarmMinutes},
		"swarm_idle_reap_minutes":                   {1, maxSwarmMinutes},
	} {
		it := findSetting(view, key)
		if it == nil {
			t.Errorf("no %s row", key)
			continue
		}
		if it.Type != "enum" {
			t.Errorf("%s is a %q; an older client must keep its options", key, it.Type)
		}
		if it.Input == nil || it.Input.Min != want[0] || it.Input.Max != want[1] || it.Input.Unit == "" {
			t.Errorf("%s input = %+v, want %d to %d with a unit", key, it.Input, want[0], want[1])
		}
	}
	// A row with a fixed list keeps it fixed.
	if it := findSetting(view, "temperature"); it == nil || it.Input != nil {
		t.Errorf("temperature input = %+v, want none", it)
	}
}

// The setter bounds a typed timer the way the field does, and keeps a value
// inside the bounds that no preset offers.
func TestSwarmTimersTakeATypedValueWithinAWeek(t *testing.T) {
	capHome(t)
	_, s, _ := chatTestWorkspace(t, "s1")
	for _, key := range []string{"swarm_stall_minutes", "swarm_idle_reap_minutes"} {
		if err := s.settingsAction("set", map[string]string{"key": key, "value": "45"}); err != nil {
			t.Fatalf("%s=45: %v", key, err)
		}
		if it := findSetting(s.settingsView(), key); it == nil || it.Value != "45" {
			t.Errorf("%s reads %+v after 45", key, it)
		}
		if err := s.settingsAction("set", map[string]string{"key": key, "value": "10081"}); err == nil {
			t.Errorf("%s took 10081 minutes, past a week", key)
		}
		if err := s.settingsAction("set", map[string]string{"key": key, "value": "10080"}); err != nil {
			t.Errorf("%s refused a week: %v", key, err)
		}
	}
}
