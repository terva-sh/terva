package config

import (
	"strings"
	"testing"

	"terva.sh/terva/packages/testsupport"
)

// 🚨 A watcher starts turns that no person typed, so only the user layer
// turns watchers on. A project file that names the key must change nothing,
// for a trusted project too.
func TestSessionWatchersIsAUserLayerKey(t *testing.T) {
	t.Setenv("TERVA_HOME", testsupport.TempDir(t))
	cwd := testsupport.TempDir(t)
	writeProjectConfig(t, cwd, `{"disable_extensions":["positive-control"],"session_watchers":{"per_session":50,"turns_per_day":1000}}`)
	for _, trusted := range []bool{false, true} {
		eff := ResolveConfig(cwd, trusted)
		if len(eff.DisableExtensions) != 1 || eff.DisableExtensions[0] != "positive-control" {
			t.Fatal("the project fixture did not reach the resolver")
		}
		if eff.SessionWatchers != nil || SessionWatchers().On {
			t.Fatalf("a project config (trusted=%v) turned watchers on", trusted)
		}
	}

	if err := SaveConfig(Config{SessionWatchers: &SessionWatchersConfig{PerSession: 2}}); err != nil {
		t.Fatal(err)
	}
	got := SessionWatchers()
	if !got.On || got.PerSession != 2 || got.TurnsPerDay != DefaultSessionWatcherTurns || got.SpendUSDPerDay != DefaultSessionWatcherSpend || got.Problem != "" {
		t.Fatalf("SessionWatchers() = %+v, want the user layer's count and the default caps", got)
	}
}

// Every doubt reads as off, and the policy says why.
func TestSessionWatchersAreOffUnlessTheCapsAreSound(t *testing.T) {
	t.Setenv("TERVA_HOME", testsupport.TempDir(t))
	if got := SessionWatchers(); got.On || got.Problem != "" {
		t.Fatalf("an empty config has watchers, or a problem to report: %+v", got)
	}
	for _, tc := range []struct {
		name    string
		c       SessionWatchersConfig
		problem string
	}{
		{"no count", SessionWatchersConfig{}, "per_session is 0"},
		{"a count above the top", SessionWatchersConfig{PerSession: 101}, "per_session is 101"},
		{"negative turns", SessionWatchersConfig{PerSession: 1, TurnsPerDay: -1}, "turns_per_day is -1"},
		{"negative spend", SessionWatchersConfig{PerSession: 1, SpendUSDPerDay: -1}, "spend_usd_per_day is -1"},
		{"spend above the top", SessionWatchersConfig{PerSession: 1, SpendUSDPerDay: 1e9}, "spend_usd_per_day is 1e+09"},
	} {
		if err := SaveConfig(Config{SessionWatchers: &tc.c}); err != nil {
			t.Fatal(err)
		}
		got := SessionWatchers()
		if got.On || !strings.Contains(got.Problem, tc.problem) {
			t.Errorf("%s: got %+v, want off with a problem that names %q", tc.name, got, tc.problem)
		}
	}
	if err := SaveConfig(Config{SessionWatchers: &SessionWatchersConfig{PerSession: 3, TurnsPerDay: 2, SpendUSDPerDay: 0.5}}); err != nil {
		t.Fatal(err)
	}
	if got := SessionWatchers(); !got.On || got.TurnsPerDay != 2 || got.SpendUSDPerDay != 0.5 {
		t.Fatalf("SessionWatchers() = %+v, want the caps that the key names", got)
	}
}
