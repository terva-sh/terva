package tools

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"terva.sh/terva/packages/core"
)

// TestEveryToolInPackageDeclaresPermissionMeta is an AST census over package
// tools: every concrete core.Tool type (identified by having Name, Description,
// Schema, and Execute methods) must declare PermissionMeta() so no new tool can
// silently fall through as foreign without an explicit classification decision.
func TestEveryToolInPackageDeclaresPermissionMeta(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	methods := map[string]map[string]bool{}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".go") || strings.HasSuffix(e.Name(), "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, e.Name(), nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", e.Name(), err)
		}
		for _, decl := range f.Decls {
			fd, ok := decl.(*ast.FuncDecl)
			if !ok || fd.Recv == nil || len(fd.Recv.List) != 1 {
				continue
			}
			recv := recvTypeName(fd.Recv.List[0].Type)
			if recv == "" {
				continue
			}
			if methods[recv] == nil {
				methods[recv] = map[string]bool{}
			}
			methods[recv][fd.Name.Name] = true
		}
	}

	toolCount := 0
	for typ, m := range methods {
		if m["Name"] && m["Description"] && m["Schema"] && m["Execute"] {
			toolCount++
			if !m["PermissionMeta"] {
				t.Errorf("core.Tool type %s does not implement PermissionMeta() core.ToolPermissionMeta", typ)
			}
		}
	}
	if toolCount < 50 {
		t.Fatalf("AST census found only %d tools in %s — scan may be broken", toolCount, filepath.Base("."))
	}
}

func recvTypeName(expr ast.Expr) string {
	switch e := expr.(type) {
	case *ast.StarExpr:
		return recvTypeName(e.X)
	case *ast.Ident:
		return e.Name
	default:
		return ""
	}
}

// TestBuiltinToolsCatalogIsUniqueAndConsistent verifies that BuiltinTools
// contains no duplicate tool names, every entry implements
// core.ToolPermissionMetadata, and sibling types sharing one tool name agree
// on their PermissionMeta.
func TestBuiltinToolsCatalogIsUniqueAndConsistent(t *testing.T) {
	seen := map[string]bool{}
	for _, tl := range BuiltinTools() {
		if tl == nil {
			t.Fatal("BuiltinTools contains a nil entry")
		}
		name := tl.Name()
		if name == "" {
			t.Fatalf("BuiltinTools entry %T has an empty Name()", tl)
		}
		if seen[name] {
			t.Errorf("BuiltinTools lists %q more than once", name)
		}
		seen[name] = true
		if _, ok := tl.(core.ToolPermissionMetadata); !ok {
			t.Errorf("BuiltinTools entry %q (%T) does not implement core.ToolPermissionMetadata", name, tl)
		}
	}

	// Sibling implementations sharing a tool name must declare identical
	// permission metadata so direct-tool checks and name-based checks never
	// disagree.
	groups := [][]core.Tool{
		{&TalkootRosterTool{}, &TalkootManagerRosterTool{}, &TalkootRecruitRosterTool{}},
		{&TalkootProposeTool{}, &TalkootManagerProposeTool{}, &TalkootRecruitProposeTool{}},
		{&TalkootWakeTool{}, &TalkootRunWakeTool{}},
	}
	for _, group := range groups {
		want := core.PermissionMetaOf(group[0])
		for _, sibling := range group[1:] {
			if got := core.PermissionMetaOf(sibling); got != want {
				t.Errorf("%T.PermissionMeta() = %+v, want %+v (matching %T)", sibling, got, want, group[0])
			}
		}
	}
}
