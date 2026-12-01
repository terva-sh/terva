package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"terva.sh/terva/packages/agent/config"
	"terva.sh/terva/packages/agent/swarm"
	"terva.sh/terva/packages/agent/tools"
	"terva.sh/terva/packages/provider"
	"terva.sh/terva/packages/testsupport"
)

// captureSession runs `terva session ...` and returns what it printed.
func captureSession(t *testing.T, args ...string) (string, error) {
	t.Helper()
	var out bytes.Buffer
	prevOut, prevHelp := sessionOut, helpOut
	sessionOut, helpOut = &out, io.Discard
	t.Cleanup(func() { sessionOut, helpOut = prevOut, prevHelp })
	handled, err := runSessionCommand(append([]string{"session"}, args...))
	if !handled {
		t.Fatalf("session did not claim %v", args)
	}
	return out.String(), err
}

// toolText runs the session_inspect tool itself, the reference the command
// must match byte for byte.
func toolText(t *testing.T, args map[string]any) string {
	t.Helper()
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(args)
	tool := &tools.SessionInspectTool{TervaHome: os.Getenv("TERVA_HOME"), CWD: cwd}
	res, err := tool.Execute(context.Background(), raw, nil)
	if err != nil || res.IsError {
		t.Fatalf("tool: err=%v isErr=%v", err, res.IsError)
	}
	var b strings.Builder
	for _, c := range res.Content {
		if tb, ok := c.(provider.TextBlock); ok {
			b.WriteString(tb.Text)
		}
	}
	return strings.TrimRight(b.String(), "\n") + "\n"
}

func TestSessionInspectPrintsWhatTheToolPrints(t *testing.T) {
	id, _ := lockCmdFixture(t)
	for _, c := range []struct {
		flags []string
		args  map[string]any
	}{
		{nil, map[string]any{"session_id": id}},
		{[]string{"--stats"}, map[string]any{"session_id": id, "stats": true}},
		{[]string{"--kinds", "message", "--limit", "5"}, map[string]any{"session_id": id, "event_kinds": []string{"message"}, "limit": 5}},
		{[]string{"--kinds=message", "--expand", "-1"}, map[string]any{"session_id": id, "event_kinds": []string{"message"}, "expand": -1}},
	} {
		got, err := captureSession(t, append([]string{"inspect", id}, c.flags...)...)
		if err != nil {
			t.Fatalf("%v: %v", c.flags, err)
		}
		if want := toolText(t, c.args); got != want {
			t.Errorf("%v: the command and the tool differ\ncommand:\n%s\ntool:\n%s", c.flags, got, want)
		}
	}
}

// An id resolves the way the tool resolves it: this project, then a swarm
// sub-agent. A path reads the file.
func TestSessionInspectResolvesIdsAndPaths(t *testing.T) {
	id, path := lockCmdFixture(t)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	child := "reviewer-123456"
	cp := swarm.AgentSessionPath(swarm.DefaultRoot(os.Getenv("TERVA_HOME")), child)
	if err := os.MkdirAll(filepath.Dir(cp), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cp, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, target := range []string{id, child, path} {
		out, err := captureSession(t, "inspect", target, "--kinds", "message")
		if err != nil {
			t.Fatalf("inspect %s: %v", target, err)
		}
		if !strings.Contains(out, "u0") {
			t.Errorf("inspect %s did not show the transcript:\n%s", target, out)
		}
	}
	if _, err := captureSession(t, "inspect", "no-such-session"); err == nil || !strings.Contains(err.Error(), "no such session") {
		t.Errorf("an unknown id: %v", err)
	}
}

// The router returns before any mode starts, so a bad argument is an error and
// never the TUI.
func TestSessionInspectRefusesBadArguments(t *testing.T) {
	id, _ := lockCmdFixture(t)
	for _, args := range [][]string{
		{"inspect"},
		{"inspect", id, "--bogus"},
		{"inspect", id, "--limit", "many"},
		{"inspect", id, "--limit"},
		{"inspect", id, "other"},
		{"inspect", id, "--expand", "1", "--limit", "3"},
		{"export", id},
		{"export", id, "dest", "--bogus"},
	} {
		if _, err := captureSession(t, args...); err == nil {
			t.Errorf("%v was accepted", args)
		}
	}
}

// enableExport turns on session_export_enabled in the test's user layer.
func enableExport(t *testing.T) {
	t.Helper()
	on := true
	if err := config.SaveConfig(config.Config{SessionExportEnabled: &on}); err != nil {
		t.Fatal(err)
	}
}

// Export copies transcripts unredacted, so it stays off until the user layer
// turns it on. The refusal names the key, and nothing is written.
func TestSessionExportIsOffUntilTheUserTurnsItOn(t *testing.T) {
	id, _ := lockCmdFixture(t)
	dest := testsupport.TempDir(t)
	for _, cfg := range []config.Config{{}, {SessionExportEnabled: new(bool)}} {
		if err := config.SaveConfig(cfg); err != nil {
			t.Fatal(err)
		}
		_, err := captureSession(t, "export", id, dest)
		if err == nil || !strings.Contains(err.Error(), "session_export_enabled") {
			t.Fatalf("export with the key %v: %v, want a refusal that names the key", cfg.SessionExportEnabled, err)
		}
		if _, err := os.Lstat(filepath.Join(dest, id)); err == nil {
			t.Fatal("a refused export wrote files")
		}
	}
	// inspect needs no key.
	if _, err := captureSession(t, "inspect", id); err != nil {
		t.Fatalf("inspect with export off: %v", err)
	}
	enableExport(t)
	if _, err := captureSession(t, "export", id, dest); err != nil {
		t.Fatalf("export with the key on: %v", err)
	}
}

func TestSessionExportCopiesRegularFilesOnly(t *testing.T) {
	lockCmdFixture(t)
	enableExport(t)
	home := os.Getenv("TERVA_HOME")
	child := "reader-940294"
	cp := swarm.AgentSessionPath(swarm.DefaultRoot(home), child)
	dir := filepath.Dir(cp)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		"session.json":           `{"type":"header"}` + "\n",
		"events.jsonl":           `{"type":"task_end","time":"2026-11-28T00:00:00Z"}` + "\n",
		"meta.json":              `{"id":"reader-940294"}`,
		"session.json.lock.json": `{"holder":"terva"}`,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	socket := false
	if l, err := net.Listen("unix", filepath.Join(dir, "in")); err == nil {
		defer l.Close()
		socket = true
	}

	dest := testsupport.TempDir(t)
	out, err := captureSession(t, "export", child, dest)
	if err != nil {
		t.Fatalf("export: %v", err)
	}
	got := filepath.Join(dest, child)
	raw, err := os.ReadFile(filepath.Join(got, exportManifestName))
	if err != nil {
		t.Fatalf("no manifest: %v\n%s", err, out)
	}
	var m exportManifest
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	if want := []string{"events.jsonl", "meta.json", "session.json"}; !slices.Equal(m.Files, want) {
		t.Errorf("copied %v, want %v", m.Files, want)
	}
	if m.Kind != "sub-agent" || m.ID != child || m.Host == "" || m.CopiedAt.IsZero() {
		t.Errorf("manifest = %+v", m)
	}
	skipped := strings.Join(m.Skipped, "\n")
	if !strings.Contains(skipped, "session.json.lock.json: lock file") {
		t.Errorf("the lock file was not skipped: %v", m.Skipped)
	}
	if socket && !strings.Contains(skipped, "in: socket") {
		t.Errorf("the socket was not skipped: %v", m.Skipped)
	}
	for _, name := range []string{"session.json.lock.json", "in"} {
		if _, err := os.Lstat(filepath.Join(got, name)); err == nil {
			t.Errorf("%s was copied", name)
		}
	}
	if b, _ := os.ReadFile(filepath.Join(got, "events.jsonl")); !strings.Contains(string(b), "task_end") {
		t.Errorf("events.jsonl copy is wrong: %q", b)
	}

	// A second export to the same place refuses rather than mixing copies.
	if _, err := captureSession(t, "export", child, dest); err == nil {
		t.Error("a second export over the first was accepted")
	}

	// By path, the same sub-agent exports the same evidence.
	byPath := testsupport.TempDir(t)
	if _, err := captureSession(t, "export", cp, byPath); err != nil {
		t.Fatalf("export by path: %v", err)
	}
	raw, err = os.ReadFile(filepath.Join(byPath, child, exportManifestName))
	if err != nil {
		t.Fatalf("no manifest for the export by path: %v", err)
	}
	var pm exportManifest
	if err := json.Unmarshal(raw, &pm); err != nil {
		t.Fatal(err)
	}
	if pm.Kind != "sub-agent" || pm.ID != child || !slices.Equal(pm.Files, m.Files) {
		t.Errorf("by path: kind %q id %q files %v; want sub-agent %s %v", pm.Kind, pm.ID, pm.Files, child, m.Files)
	}
}

// TERVA_HOME comes from the environment, so the gate's config could sit in a
// directory the caller controls. The source must then lie inside that home:
// a transcript outside it, or a link out of it, is refused.
func TestSessionExportCopiesOnlyFromTheTervaHome(t *testing.T) {
	_, path := lockCmdFixture(t)
	enableExport(t)
	outside := testsupport.TempDir(t)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	stray := filepath.Join(outside, "agents", "x-1", "session.json")
	if err := os.MkdirAll(filepath.Dir(stray), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(stray, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	dest := testsupport.TempDir(t)
	if _, err := captureSession(t, "export", stray, dest); err == nil || !strings.Contains(err.Error(), "outside") {
		t.Fatalf("export from outside the home: %v, want a refusal", err)
	}

	// A directory inside the home that links out of it is refused too.
	link := filepath.Join(os.Getenv("TERVA_HOME"), "swarm", "agents", "x-2")
	if err := os.MkdirAll(filepath.Dir(link), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Dir(stray), link); err != nil {
		t.Skipf("no symlinks here: %v", err)
	}
	if _, err := captureSession(t, "export", filepath.Join(link, "session.json"), dest); err == nil || !strings.Contains(err.Error(), "outside") {
		t.Fatalf("export through a link out of the home: %v, want a refusal", err)
	}
	if entries, _ := os.ReadDir(dest); len(entries) != 0 {
		t.Fatalf("a refused export wrote %d entries", len(entries))
	}
}

// The file opened must be the one the caller classified. An entry swapped
// between the Lstat and the open is refused, not followed.
func TestCopyRegularRefusesASwappedFile(t *testing.T) {
	dir := testsupport.TempDir(t)
	a, b := filepath.Join(dir, "a"), filepath.Join(dir, "b")
	for _, p := range []string{a, b} {
		if err := os.WriteFile(p, []byte(p), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	seen, err := os.Lstat(a)
	if err != nil {
		t.Fatal(err)
	}
	if err := copyRegular(b, seen, filepath.Join(dir, "copy")); err == nil || !strings.Contains(err.Error(), "changed") {
		t.Fatalf("a swapped file: %v, want a refusal", err)
	}
	if _, err := os.Lstat(filepath.Join(dir, "copy")); err == nil {
		t.Fatal("a refused copy wrote the destination")
	}
	if err := copyRegular(a, seen, filepath.Join(dir, "copy")); err != nil {
		t.Fatalf("the same file: %v", err)
	}
}

// A project session copies its transcript and the sidecars that exist.
func TestSessionExportCopiesAProjectSession(t *testing.T) {
	id, _ := lockCmdFixture(t)
	enableExport(t)
	dest := testsupport.TempDir(t)
	if _, err := captureSession(t, "export", id, dest); err != nil {
		t.Fatalf("export: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dest, id, id+".jsonl")); err != nil {
		t.Errorf("the transcript was not copied: %v", err)
	}
	raw, _ := os.ReadFile(filepath.Join(dest, id, exportManifestName))
	if !strings.Contains(string(raw), `"kind": "session"`) {
		t.Errorf("manifest: %s", raw)
	}
}
