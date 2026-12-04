package main

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"terva.sh/terva/packages/testsupport"
)

func repoRoot(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	return filepath.Clean(filepath.Join(filepath.Dir(file), "..", ".."))
}

func TestCheckPassesOnCurrentTree(t *testing.T) {
	root := repoRoot(t)
	if err := run(root, true); err != nil {
		t.Fatalf("ctrlproto generator check failed on current tree: %v", err)
	}
}

// The -check gate compares each output with the generator's LF bytes. A
// Windows checkout converts an unpinned file to CRLF, and the gate then calls
// a correct file stale. That failed the v0.144.0 release gate on all three
// outputs. Each output needs its own eol=lf line in .gitattributes.
func TestEveryOutputIsPinnedToLF(t *testing.T) {
	root := repoRoot(t)
	attrs, err := os.ReadFile(filepath.Join(root, ".gitattributes"))
	if err != nil {
		t.Fatal(err)
	}
	pinned := map[string]bool{}
	for _, line := range strings.Split(string(attrs), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 || strings.HasPrefix(fields[0], "#") {
			continue
		}
		for _, attr := range fields[1:] {
			if attr == "eol=lf" {
				pinned[fields[0]] = true
			}
		}
	}
	files, err := generateAll(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, gf := range files {
		if !pinned[gf.relPath] {
			t.Errorf(".gitattributes has no line %q, so a Windows checkout marks the file stale", gf.relPath+" text eol=lf")
		}
	}
}

func TestCheckDetectsDriftAndWriteRestoresFreshness(t *testing.T) {
	root := repoRoot(t)
	outputs, err := generateAll(root)
	if err != nil {
		t.Fatalf("generateAll: %v", err)
	}
	if len(outputs) != 3 {
		t.Fatalf("expected 3 generated outputs, got %d", len(outputs))
	}

	// Build a minimal shadow tree in a temp dir by copying the small set of Go
	// source files parsed by the generator, avoiding os.Symlink (which requires
	// elevated privileges or Developer Mode on Windows).
	tmp := testsupport.TempDir(t)
	copyFile := func(rel string) {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(root, rel))
		if err != nil {
			t.Fatalf("read %s: %v", rel, err)
		}
		dst := filepath.Join(tmp, rel)
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", dst, err)
		}
		if err := os.WriteFile(dst, data, 0o644); err != nil {
			t.Fatalf("write %s: %v", dst, err)
		}
	}
	for _, rel := range []string{
		filepath.Join("packages", "core", "wire.go"),
		filepath.Join("packages", "agent", "workflow", "runs", "record.go"),
		filepath.Join("packages", "agent", "workspace", "workspace_modelparams.go"),
		filepath.Join("packages", "agent", "slash", "slash.go"),
	} {
		copyFile(rel)
	}
	ctrlSrcDir := filepath.Join(root, "packages", "agent", "ctrlproto")
	entries, err := os.ReadDir(ctrlSrcDir)
	if err != nil {
		t.Fatalf("readdir ctrlproto: %v", err)
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".go") || strings.HasSuffix(e.Name(), "_test.go") {
			continue
		}
		copyFile(filepath.Join("packages", "agent", "ctrlproto", e.Name()))
	}

	// Initially outputs do not exist -> -check must fail.
	if err := run(tmp, true); err == nil {
		t.Fatal("expected -check to fail when generated files are missing")
	}

	// Write mode creates all outputs -> -check must pass.
	if err := run(tmp, false); err != nil {
		t.Fatalf("write mode failed: %v", err)
	}
	if err := run(tmp, true); err != nil {
		t.Fatalf("-check failed right after write: %v", err)
	}

	// Mutate one generated file -> -check must fail naming that file.
	staleRel := outputs[1].relPath
	staleAbs := filepath.Join(tmp, filepath.FromSlash(staleRel))
	if err := os.WriteFile(staleAbs, append(outputs[1].content, []byte("\n// drift\n")...), 0o644); err != nil {
		t.Fatalf("corrupt %s: %v", staleRel, err)
	}
	err = run(tmp, true)
	if err == nil {
		t.Fatalf("expected -check to detect drift in %s", staleRel)
	}
	if !strings.Contains(err.Error(), staleRel) {
		t.Fatalf("drift error did not name %s: %v", staleRel, err)
	}
}

func TestTSGenPreservesStringEncodedAndNullablePointers(t *testing.T) {
	root := repoRoot(t)
	outputs, err := generateAll(root)
	if err != nil {
		t.Fatalf("generateAll: %v", err)
	}
	var typesTS string
	for _, out := range outputs {
		if strings.HasSuffix(filepath.ToSlash(out.relPath), "ctrlproto/types.ts") {
			typesTS = string(out.content)
			break
		}
	}
	if typesTS == "" {
		t.Fatal("generated outputs missing ctrlproto/types.ts")
	}

	// TalkootTraceResult.Seed is `uint64` with `json:"seed,string"` to preserve
	// 64-bit precision across JS's 53-bit number limit.
	wantSeedBlock := "export interface TalkootTraceResult {\n  member: string\n  seed: string\n  entries: TalkootTraceEntry[]\n}"
	if !strings.Contains(typesTS, wantSeedBlock) {
		t.Fatalf("TalkootTraceResult did not preserve string-encoded seed:\nwant substring:\n%s", wantSeedBlock)
	}

	// GoalResult.Goal is `*GoalView` without omitempty: encoding/json sends
	// `{"goal": null}` when a session has never had a goal.
	wantGoalBlock := "export interface GoalResult {\n  goal: GoalView | null\n}"
	if !strings.Contains(typesTS, wantGoalBlock) {
		t.Fatalf("GoalResult did not preserve nullable pointer field:\nwant substring:\n%s", wantGoalBlock)
	}
}
