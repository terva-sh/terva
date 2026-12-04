package ctrlclient

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// ctrlproto's capability verbs hang off optional controller interfaces
// (CardsController, CastController, …). Two things implement them: the real
// daemon-side Workspace, and this package's Service — the wire forwarder that
// lets a Go client (the TUI, `terva attach`) drive a remote daemon through the
// SAME typed interface.
//
// Service's completeness against that surface used to be enforced one hand-placed
// `var _ ctrlproto.XController = (*Service)(nil)` at a time, which gave three
// silently-different behaviors: an asserted controller (Cards) breaks the build
// when a method is added and unforwarded (good); a forwarded-but-unasserted one
// (ModelParams, before this test) would have added the method silently and
// 404'd at runtime; and a never-forwarded one (Cast/Note/User/…) is simply
// unreachable from a Go client with nothing recording whether that was a
// decision.
//
// This test closes those gaps: every *Controller interface in ctrlproto must be
// in EXACTLY ONE of two buckets — forwarded by Service (with the compile-time
// `var _` assertion, which itself proves the implementation), or on the
// notForwarded allow-list below with a reason. A new controller enrolls itself
// (the list is read from source), so it cannot be silently skipped: adding one
// fails this test until its author decides, on the record, which bucket it is in.

// notForwarded is the structural exclusion table: controllers that MUST NOT be
// forwarded on *Service, each with the reason. Every other optional *Controller
// interface in ctrlproto is generated into controllers_gen.go by
// `go run ./cmd/terva-ctrlproto-gen` and forwarded by *Service.
var notForwarded = map[string]string{
	// ReplayController is a read-only carrier mode detector: modes.Interactive
	// checks Carrier.(ctrlproto.ReplayController) to enter playback mode and
	// hijack space/arrow/bracket transport keys. Asserting it on *Service would
	// misclassify live `terva attach` sessions as replay sessions.
	"ReplayController": "read-only replay carrier surface (`terva replay <file>`); modes.Interactive uses Carrier.(ctrlproto.ReplayController) to detect playback mode and claim transport keys, so implementing it on ctrlclient.Service would misclassify live `terva attach` sessions.",

	// 🚨 Different in kind: Service is a ctrlproto.WorkspaceService view, and a
	// supervisor is not a workspace — asserting `var _ ctrlproto.TenantsController = (*Service)(nil)`
	// would put tenants.* on the client view of every workspace daemon terva
	// ships, and so imply a daemon that serves them. None does, by design (D8).
	//
	// The operator client that DOES drive these (`terva attach` against a
	// supervisor) needs its own view over Call, negotiating the tenants group
	// against tenant.ServeAdmin. Adding it here would erase the boundary.
	"TenantsController": "the supervisor's surface, not a workspace's — see ctrlproto/tenants.go. An operator client needs its own view; forwarding it on the WorkspaceService view would imply a workspace daemon serves it, and none does.",
}

// controllerInterfaces returns every `type XController interface { … }` declared
// in the ctrlproto package source (the parent directory), read from source so a
// newly-added controller enrolls itself.
func controllerInterfaces(t *testing.T) map[string]bool {
	t.Helper()
	files, err := filepath.Glob("../*.go")
	if err != nil {
		t.Fatalf("glob ctrlproto sources: %v", err)
	}
	out := map[string]bool{}
	for _, path := range files {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", path, err)
		}
		for _, d := range f.Decls {
			gd, ok := d.(*ast.GenDecl)
			if !ok || gd.Tok != token.TYPE {
				continue
			}
			for _, spec := range gd.Specs {
				ts, ok := spec.(*ast.TypeSpec)
				if !ok {
					continue
				}
				if _, ok := ts.Type.(*ast.InterfaceType); !ok {
					continue
				}
				if strings.HasSuffix(ts.Name.Name, "Controller") {
					out[ts.Name.Name] = true
				}
			}
		}
	}
	// A parser that quietly finds nothing would make this test vacuous.
	if len(out) < 8 {
		t.Fatalf("found only %d controller interfaces; the parse is not seeing them", len(out))
	}
	return out
}

// assertedControllers returns every controller named by a
// `var _ ctrlproto.XController = …` compile-time assertion in any non-test Go
// file in ctrlclient (both hand-written service.go and generated
// controllers_gen.go). That assertion is what proves Service implements the
// interface — the package would not compile otherwise — so its presence is the
// forwarding guarantee.
func assertedControllers(t *testing.T) map[string]bool {
	t.Helper()
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatalf("glob ctrlclient sources: %v", err)
	}
	out := map[string]bool{}
	for _, path := range files {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", path, err)
		}
		for _, d := range f.Decls {
			gd, ok := d.(*ast.GenDecl)
			if !ok || gd.Tok != token.VAR {
				continue
			}
			for _, spec := range gd.Specs {
				vs, ok := spec.(*ast.ValueSpec)
				if !ok || len(vs.Names) != 1 || vs.Names[0].Name != "_" {
					continue
				}
				sel, ok := vs.Type.(*ast.SelectorExpr)
				if !ok {
					continue
				}
				pkg, ok := sel.X.(*ast.Ident)
				if !ok || pkg.Name != "ctrlproto" {
					continue
				}
				if strings.HasSuffix(sel.Sel.Name, "Controller") {
					out[sel.Sel.Name] = true
				}
			}
		}
	}
	return out
}

// Every ctrlproto controller must be in exactly one bucket: forwarded by Service
// (asserted), or explicitly not-forwarded with a reason. A controller in neither
// is the silent gap this test exists to prevent; a controller in both is a
// contradiction (the allow-list claims it is excluded while Service forwards it).
func TestEveryControllerIsForwardedOrExempt(t *testing.T) {
	controllers := controllerInterfaces(t)
	asserted := assertedControllers(t)

	var uncategorized, contradictory []string
	for name := range controllers {
		_, isForwarded := asserted[name]
		_, isExempt := notForwarded[name]
		switch {
		case isForwarded && isExempt:
			contradictory = append(contradictory, name)
		case !isForwarded && !isExempt:
			uncategorized = append(uncategorized, name)
		}
	}
	sort.Strings(uncategorized)
	sort.Strings(contradictory)

	for _, name := range uncategorized {
		t.Errorf("%s is neither forwarded by ctrlclient nor on the notForwarded allow-list.\n"+
			"    Run `go run ./cmd/terva-ctrlproto-gen` to generate its forwarder in controllers_gen.go,\n"+
			"    or add %q to excludedControllers in cmd/terva-ctrlproto-gen and notForwarded here with the structural reason.", name, name)
	}
	for _, name := range contradictory {
		t.Errorf("%s is both forwarded by Service and listed in notForwarded — remove it from notForwarded.", name)
	}
}

// The allow-list may not name a controller that no longer exists (renamed or
// deleted), or one that is actually forwarded — and it must match the
// generator's emitted exclusion table.
func TestNotForwardedListIsCurrent(t *testing.T) {
	controllers := controllerInterfaces(t)
	asserted := assertedControllers(t)
	for name := range notForwarded {
		if !controllers[name] {
			t.Errorf("notForwarded lists %q, which is not a controller interface in ctrlproto (renamed or removed?)", name)
		}
		if asserted[name] {
			t.Errorf("notForwarded lists %q, but ctrlclient also asserts it — the exemption is stale.", name)
		}
		if _, ok := generatedExcludedControllers[name]; !ok {
			t.Errorf("notForwarded lists %q, which is missing from generatedExcludedControllers in controllers_gen.go", name)
		}
	}
	for name, reason := range generatedExcludedControllers {
		if strings.TrimSpace(reason) == "" {
			t.Errorf("generatedExcludedControllers[%q] has an empty reason", name)
		}
		if _, ok := notForwarded[name]; !ok {
			t.Errorf("generatedExcludedControllers lists %q, which is not in notForwarded", name)
		}
	}
	// Any Service assertion must name a real controller too (guards a typo'd
	// or orphaned `var _` from silently passing the completeness check).
	for name := range asserted {
		if !controllers[name] {
			t.Errorf("ctrlclient asserts ctrlproto.%s, which is not a controller interface (renamed or removed?)", name)
		}
	}
}
