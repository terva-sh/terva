package agent

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mattn/go-runewidth"

	"terva.sh/terva/packages/testsupport"
)

// `terva ext list` shows each extension's manifest description. The manifest
// is third-party text, so a control sequence in it must not reach the
// terminal, and a newline must not split the extension across two rows.
func TestExtListShowsSanitizedDescription(t *testing.T) {
	home := testsupport.TempDir(t)
	t.Setenv("TERVA_HOME", home)
	t.Chdir(testsupport.TempDir(t)) // no project extensions

	writeManifest := func(dir, body string) {
		t.Helper()
		d := filepath.Join(home, "extensions", dir)
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(d, "extension.json"), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	writeManifest("index", `{"name":"index","version":"1.0","description":"indexes\u001b]0;pwned\u0007 the\nrepo\u001b[2J"}`)
	writeManifest("plain", `{"name":"plain"}`)
	writeManifest("wordy", `{"name":"wordy","description":"`+strings.Repeat("very long words ", 20)+`"}`)

	var out bytes.Buffer
	if err := writeExtList(&out, collectExtRows()); err != nil {
		t.Fatal(err)
	}
	got := out.String()

	for _, bad := range []string{"\x1b", "\x07", "pwned"} {
		if strings.Contains(got, bad) {
			t.Errorf("listing carries %q from a manifest description:\n%q", bad, got)
		}
	}
	lines := strings.Split(strings.TrimRight(got, "\n"), "\n")
	if len(lines) != 4 {
		t.Fatalf("want a header and one row per extension, got %d lines:\n%s", len(lines), got)
	}
	if !strings.Contains(lines[0], "description") {
		t.Errorf("header should name the description column, got %q", lines[0])
	}
	row := func(name string) string {
		for _, l := range lines[1:] {
			if strings.Fields(l)[1] == name {
				return l
			}
		}
		t.Fatalf("no row for %s:\n%s", name, got)
		return ""
	}
	if !strings.Contains(row("index"), "indexes the repo") {
		t.Errorf("index row should show its one-line description, got %q", row("index"))
	}
	if !strings.Contains(row("wordy"), "…") || strings.Count(row("wordy"), "very long words") > 5 {
		t.Errorf("a long description should be cut with an ellipsis, got %q", row("wordy"))
	}
	// The dir column stays last and aligned whether or not a row has a
	// description.
	dirCol := runewidth.StringWidth(lines[0][:strings.Index(lines[0], "dir")])
	for _, name := range []string{"index", "plain", "wordy"} {
		r := row(name)
		at := strings.Index(r, filepath.Join(home, "extensions", name))
		if at < 0 || runewidth.StringWidth(r[:at]) != dirCol {
			t.Errorf("%s row: dir column misaligned with header:\n%s\n%s", name, lines[0], r)
		}
	}
}
