package workspace

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"strings"
	"testing"

	"terva.sh/terva/packages/agent/permissions"
	"terva.sh/terva/packages/core"
	"terva.sh/terva/packages/core/permission"
)

// TestWorkspaceInlineToolsDeclareAndRegisterPermissionMeta verifies that every
// core.Tool defined directly inside package workspace implements
// core.ToolPermissionMetadata, is registered with packages/agent/permissions,
// and retains its exact approval posture.
func TestWorkspaceInlineToolsDeclareAndRegisterPermissionMeta(t *testing.T) {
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
			var recv string
			switch r := fd.Recv.List[0].Type.(type) {
			case *ast.StarExpr:
				if id, ok := r.X.(*ast.Ident); ok {
					recv = id.Name
				}
			case *ast.Ident:
				recv = r.Name
			}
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
				t.Errorf("workspace core.Tool %s does not implement PermissionMeta()", typ)
			}
		}
	}
	if toolCount != len(workspaceBuiltinTools) {
		t.Errorf("workspace defines %d core.Tool type(s), workspaceBuiltinTools lists %d", toolCount, len(workspaceBuiltinTools))
	}

	for _, tl := range workspaceBuiltinTools {
		want := core.PermissionMetaOf(tl)
		if got := permissions.ToolMeta(tl.Name()); got != want {
			t.Errorf("permissions.ToolMeta(%q) = %+v, want %+v", tl.Name(), got, want)
		}
	}

	// Pin approval-mode verdicts for the three workspace-defined tools.
	wsPol := permissions.NewPolicy(permission.ApprovalWorkspace, nil)
	planPol := permissions.NewPolicy(permission.ApprovalPlan, nil)
	if v, _ := planPol.Evaluate("goal", nil); v != permission.VerdictAllow {
		t.Errorf("plan mode on goal = %v, want VerdictAllow", v)
	}
	for _, name := range []string{"world_note", "world_reveal"} {
		if v, _ := wsPol.Evaluate(name, nil); v != permission.VerdictAllow {
			t.Errorf("workspace mode on %q = %v, want VerdictAllow", name, v)
		}
		if v, _ := planPol.Evaluate(name, nil); v != permission.VerdictDeny {
			t.Errorf("plan mode on %q = %v, want VerdictDeny", name, v)
		}
	}
}
