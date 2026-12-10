package tools

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"terva.sh/terva/packages/agent/tools/resultcap"
	"terva.sh/terva/packages/provider"
	"terva.sh/terva/packages/testsupport"
)

// TKT-01M8T2N0SA: a command that writes past the spill cap runs to its end.
// The spill file stops at the cap, the inline view keeps its head and tail,
// and the footer says the file stops short.
func TestABashCommandRunsOnPastTheSpillCap(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("posix shell only")
	}
	old := resultcap.SpillCap
	resultcap.SpillCap = 1 << 20
	t.Cleanup(func() { resultcap.SpillCap = old })

	dir := testsupport.TempDir(t)
	marker := filepath.Join(dir, "marker")
	tool := &BashTool{CWD: dir}
	// 3 MiB of output between a first and a last line, then a file that
	// only exists if the shell got past the output.
	res, err := tool.Execute(context.Background(), mustJSON(t, map[string]any{
		"command": "echo FIRST-LINE; yes | head -c 3145728; echo; echo LAST-LINE; touch marker",
		"timeout": 60,
	}), nil)
	if err != nil {
		t.Fatal(err)
	}
	d := res.Details.(map[string]any)
	if code := d["exit_code"]; code != 0 {
		t.Fatalf("exit code %v; want 0", code)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("the command stopped before its last step: %v", err)
	}
	path, _ := d["full_output_path"].(string)
	if path == "" {
		t.Fatal("no spill file for a cut output")
	}
	t.Cleanup(func() { _ = os.Remove(path) })
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	// Control: the file holds the cap, so the stream did reach it.
	if info.Size() != resultcap.SpillCap {
		t.Errorf("the spill file holds %d bytes; want the cap, %d", info.Size(), resultcap.SpillCap)
	}
	if d["spill_capped"] != true {
		t.Errorf("spill_capped = %v; want true", d["spill_capped"])
	}
	text := res.Content[0].(provider.TextBlock).Text
	for _, want := range []string{"FIRST-LINE", "LAST-LINE", "[terva removed", "the full output file stops at 1 MiB"} {
		if !strings.Contains(text, want) {
			t.Errorf("the result lacks %q", want)
		}
	}
}

// Under the cap, the footer says nothing new and spill_capped is false.
func TestABashSpillUnderTheCapAddsNoNote(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("posix shell only")
	}
	tool := &BashTool{CWD: testsupport.TempDir(t)}
	res, err := tool.Execute(context.Background(), mustJSON(t, map[string]any{
		"command": "yes | head -n 40000",
	}), nil)
	if err != nil {
		t.Fatal(err)
	}
	d := res.Details.(map[string]any)
	if path, _ := d["full_output_path"].(string); path != "" {
		t.Cleanup(func() { _ = os.Remove(path) })
	} else {
		t.Fatal("no spill file for a cut output")
	}
	if d["spill_capped"] != false {
		t.Errorf("spill_capped = %v; want false", d["spill_capped"])
	}
	if strings.Contains(res.Content[0].(provider.TextBlock).Text, "stops at") {
		t.Error("a spill under the cap names the cap")
	}
}
