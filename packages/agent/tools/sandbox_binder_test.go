package tools

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Compile-time assertions that every sandbox-holding built-in tool implements
// SandboxBinder.
var (
	_ SandboxBinder = (*ReadTool)(nil)
	_ SandboxBinder = (*WriteTool)(nil)
	_ SandboxBinder = (*EditTool)(nil)
	_ SandboxBinder = (*BashTool)(nil)
	_ SandboxBinder = (*GrepTool)(nil)
	_ SandboxBinder = (*GlobTool)(nil)
	_ SandboxBinder = (*GenerateImageTool)(nil)
	_ SandboxBinder = (*SessionInspectTool)(nil)
	_ SandboxBinder = (*ShareFileTool)(nil)
	_ SandboxBinder = (*ChatSendImageTool)(nil)
	_ SandboxBinder = (*ChatSendFileTool)(nil)
)

// TestSandboxHoldingToolsImplementSandboxBinder scans every non-test Go source
// file in packages/agent/tools and fails if any struct with a *Sandbox field
// does not declare a pointer-receiver SetSandbox(*Sandbox) method. This keeps
// Resolved.UseSandbox from silently missing newly added tools.
func TestSandboxHoldingToolsImplementSandboxBinder(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("readdir: %v", err)
	}

	fset := token.NewFileSet()
	sandboxStructs := map[string]string{} // struct name -> file
	setSandboxRecv := map[string]bool{}

	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, filepath.Clean(name), nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		for _, decl := range file.Decls {
			switch d := decl.(type) {
			case *ast.GenDecl:
				if d.Tok != token.TYPE {
					continue
				}
				for _, spec := range d.Specs {
					ts, ok := spec.(*ast.TypeSpec)
					if !ok {
						continue
					}
					st, ok := ts.Type.(*ast.StructType)
					if !ok {
						continue
					}
					if structHasSandboxField(st) {
						sandboxStructs[ts.Name.Name] = name
					}
				}
			case *ast.FuncDecl:
				if d.Recv == nil || len(d.Recv.List) != 1 || d.Name.Name != "SetSandbox" {
					continue
				}
				recvName := pointerReceiverTypeName(d.Recv.List[0].Type)
				if recvName == "" {
					continue
				}
				if hasSandboxParam(d.Type) {
					setSandboxRecv[recvName] = true
				}
			}
		}
	}

	if len(sandboxStructs) == 0 {
		t.Fatal("expected at least one struct holding *Sandbox in packages/agent/tools")
	}
	for name, file := range sandboxStructs {
		if !setSandboxRecv[name] {
			t.Errorf("%s (in %s) holds a *Sandbox field but does not implement SandboxBinder (missing func (*%s) SetSandbox(*Sandbox))", name, file, name)
		}
	}
}

func structHasSandboxField(st *ast.StructType) bool {
	if st.Fields == nil {
		return false
	}
	for _, f := range st.Fields.List {
		if isSandboxPointer(f.Type) {
			return true
		}
	}
	return false
}

func isSandboxPointer(expr ast.Expr) bool {
	star, ok := expr.(*ast.StarExpr)
	if !ok {
		return false
	}
	ident, ok := star.X.(*ast.Ident)
	return ok && ident.Name == "Sandbox"
}

func pointerReceiverTypeName(expr ast.Expr) string {
	star, ok := expr.(*ast.StarExpr)
	if !ok {
		return ""
	}
	ident, ok := star.X.(*ast.Ident)
	if !ok {
		return ""
	}
	return ident.Name
}

func hasSandboxParam(ft *ast.FuncType) bool {
	if ft.Params == nil || len(ft.Params.List) != 1 {
		return false
	}
	if len(ft.Params.List[0].Names) > 1 {
		return false
	}
	if ft.Results != nil && len(ft.Results.List) > 0 {
		return false
	}
	return isSandboxPointer(ft.Params.List[0].Type)
}
