// Command terva-ctrlproto-gen generates the ctrlproto TypeScript wire types,
// the ctrlclient optional-controller forwarders, and the web client's canonical
// slash-command metadata directly from Go sources.
//
// Generated files:
//   - packages/agent/ctrlproto/ctrlclient/controllers_gen.go
//   - packages/agent/web/client/src/platform/ctrlproto/types.ts
//   - packages/agent/web/client/src/platform/ctrlproto/slash_gen.ts
//
// Usage:
//
//	go run ./cmd/terva-ctrlproto-gen          # regenerate files in place
//	go run ./cmd/terva-ctrlproto-gen -check   # fail if any generated file is stale
package main

import (
	"bytes"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

type generatedFile struct {
	relPath string
	content []byte
}

func main() {
	check := flag.Bool("check", false, "verify generated files match fresh output without writing")
	rootFlag := flag.String("root", "", "repository root directory (defaults to searching upward for go.mod)")
	flag.Parse()

	root := *rootFlag
	if root == "" {
		var err error
		root, err = findRepoRoot()
		if err != nil {
			fmt.Fprintf(os.Stderr, "terva-ctrlproto-gen: %v\n", err)
			os.Exit(2)
		}
	}

	if err := run(root, *check); err != nil {
		fmt.Fprintf(os.Stderr, "terva-ctrlproto-gen: %v\n", err)
		os.Exit(1)
	}
}

func run(root string, check bool) error {
	files, err := generateAll(root)
	if err != nil {
		return err
	}

	if check {
		var stale []string
		for _, gf := range files {
			abs := filepath.Join(root, filepath.FromSlash(gf.relPath))
			existing, err := os.ReadFile(abs)
			if err != nil {
				stale = append(stale, fmt.Sprintf("stale: %s (%v)", gf.relPath, err))
				continue
			}
			if !bytes.Equal(existing, gf.content) {
				stale = append(stale, fmt.Sprintf("stale: %s (%s)", gf.relPath, firstDiff(gf.content, existing)))
			}
		}
		if len(stale) > 0 {
			return fmt.Errorf("%s\n%d file(s) out of date — run `go run ./cmd/terva-ctrlproto-gen`", strings.Join(stale, "\n"), len(stale))
		}
		return nil
	}

	for _, gf := range files {
		abs := filepath.Join(root, filepath.FromSlash(gf.relPath))
		if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
			return fmt.Errorf("mkdir %s: %w", gf.relPath, err)
		}
		if err := os.WriteFile(abs, gf.content, 0o644); err != nil {
			return fmt.Errorf("write %s: %w", gf.relPath, err)
		}
	}
	return nil
}

func generateAll(root string) ([]generatedFile, error) {
	spec, err := parseRepo(root)
	if err != nil {
		return nil, err
	}

	ctrlGo, err := generateCtrlClient(spec)
	if err != nil {
		return nil, fmt.Errorf("ctrlclient forwarders: %w", err)
	}

	typesTS, err := generateTypesTS(spec)
	if err != nil {
		return nil, fmt.Errorf("ctrlproto types.ts: %w", err)
	}

	slashTS, err := generateSlashTS(spec)
	if err != nil {
		return nil, fmt.Errorf("slash_gen.ts: %w", err)
	}

	return []generatedFile{
		{
			relPath: "packages/agent/ctrlproto/ctrlclient/controllers_gen.go",
			content: ctrlGo,
		},
		{
			relPath: "packages/agent/web/client/src/platform/ctrlproto/types.ts",
			content: typesTS,
		},
		{
			relPath: "packages/agent/web/client/src/platform/ctrlproto/slash_gen.ts",
			content: slashTS,
		},
	}, nil
}

func findRepoRoot() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", fmt.Errorf("could not locate go.mod from working directory")
		}
		dir = parent
	}
}

func firstDiff(want, got []byte) string {
	w := strings.Split(string(want), "\n")
	g := strings.Split(string(got), "\n")
	for i := 0; i < len(w) || i < len(g); i++ {
		var wl, gl string
		if i < len(w) {
			wl = w[i]
		}
		if i < len(g) {
			gl = g[i]
		}
		if wl != gl {
			return fmt.Sprintf("first diff at line %d: expected %q, got %q", i+1, wl, gl)
		}
	}
	return "files differ"
}
