package agent

import (
	"bytes"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"testing"

	"terva.sh/terva/packages/agent/swarm"
	"terva.sh/terva/packages/testsupport"
)

// stateFixture lays out a TERVA_HOME with one large unreadable sub-agent
// log, one large unreadable transcript, small files in every area, and two
// spill files in a private temp directory. It returns the home, the temp
// directory, and the files it locked.
func stateFixture(t *testing.T) (home, tmp string, locked []string) {
	t.Helper()
	home = filepath.Join(testsupport.TempDir(t), "home")
	tmp = filepath.Join(testsupport.TempDir(t), "tmp")
	write := func(path string, size int64) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		// Truncate leaves a sparse file, so 65 MiB costs no disk.
		if err := os.Truncate(path, size); err != nil {
			t.Fatal(err)
		}
	}
	big := swarm.LargeLogBytes + 1<<20

	agentDir := filepath.Join(home, "swarm", "agents", "fix-auth-1a2b")
	log := filepath.Join(agentDir, "events.jsonl")
	write(log, big)
	meta, _ := json.Marshal(map[string]any{"id": "fix-auth-1a2b", "task": "fix the auth flow", "event_log_path": log})
	if err := os.WriteFile(filepath.Join(agentDir, "meta.json"), meta, 0o600); err != nil {
		t.Fatal(err)
	}
	write(filepath.Join(home, "swarm", "agents", "small-9f9f", "events.jsonl"), 1000)
	transcript := filepath.Join(home, "sessions", "abc123", "20261210-big.jsonl")
	write(transcript, big)
	write(filepath.Join(home, "sessions", "abc123", "20261210-small.jsonl"), 2048)
	write(filepath.Join(home, "swarm", "archive", "old-1", "events.jsonl.gz"), 4096)
	write(filepath.Join(home, "extensions", "web", "manifest.json"), 512)
	write(filepath.Join(tmp, "terva-bash-aaaa.log"), 3<<20)
	write(filepath.Join(tmp, "terva-mcp-bbbb.log"), 1<<20)
	write(filepath.Join(tmp, "unrelated.log"), 5<<20)

	locked = []string{log, transcript}
	for _, p := range locked {
		if err := os.Chmod(p, 0o000); err != nil {
			t.Fatal(err)
		}
		p := p
		t.Cleanup(func() { _ = os.Chmod(p, 0o600) })
	}
	return home, tmp, locked
}

// setTempDir points the OS temp directory at dir on every platform. Unix
// reads TMPDIR, and Windows reads TMP, then TEMP. The tests that call it
// assert that the report names dir, so a variable that did not take fails
// there.
func setTempDir(t *testing.T, dir string) {
	t.Helper()
	for _, k := range []string{"TMPDIR", "TMP", "TEMP"} {
		t.Setenv(k, dir)
	}
}

// An area with an unreadable subdirectory reports its size as a floor, not
// as a complete total.
func TestDoctorSaysASizeIsAFloor(t *testing.T) {
	if runtime.GOOS == "windows" || os.Getuid() == 0 {
		t.Skip("a chmod-based unreadable directory needs non-root unix")
	}
	home := filepath.Join(testsupport.TempDir(t), "home")
	locked := filepath.Join(home, "sessions", "locked")
	if err := os.MkdirAll(locked, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "sessions", "a.jsonl"), []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(locked, "b.jsonl"), []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(locked, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o700) })
	t.Setenv("TERVA_HOME", home)
	setTempDir(t, testsupport.TempDir(t))

	var buf bytes.Buffer
	reportState(&buf)
	out := buf.String()
	if !strings.Contains(out, filepath.Join(home, "sessions")+"  at least 3 B in 1 file(s), 1 entr(ies) unreadable") {
		t.Errorf("the sessions line does not say its size is a floor; got:\n%s", out)
	}
	// The control: a readable area reads as a complete total.
	if strings.Contains(out, filepath.Join(home, "extensions")+"  at least") {
		t.Errorf("an absent area was reported as a floor; got:\n%s", out)
	}
}

func listTree(t *testing.T, roots ...string) []string {
	t.Helper()
	var out []string
	for _, r := range roots {
		_ = filepath.WalkDir(r, func(p string, d fs.DirEntry, err error) error {
			if err == nil {
				out = append(out, p)
			}
			return nil
		})
	}
	sort.Strings(out)
	return out
}

// The state section reports every area, the large log and transcript, and
// the spill files, with what frees each. It reads neither large file: both
// are unreadable, and a control proves it. It deletes nothing.
func TestDoctorReportsStateWithoutReadingOrDeleting(t *testing.T) {
	if runtime.GOOS == "windows" || os.Getuid() == 0 {
		t.Skip("a chmod-based unreadable file needs non-root unix")
	}
	home, tmp, locked := stateFixture(t)
	for _, p := range locked {
		if _, err := os.ReadFile(p); err == nil {
			t.Fatalf("%s is readable, so this test proves nothing", p)
		}
	}
	t.Setenv("TERVA_HOME", home)
	setTempDir(t, tmp)
	before := listTree(t, home, tmp)

	var buf bytes.Buffer
	reportState(&buf)
	out := buf.String()

	for _, want := range []string{
		filepath.Join(home, "sessions") + "  ",
		filepath.Join(home, "swarm", "agents") + "  ",
		filepath.Join(home, "swarm", "archive") + "  ",
		filepath.Join(home, "extensions") + "  ",
		"1 sub-agent event log(s) larger than 64.0 MiB",
		"fix-auth-1a2b  65.0 MiB  \"fix the auth flow\"",
		"/swarm archive <id>",
		"1 session transcript(s) larger than 64.0 MiB",
		"20261210-big.jsonl  65.0 MiB",
		"the /sessions picker",
		"2 terva-*.log file(s), 4.0 MiB in " + tmp,
		"terva ext remove <name>",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("the state section is missing %q; got:\n%s", want, out)
		}
	}
	if strings.Contains(out, "small-9f9f") || strings.Contains(out, "20261210-small") {
		t.Errorf("a small log or transcript was listed as large; got:\n%s", out)
	}
	if after := listTree(t, home, tmp); strings.Join(after, "\n") != strings.Join(before, "\n") {
		t.Errorf("the report changed the tree:\nbefore %v\nafter  %v", before, after)
	}
}

// An empty home reports each area absent and nothing large, and the whole
// doctor report still renders.
func TestDoctorReportsAnEmptyState(t *testing.T) {
	home := filepath.Join(testsupport.TempDir(t), "nope")
	tmp := testsupport.TempDir(t)
	t.Setenv("TERVA_HOME", home)
	setTempDir(t, tmp)
	var buf bytes.Buffer
	if err := runDoctor(&buf, doctorOptions{skipSudo: true}); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	for _, want := range []string{
		filepath.Join(home, "sessions") + "  absent",
		"no sub-agent event log is larger than 64.0 MiB",
		"no session transcript is larger than 64.0 MiB",
		"none in " + tmp,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q; got:\n%s", want, out)
		}
	}
}
