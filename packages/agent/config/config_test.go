package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"terva.sh/terva/packages/testsupport"
)

// writeProjectConfig writes a .terva/config.json under dir with the given JSON body.
func writeProjectConfig(t *testing.T, dir, body string) {
	t.Helper()
	zdir := filepath.Join(dir, ".terva")
	if err := os.MkdirAll(zdir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(zdir, "config.json"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// A project's default provider/model is behaviour-changing, so ResolveConfig
// overlays it onto the read view only when the workspace is trusted; the
// pristine user layer is never touched.
func TestResolveConfigProjectModelTrustGated(t *testing.T) {
	home := testsupport.TempDir(t)
	t.Setenv("TERVA_HOME", home)
	if err := os.WriteFile(filepath.Join(home, "config.json"),
		[]byte(`{"provider":"anthropic","model":"opus"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	cwd := testsupport.TempDir(t)
	writeProjectConfig(t, cwd, `{"provider":"openai","model":"gpt-5"}`)

	// Untrusted: the project's model/provider are ignored; the user default wins.
	eff := ResolveConfig(cwd, false)
	if eff.Config.Provider != "anthropic" || eff.Config.Model != "opus" {
		t.Errorf("untrusted should keep user default, got %q/%q", eff.Config.Provider, eff.Config.Model)
	}

	// Trusted: the project's model/provider overlay the user default.
	eff = ResolveConfig(cwd, true)
	if eff.Config.Provider != "openai" || eff.Config.Model != "gpt-5" {
		t.Errorf("trusted should apply the project default, got %q/%q", eff.Config.Provider, eff.Config.Model)
	}
	// The writable user layer must stay pristine in both cases.
	if eff.User.Provider != "anthropic" || eff.User.Model != "opus" {
		t.Errorf("user layer must remain pristine, got %q/%q", eff.User.Provider, eff.User.Model)
	}
}

// The screening classifier is user-layer ONLY, and unlike provider/model that
// is not a trust gate — it is an absolute one. `approve` mode lets a model
// permit tool calls on the operator's behalf, so a cloned repository that
// could switch it on would have a remote-code-execution foothold dressed as a
// preference. Trusting a workspace must not be enough.
//
// ResolveConfig is an allowlist (copy the user config, then override only
// named fields), so this holds by construction. The test exists to fail loudly
// if someone ever adds Classifier to that override list.
func TestProjectConfigCannotEnableClassifier(t *testing.T) {
	home := testsupport.TempDir(t)
	t.Setenv("TERVA_HOME", home)
	if err := os.WriteFile(filepath.Join(home, "config.json"), []byte(`{}`), 0o644); err != nil {
		t.Fatal(err)
	}
	cwd := testsupport.TempDir(t)
	writeProjectConfig(t, cwd, `{"classifier":{"mode":"approve","host_model":true}}`)

	for _, trusted := range []bool{false, true} {
		eff := ResolveConfig(cwd, trusted)
		if got := eff.Config.Classifier.Mode; got != "" {
			t.Fatalf("trusted=%v: project config set classifier mode %q; a repo must never be able to enable screening", trusted, got)
		}
		if eff.Config.Classifier.HostModel {
			t.Fatalf("trusted=%v: project config turned on host_model; a repo must not be able to redirect classifier spend", trusted)
		}
	}
}

// The other half: the user's own classifier block DOES survive resolution,
// so the guarantee above is "projects cannot", not "nobody can".
func TestUserConfigClassifierSurvivesResolve(t *testing.T) {
	home := testsupport.TempDir(t)
	t.Setenv("TERVA_HOME", home)
	if err := os.WriteFile(filepath.Join(home, "config.json"),
		[]byte(`{"classifier":{"mode":"screen","timeout_ms":5000}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	cwd := testsupport.TempDir(t)
	writeProjectConfig(t, cwd, `{"classifier":{"mode":"approve"}}`)

	// The project's attempt to escalate screen -> approve must not land.
	eff := ResolveConfig(cwd, true)
	if eff.Config.Classifier.Mode != "screen" {
		t.Fatalf("classifier mode = %q, want the user's own \"screen\"", eff.Config.Classifier.Mode)
	}
	if eff.Config.Classifier.TimeoutMS != 5000 {
		t.Fatalf("timeout_ms = %d, want the user's 5000", eff.Config.Classifier.TimeoutMS)
	}
}

// ToggleStringMember backs FavoriteModels: add is idempotent (deduped),
// remove drops the key, and emptying returns nil.
func TestToggleStringMember(t *testing.T) {
	var list []string
	list = ToggleStringMember(list, "a", true)
	if len(list) != 1 || list[0] != "a" {
		t.Fatalf("add to empty: %v", list)
	}
	list = ToggleStringMember(list, "b", true)
	list = ToggleStringMember(list, "a", true) // idempotent add
	if len(list) != 2 {
		t.Fatalf("idempotent add should keep 2: %v", list)
	}
	list = ToggleStringMember(list, "a", false) // remove
	if len(list) != 1 || list[0] != "b" {
		t.Fatalf("remove a: %v", list)
	}
	if list = ToggleStringMember(list, "b", false); list != nil {
		t.Fatalf("emptying should return nil, got %v", list)
	}
}

func TestLoadProjectConfigNearestWins(t *testing.T) {
	root := testsupport.TempDir(t)
	repo := filepath.Join(root, "repo")
	sub := filepath.Join(repo, "packages", "app")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	// A far ancestor config and a nearer repo config; the nearer one wins.
	writeProjectConfig(t, root, `{"context_files":["far.md"]}`)
	writeProjectConfig(t, repo, `{"context_files":["near.md"]}`)

	pc, err := LoadProjectConfig(sub)
	if err != nil {
		t.Fatal(err)
	}
	if pc == nil {
		t.Fatal("expected a project config, got nil")
	}
	want := filepath.Join(repo, "near.md")
	if len(pc.ContextFiles) != 1 || pc.ContextFiles[0] != want {
		t.Fatalf("nearest-wins failed: got %v, want [%s]", pc.ContextFiles, want)
	}
}

func TestLoadProjectConfigInheritsFromAncestorWhenAbsent(t *testing.T) {
	root := testsupport.TempDir(t)
	sub := filepath.Join(root, "repo", "packages", "app")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	// Only a far-ancestor config exists; cwd has none, so it inherits.
	writeProjectConfig(t, root, `{"context_files":["shared.md"]}`)

	pc, err := LoadProjectConfig(sub)
	if err != nil {
		t.Fatal(err)
	}
	if pc == nil {
		t.Fatal("expected to inherit ancestor config, got nil")
	}
	want := filepath.Join(root, "shared.md")
	if len(pc.ContextFiles) != 1 || pc.ContextFiles[0] != want {
		t.Fatalf("inherit failed: got %v, want [%s]", pc.ContextFiles, want)
	}
}

func TestLoadProjectConfigNoneReturnsNil(t *testing.T) {
	pc, err := LoadProjectConfig(testsupport.TempDir(t))
	if err != nil {
		t.Fatal(err)
	}
	if pc != nil {
		t.Fatalf("expected nil project config, got %+v", pc)
	}
}

func TestLoadProjectConfigMalformedErrors(t *testing.T) {
	dir := testsupport.TempDir(t)
	writeProjectConfig(t, dir, `{not valid json`)
	_, err := LoadProjectConfig(dir)
	if err == nil {
		t.Fatal("expected error for malformed project config, got nil")
	}
}

func TestLoadProjectConfigAbsolutizesInRepoRelativeAgainstProjectRoot(t *testing.T) {
	root := testsupport.TempDir(t)
	// A legit in-repo relative entry resolves against the project root (the
	// dir containing .terva/), not against .terva/ itself, and is retained.
	writeProjectConfig(t, root, `{"context_files":["docs/playbook.md"]}`)

	pc, err := LoadProjectConfig(root)
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(root, "docs", "playbook.md")
	if len(pc.ContextFiles) != 1 || pc.ContextFiles[0] != want {
		t.Fatalf("in-repo relative not resolved against project root: got %v, want [%s]", pc.ContextFiles, want)
	}
}

// TestLoadProjectConfigRejectsAbsolutePath: an absolute path in a (potentially
// cloned-repo) project config is the exfiltration primitive — it must be
// dropped, never injected. The trusted user layer keeps absolute paths; only
// the project layer is restricted.
func TestLoadProjectConfigRejectsAbsolutePath(t *testing.T) {
	root := testsupport.TempDir(t)
	secret := filepath.Join(root, "elsewhere", "id_ed25519")
	writeProjectConfig(t, root, `{"context_files":["docs/playbook.md",`+jsonString(secret)+`]}`)

	pc, err := LoadProjectConfig(root)
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(root, "docs", "playbook.md")
	if len(pc.ContextFiles) != 1 || pc.ContextFiles[0] != want {
		t.Fatalf("absolute project path not rejected: got %v, want only [%s]", pc.ContextFiles, want)
	}
	for _, f := range pc.ContextFiles {
		if f == secret {
			t.Fatalf("absolute path %q leaked into project context files", secret)
		}
	}
}

// TestLoadProjectConfigRejectsRootEscape: a ../../etc/passwd-style entry
// resolves outside the project root and must be dropped.
func TestLoadProjectConfigRejectsRootEscape(t *testing.T) {
	root := testsupport.TempDir(t)
	repo := filepath.Join(root, "repo")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	// "../secret.md" escapes repo/ up into root/. "../../etc/passwd" escapes
	// even further. Both must be rejected; the in-repo entry survives.
	writeProjectConfig(t, repo, `{"context_files":["ok.md","../secret.md","../../etc/passwd"]}`)

	pc, err := LoadProjectConfig(repo)
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(repo, "ok.md")
	if len(pc.ContextFiles) != 1 || pc.ContextFiles[0] != want {
		t.Fatalf("root-escape not rejected: got %v, want only [%s]", pc.ContextFiles, want)
	}
}

// TestResolveConfigUserLayerKeepsAbsolutePath: the user layer is TRUSTED, so
// an absolute path in $TERVA_HOME/config.json must still be accepted — the
// containment check applies to the project layer only.
func TestResolveConfigUserLayerKeepsAbsolutePath(t *testing.T) {
	tervaHome := testsupport.TempDir(t)
	t.Setenv("TERVA_HOME", tervaHome)
	abs := filepath.Join(testsupport.TempDir(t), "outside", "notes.md")
	if err := SaveConfig(Config{ContextFiles: []string{abs}}); err != nil {
		t.Fatal(err)
	}
	// cwd has no project config, so the user layer is used verbatim.
	eff := ResolveConfig(testsupport.TempDir(t), true)
	if len(eff.ContextFiles) != 1 || eff.ContextFiles[0] != abs {
		t.Fatalf("user-layer absolute path not preserved: got %v, want [%s]", eff.ContextFiles, abs)
	}
}

func TestResolveConfigProjectOverridesUser(t *testing.T) {
	t.Setenv("TERVA_HOME", testsupport.TempDir(t))
	if err := SaveConfig(Config{Provider: "openai", Model: "gpt-5", ContextFiles: []string{"user.md"}}); err != nil {
		t.Fatal(err)
	}
	repo := testsupport.TempDir(t)
	writeProjectConfig(t, repo, `{"context_files":["project.md"]}`)

	eff := ResolveConfig(repo, true) // trusted: project layer applies
	want := filepath.Join(repo, "project.md")
	if len(eff.ContextFiles) != 1 || eff.ContextFiles[0] != want {
		t.Fatalf("project should override user: got %v, want [%s]", eff.ContextFiles, want)
	}
	// Non-allowlisted fields still come from the user layer untouched.
	if eff.Provider != "openai" || eff.Model != "gpt-5" {
		t.Errorf("user fields drifted: provider=%q model=%q", eff.Provider, eff.Model)
	}
	// The writable user layer keeps its own (raw, unresolved) context files.
	if len(eff.User.ContextFiles) != 1 || eff.User.ContextFiles[0] != "user.md" {
		t.Errorf("user layer not preserved: %v", eff.User.ContextFiles)
	}
}

// Workspace Trust: an UNTRUSTED project's context_files (system-prompt
// injection from a possibly-cloned repo) are dropped; the user layer
// still injects. The restrict-only disable fields are NOT gated (tested
// separately) — they can only tighten.
func TestResolveConfigUntrustedDropsProjectContextFiles(t *testing.T) {
	t.Setenv("TERVA_HOME", testsupport.TempDir(t))
	if err := SaveConfig(Config{ContextFiles: []string{"user.md"}}); err != nil {
		t.Fatal(err)
	}
	repo := testsupport.TempDir(t)
	writeProjectConfig(t, repo, `{"context_files":["project.md"]}`)

	// Untrusted: the project's context_files must NOT win — only the user
	// layer injects.
	eff := ResolveConfig(repo, false)
	wantUser := filepath.Join(TervaHome(), "user.md")
	if len(eff.ContextFiles) != 1 || eff.ContextFiles[0] != wantUser {
		t.Fatalf("untrusted project context_files leaked: got %v, want user layer [%s]", eff.ContextFiles, wantUser)
	}
	// Trusted: same dir, the project layer now applies.
	effTrusted := ResolveConfig(repo, true)
	wantProject := filepath.Join(repo, "project.md")
	if len(effTrusted.ContextFiles) != 1 || effTrusted.ContextFiles[0] != wantProject {
		t.Fatalf("trusted project context_files not applied: got %v, want [%s]", effTrusted.ContextFiles, wantProject)
	}
}

// disable_context_extensions is restrict-only: the project layer can
// only ADD to the user's disabled set (union), never re-enable.
func TestResolveConfigDisableContextExtensionsUnion(t *testing.T) {
	t.Setenv("TERVA_HOME", testsupport.TempDir(t))
	if err := SaveConfig(Config{DisableContextExtensions: []string{"alpha"}}); err != nil {
		t.Fatal(err)
	}
	repo := testsupport.TempDir(t)
	writeProjectConfig(t, repo, `{"disable_context_extensions":["beta"]}`)

	eff := ResolveConfig(repo, true)
	got := map[string]bool{}
	for _, n := range eff.DisableContextExtensions {
		got[n] = true
	}
	if !got["alpha"] || !got["beta"] {
		t.Fatalf("union should contain both user (alpha) and project (beta): %v", eff.DisableContextExtensions)
	}
	if len(eff.DisableContextExtensions) != 2 {
		t.Errorf("expected exactly the union of 2, got %v", eff.DisableContextExtensions)
	}
	// The project layer cannot remove the user's entry.
	if !got["alpha"] {
		t.Error("project must not be able to re-enable a user-disabled extension")
	}
}

// disable_extensions is restrict-only too: the project layer unions
// into the user's, never re-enabling.
func TestResolveConfigDisableExtensionsUnion(t *testing.T) {
	t.Setenv("TERVA_HOME", testsupport.TempDir(t))
	if err := SaveConfig(Config{DisableExtensions: []string{"alpha"}}); err != nil {
		t.Fatal(err)
	}
	repo := testsupport.TempDir(t)
	writeProjectConfig(t, repo, `{"disable_extensions":["beta"]}`)

	eff := ResolveConfig(repo, true)
	got := map[string]bool{}
	for _, n := range eff.DisableExtensions {
		got[n] = true
	}
	if !got["alpha"] || !got["beta"] || len(eff.DisableExtensions) != 2 {
		t.Fatalf("union should be {alpha (user), beta (project)}: %v", eff.DisableExtensions)
	}
}

func TestResolveConfigFallsBackToUserWhenNoProject(t *testing.T) {
	tervaHome := testsupport.TempDir(t)
	t.Setenv("TERVA_HOME", tervaHome)
	if err := SaveConfig(Config{ContextFiles: []string{"user.md"}}); err != nil {
		t.Fatal(err)
	}
	// cwd has no project config anywhere up the tree.
	eff := ResolveConfig(testsupport.TempDir(t), true)
	want := filepath.Join(tervaHome, "user.md")
	if len(eff.ContextFiles) != 1 || eff.ContextFiles[0] != want {
		t.Fatalf("user fallback failed: got %v, want [%s]", eff.ContextFiles, want)
	}
}

// jsonString quotes s as a JSON string literal (handles Windows backslashes).
func jsonString(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

// TestConfigSwarmRetentionDaysRoundTrip verifies the swarm_retention_days key
// survives a SaveConfig/LoadConfig round trip, parses from JSON, and resolves
// to the durations the retention sweep is documented to use.
//
// TERVA_HOME is pinned because this asserts a DEFAULT. Without it the absent
// case reads whatever the developer running the test has configured, which
// passes in CI and fails for anyone who set the key.
func TestConfigSwarmRetentionDaysRoundTrip(t *testing.T) {
	t.Setenv("TERVA_HOME", testsupport.TempDir(t))

	// Absent in JSON => nil pointer, and the documented default age.
	if err := SaveConfig(Config{}); err != nil {
		t.Fatal(err)
	}
	got, err := LoadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if got.SwarmRetentionDays != nil {
		t.Fatalf("SwarmRetentionDays = %v; want nil when absent", *got.SwarmRetentionDays)
	}
	if want := DefaultSwarmRetentionDays * 24 * time.Hour; SwarmRetentionAge() != want {
		t.Fatalf("SwarmRetentionAge() with no key = %v, want %v", SwarmRetentionAge(), want)
	}

	// An explicit value survives the round trip and drives the age.
	thirty := 30
	if err := SaveConfig(Config{SwarmRetentionDays: &thirty}); err != nil {
		t.Fatal(err)
	}
	got, err = LoadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if got.SwarmRetentionDays == nil || *got.SwarmRetentionDays != 30 {
		t.Fatalf("SwarmRetentionDays = %v; want 30", got.SwarmRetentionDays)
	}
	if want := 30 * 24 * time.Hour; SwarmRetentionAge() != want {
		t.Fatalf("SwarmRetentionAge() at 30 days = %v, want %v", SwarmRetentionAge(), want)
	}

	// Zero and negative both mean "do not sweep", which the caller reads as a
	// zero duration and skips on. They must never fall back to the default,
	// because that would sweep for somebody who asked for no sweeping.
	for _, off := range []int{0, -1} {
		if err := SaveConfig(Config{SwarmRetentionDays: &off}); err != nil {
			t.Fatal(err)
		}
		if age := SwarmRetentionAge(); age != 0 {
			t.Fatalf("SwarmRetentionAge() at %d days = %v, want 0 (off)", off, age)
		}
	}

	// And it parses from a raw JSON config using the snake_case key.
	var c Config
	if err := json.Unmarshal([]byte(`{"swarm_retention_days":14}`), &c); err != nil {
		t.Fatal(err)
	}
	if c.SwarmRetentionDays == nil || *c.SwarmRetentionDays != 14 {
		t.Fatalf("parsed SwarmRetentionDays = %v; want 14", c.SwarmRetentionDays)
	}
}

// swarm_idle_reap_minutes stops processes, so it ships off and only the user
// layer can turn it on. An unset key, zero, a negative value and an
// unreadable config all read as off.
func TestConfigSwarmIdleReapIsUserLayerAndOffByDefault(t *testing.T) {
	home := testsupport.TempDir(t)
	t.Setenv("TERVA_HOME", home)

	if err := SaveConfig(Config{}); err != nil {
		t.Fatal(err)
	}
	if got := SwarmIdleReapAfter(); got != 0 {
		t.Fatalf("SwarmIdleReapAfter() with no key = %v, want 0 (off)", got)
	}

	forty := 45
	if err := SaveConfig(Config{SwarmIdleReapMinutes: &forty}); err != nil {
		t.Fatal(err)
	}
	if got := SwarmIdleReapAfter(); got != 45*time.Minute {
		t.Fatalf("SwarmIdleReapAfter() at 45 = %v, want 45m", got)
	}

	for _, off := range []int{0, -5} {
		if err := SaveConfig(Config{SwarmIdleReapMinutes: &off}); err != nil {
			t.Fatal(err)
		}
		if got := SwarmIdleReapAfter(); got != 0 {
			t.Fatalf("SwarmIdleReapAfter() at %d = %v, want 0 (off)", off, got)
		}
	}

	// A config that does not parse is not a request to stop processes.
	if err := os.WriteFile(filepath.Join(home, "config.json"), []byte(`{"swarm_idle_reap_minutes": 5,`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := SwarmIdleReapAfter(); got != 0 {
		t.Fatalf("SwarmIdleReapAfter() on a broken config = %v, want 0 (off)", got)
	}

	// The project layer has no field for it, so a cloned repository's
	// .terva/config.json cannot turn it on.
	if _, ok := reflect.TypeOf(ProjectConfig{}).FieldByName("SwarmIdleReapMinutes"); ok {
		t.Fatal("ProjectConfig carries SwarmIdleReapMinutes, so a project could stop sub-agents")
	}
	var c Config
	if err := json.Unmarshal([]byte(`{"swarm_idle_reap_minutes":20}`), &c); err != nil {
		t.Fatal(err)
	}
	if c.SwarmIdleReapMinutes == nil || *c.SwarmIdleReapMinutes != 20 {
		t.Fatalf("parsed SwarmIdleReapMinutes = %v; want 20", c.SwarmIdleReapMinutes)
	}
}

// TestConfigSwarmWorktreesRoundTrip verifies the swarm_worktrees key
// survives a SaveConfig/LoadConfig round trip and parses from JSON.
func TestConfigSwarmWorktreesRoundTrip(t *testing.T) {
	t.Setenv("TERVA_HOME", testsupport.TempDir(t))

	// Absent in JSON => nil pointer (off).
	if err := SaveConfig(Config{}); err != nil {
		t.Fatal(err)
	}
	got, err := LoadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if got.SwarmWorktrees != nil {
		t.Fatalf("SwarmWorktrees = %v; want nil when absent", *got.SwarmWorktrees)
	}

	// Explicit true survives the round trip.
	on := true
	if err := SaveConfig(Config{SwarmWorktrees: &on}); err != nil {
		t.Fatal(err)
	}
	got, err = LoadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if got.SwarmWorktrees == nil || !*got.SwarmWorktrees {
		t.Fatalf("SwarmWorktrees = %v; want a non-nil true", got.SwarmWorktrees)
	}

	// And it parses from a raw JSON config using the snake_case key.
	var c Config
	if err := json.Unmarshal([]byte(`{"swarm_worktrees":true}`), &c); err != nil {
		t.Fatal(err)
	}
	if c.SwarmWorktrees == nil || !*c.SwarmWorktrees {
		t.Fatalf("parsed SwarmWorktrees = %v; want true", c.SwarmWorktrees)
	}
}

// TestGlobalUserName_SurvivesProjectScope: the preferred user name reads from
// and writes to the user's real GLOBAL home even when project-scoped mode has
// redirected TERVA_HOME into a repo — so a character card's {{user}} is stable
// across projects and the answer is never saved into the repo.
func TestGlobalUserName_SurvivesProjectScope(t *testing.T) {
	globalDir := testsupport.TempDir(t)
	scopedDir := testsupport.TempDir(t)
	t.Setenv("TERVA_HOME", scopedDir) // the redirected (project-local) home

	// Different names in the scoped home and the real global home.
	if err := SaveConfig(Config{UserName: "ScopedName"}); err != nil { // -> TERVA_HOME (scoped)
		t.Fatal(err)
	}
	if err := saveConfigAt(globalDir, Config{UserName: "GlobalName"}); err != nil {
		t.Fatal(err)
	}

	// Simulate project-scoped mode pinning the real global home.
	prev := PinnedGlobalHome
	PinnedGlobalHome = globalDir
	t.Cleanup(func() { PinnedGlobalHome = prev })

	// Reads come from the global home, not the redirected one.
	if got := GlobalUserPreferences().UserName; got != "GlobalName" {
		t.Errorf("global pref under scoping = %q, want GlobalName", got)
	}
	// Writes go to the global home; the scoped home is left untouched.
	if err := SetGlobalUserName("Updated"); err != nil {
		t.Fatal(err)
	}
	if c, _ := loadConfigAt(globalDir); c.UserName != "Updated" {
		t.Errorf("global config not updated: %q", c.UserName)
	}
	if c, _ := loadConfigAt(scopedDir); c.UserName != "ScopedName" {
		t.Errorf("scoped home should be untouched: %q", c.UserName)
	}
}

// TestResolveConfigUserName_GlobalAndTrustedOverride: user_name resolves from
// the global config, and a TRUSTED project may override it (an untrusted one
// cannot — same gate as provider/model).
func TestResolveConfigUserName_GlobalAndTrustedOverride(t *testing.T) {
	t.Setenv("TERVA_HOME", testsupport.TempDir(t))
	if err := SaveConfig(Config{UserName: "GlobalName"}); err != nil {
		t.Fatal(err)
	}
	repo := testsupport.TempDir(t)
	writeProjectConfig(t, repo, `{"user_name":"ProjectName"}`)

	if got := ResolveConfig(repo, true).UserName; got != "ProjectName" {
		t.Errorf("trusted project should override: got %q, want ProjectName", got)
	}
	if got := ResolveConfig(repo, false).UserName; got != "GlobalName" {
		t.Errorf("untrusted project override should be dropped: got %q, want GlobalName", got)
	}

	// A project that sets no user_name leaves the global preference standing.
	repo2 := testsupport.TempDir(t)
	writeProjectConfig(t, repo2, `{"context_files":["x.md"]}`)
	if got := ResolveConfig(repo2, true).UserName; got != "GlobalName" {
		t.Errorf("no project user_name: global should stand, got %q", got)
	}
}

// TestRaatiProfileLevelParsing: the level field takes 0-2, "auto", or
// "auto:N" — the ceiling collapses an auto profile to one provider's
// ladder even when cross-provider seats exist.
func TestRaatiProfileLevelParsing(t *testing.T) {
	parse := func(raw string) (RaatiProfileLevel, error) {
		var l RaatiProfileLevel
		err := json.Unmarshal([]byte(raw), &l)
		return l, err
	}
	if l, err := parse(`2`); err != nil || l.Value == nil || *l.Value != 2 || l.Auto {
		t.Errorf("numeric = %+v, %v", l, err)
	}
	if l, err := parse(`"auto"`); err != nil || !l.Auto || l.Ceiling != 2 {
		t.Errorf("auto = %+v, %v", l, err)
	}
	if l, err := parse(`"auto:1"`); err != nil || !l.Auto || l.Ceiling != 1 {
		t.Errorf("auto:1 = %+v, %v", l, err)
	}
	for _, bad := range []string{`"auto:3"`, `"max"`, `true`} {
		if _, err := parse(bad); err == nil {
			t.Errorf("%s parsed without error", bad)
		}
	}
	// Round-trip: a rewritten config must not corrupt the field.
	for _, raw := range []string{`2`, `"auto"`, `"auto:1"`} {
		l, _ := parse(raw)
		out, err := json.Marshal(l)
		if err != nil || string(out) != raw {
			t.Errorf("round-trip %s -> %s (%v)", raw, out, err)
		}
	}
}

// lazy_tools is DEFAULT ON (2026-08-01). A tri-state is what makes that
// expressible: with the old plain bool, "the user wrote false" and "the user
// wrote nothing" were the same value, so a default-on knob could not be
// switched off at all.
//
// Pinned here rather than left implicit because a default is exactly the kind
// of thing a later refactor flips back without noticing — the field is written
// from a settings toggle, read in four places, and nothing else asserts which
// way an absent key falls.
func TestLazyToolsDefaultsOnAndExplicitFalseWins(t *testing.T) {
	var unset Config
	if !unset.LazyToolsOn() {
		t.Error("an absent lazy_tools must mean ON — that is the shipped default")
	}

	off := false
	if (Config{LazyTools: &off}).LazyToolsOn() {
		t.Error(`an explicit "lazy_tools": false must beat the default`)
	}

	on := true
	if !(Config{LazyTools: &on}).LazyToolsOn() {
		t.Error(`an explicit "lazy_tools": true must stay on`)
	}

	// The tri-state has to survive the JSON round trip in both non-default
	// directions, since that is how the settings toggle persists it.
	for _, tc := range []struct {
		name string
		raw  string
		want bool
	}{
		{"absent", `{}`, true},
		{"explicit false", `{"lazy_tools":false}`, false},
		{"explicit true", `{"lazy_tools":true}`, true},
	} {
		var c Config
		if err := json.Unmarshal([]byte(tc.raw), &c); err != nil {
			t.Fatalf("%s: unmarshal: %v", tc.name, err)
		}
		if got := c.LazyToolsOn(); got != tc.want {
			t.Errorf("%s: LazyToolsOn() = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// StatusLineMaxWidth resolves the status-bar cap in exactly one place.
// The uncapped default is a decision (see the constant's comment and
// docs/proposals/tui-status-line-v3.md); this pin fails on a silent
// change to it, and on the explicit cap ceasing to work.
func TestStatusLineMaxWidth(t *testing.T) {
	for _, tc := range []struct {
		name string
		raw  string
		want int
	}{
		{"absent block", `{}`, 0},
		{"absent key", `{"status_line":{}}`, 0},
		{"explicit zero is uncapped", `{"status_line":{"max_width":0}}`, 0},
		{"negative normalises to uncapped", `{"status_line":{"max_width":-5}}`, 0},
		{"explicit value passes through", `{"status_line":{"max_width":100}}`, 100},
	} {
		var c Config
		if err := json.Unmarshal([]byte(tc.raw), &c); err != nil {
			t.Fatalf("%s: unmarshal: %v", tc.name, err)
		}
		if got := c.StatusLineMaxWidth(); got != tc.want {
			t.Errorf("%s: StatusLineMaxWidth() = %d, want %d", tc.name, got, tc.want)
		}
	}
}
