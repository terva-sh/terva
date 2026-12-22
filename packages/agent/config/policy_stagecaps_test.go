package config

import (
	"reflect"
	"strings"
	"testing"

	"terva.sh/terva/packages/testsupport"
)

func TestStageOutputCapRange(t *testing.T) {
	c := &StageOutputCaps{Suggest: 600, SuggestUser: 3000, Voice: 10, NextScene: MaxStageOutputCap + 1, Doctor: MinStageOutputCap}
	cases := map[string]int{
		StageCapSuggest:     600,
		StageCapSuggestUser: 3000,
		StageCapVoice:       0, // below the floor reads as unset
		StageCapNextScene:   0, // above the top reads as unset
		StageCapRealize:     0, // not set
		StageCapDoctor:      MinStageOutputCap,
		"title":             0, // not a writing-tool key
	}
	for key, want := range cases {
		if got := stageOutputCap(c, key); got != want {
			t.Errorf("%s = %d, want %d", key, got, want)
		}
	}
	if got := stageOutputCap(nil, StageCapSuggest); got != 0 {
		t.Errorf("a missing block read as %d", got)
	}
}

// The block lives on the user layer only. A project file that names it must
// not change what StageOutputCap reads.
func TestStageOutputCapIgnoresTheProjectLayer(t *testing.T) {
	home := testsupport.TempDir(t)
	t.Setenv("TERVA_HOME", home)
	if err := MutateConfig(func(c *Config) { SetStageOutputCap(c, StageCapSuggest, 900) }); err != nil {
		t.Fatal(err)
	}
	if got := StageOutputCap(StageCapSuggest); got != 900 {
		t.Fatalf("user layer: got %d, want 900", got)
	}
	var pc ProjectConfig
	if hasStageCapsField(pc) {
		t.Fatal("ProjectConfig grew a stage_output_caps field; a cloned repository could then raise spend")
	}
	if hasJSONField(pc, "stage_suggest_model") {
		t.Fatal("ProjectConfig grew a stage_suggest_model field; a cloned repository could then choose where drafts spend")
	}
}

func TestSetStageOutputCapClearsTheEmptyBlock(t *testing.T) {
	var c Config
	if !SetStageOutputCap(&c, StageCapVoice, 600) || c.StageOutputCaps == nil || c.StageOutputCaps.Voice != 600 {
		t.Fatalf("set: %+v", c.StageOutputCaps)
	}
	SetStageOutputCap(&c, StageCapVoice, 0)
	if c.StageOutputCaps != nil {
		t.Errorf("clearing the last key left an empty block: %+v", c.StageOutputCaps)
	}
	if !SetStageOutputCap(&c, StageCapSuggestUser, 3000) || c.StageOutputCaps.SuggestUser != 3000 {
		t.Fatalf("set suggest_user: %+v", c.StageOutputCaps)
	}
	if SetStageOutputCap(&c, "title", 100) {
		t.Error("an unknown key was accepted")
	}
}

// hasStageCapsField reports whether pc's type carries the block's JSON key.
func hasStageCapsField(pc ProjectConfig) bool { return hasJSONField(pc, "stage_output_caps") }

// hasJSONField reports whether ProjectConfig has a field with the JSON name.
func hasJSONField(pc ProjectConfig, name string) bool {
	t := reflect.TypeOf(pc)
	for i := 0; i < t.NumField(); i++ {
		if strings.Split(t.Field(i).Tag.Get("json"), ",")[0] == name {
			return true
		}
	}
	return false
}
