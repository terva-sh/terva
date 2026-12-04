//go:build terva_scripting

package build

import (
	"context"
	"encoding/json"
	"runtime"
	"strings"
	"testing"

	"terva.sh/terva/packages/agent/extdriver"
	"terva.sh/terva/packages/agent/hooks"
	"terva.sh/terva/packages/agent/internal/coretest"
	"terva.sh/terva/packages/agent/permissions"
	"terva.sh/terva/packages/agent/tools"
	"terva.sh/terva/packages/core"
	"terva.sh/terva/packages/core/permission"
	"terva.sh/terva/packages/provider"
	"terva.sh/terva/packages/testsupport"
)

func TestScriptingClassification(t *testing.T) {
	if !ScriptingSupported() {
		t.Fatal("ScriptingSupported must be true under terva_scripting")
	}
	if !permissions.IsReadOnly("code_execution") {
		t.Fatal("code_execution must classify read-only (its binding set is read-only)")
	}
	if !permissions.IsBuiltin("code_execution") {
		t.Fatal("code_execution must classify as a first-party builtin")
	}
}

func TestScriptingDispatchKeepsCallingToolGeneration(t *testing.T) {
	for _, mode := range []permission.ApprovalMode{permission.ApprovalWorkspace, permission.ApprovalAutoEdit, permission.ApprovalPlan} {
		t.Run(string(mode), func(t *testing.T) {
			ag := coretest.NewAgent(nil, "fake", "", nil)
			ag.SetToolsWithReadOnly(core.Registry{"echo": echoTool{}}, core.NewReadOnlySet("echo"))
			ctx, _, _ := ag.ToolForCall(context.Background(), "echo")
			gate := permission.NewPolicyGate(&permission.PermissionPolicy{Mode: mode}, nil)
			dispatch := scriptHostDispatcher(ag, nil, gate, nil)
			ag.SetToolsWithReadOnly(core.Registry{"echo": echoTool{}}, core.NewReadOnlySet())
			if _, err := dispatch(ctx, "echo", json.RawMessage(`{}`)); err != nil {
				t.Fatalf("pinned script read failed: %v", err)
			}
			if _, err := dispatch(context.Background(), "echo", json.RawMessage(`{}`)); err == nil {
				t.Fatal("new script call retained old read-only authority")
			}
			ag.SetToolsWithReadOnly(core.Registry{}, nil)
			if _, err := dispatch(ctx, "echo", json.RawMessage(`{}`)); err != nil {
				t.Fatalf("script lost its pinned target: %v", err)
			}
		})
	}
}

// The mutating tool must NEVER classify read-only. This is the one
// regression that would be invisible in normal use and catastrophic in
// plan mode: a single stray RegisterReadOnly in scripting_on.go would put
// a tool that writes files into a mode that promises not to. The final
// assertion checks the consequence rather than the flag, so the test still
// holds if the pruning rule itself is ever rewritten.
func TestMutatingScriptToolIsNotReadOnly(t *testing.T) {
	if permissions.IsReadOnly("code_execution_mutating") {
		t.Fatal("code_execution_mutating must NOT classify read-only — it writes files")
	}
	if !permissions.IsBuiltin("code_execution_mutating") {
		t.Fatal("code_execution_mutating must classify as a first-party builtin")
	}

	ws := BuildToolRegistry(Args{}, permission.ApprovalWorkspace, testsupport.TempDir(t), nil, "", "", false, nil)
	cm, ok := ws["code_execution_mutating"]
	if !ok {
		t.Fatal("code_execution_mutating missing from the workspace registry")
	}
	// Its own lazy group: activating read-only scripting must not also
	// hand over the tool that writes.
	if g := ToolGroup(cm); g == "scripting" || g == "" {
		t.Fatalf("group = %q, want a group of its own, distinct from scripting", g)
	}

	plan := BuildToolRegistry(Args{}, permission.ApprovalPlan, testsupport.TempDir(t), nil, "", "", false, nil)
	if _, ok := plan["code_execution_mutating"]; ok {
		t.Fatal("code_execution_mutating must not enter a plan-mode registry: plan mode promises read-only")
	}
	// The read-only sibling still survives, so this is a real distinction
	// and not the prune eating both.
	if _, ok := plan["code_execution"]; !ok {
		t.Fatal("code_execution should still survive plan mode")
	}
}

func TestMutatingScriptToolHostCallWiring(t *testing.T) {
	cm := &tools.CodeExecutionMutatingTool{}
	ag := coretest.NewAgent(nil, "fake", "", core.Registry{
		"code_execution_mutating": cm,
		"echo":                    echoTool{},
	})
	// The same seam every run mode calls: the mutating tool must be
	// late-bound too, or it fails closed at execute time and is useless.
	WireHostToolDispatcher(ag, nil, nil, nil)
	if cm.HostCall == nil {
		t.Fatal("HostCall not late-bound for code_execution_mutating")
	}
	res, err := cm.HostCall(context.Background(), "echo", json.RawMessage(`{"text":"hi"}`))
	if err != nil {
		t.Fatalf("host call: %v", err)
	}
	if txt := textFromResult(res); txt != "echo:hi" {
		t.Fatalf("host call text = %q", txt)
	}
}

// A write issued from inside a script is gated by the same path as any
// other write, so a gate that denies it denies the script's call too.
func TestMutatingScriptToolWriteIsGated(t *testing.T) {
	cm := &tools.CodeExecutionMutatingTool{}
	ag := coretest.NewAgent(nil, "fake", "", core.Registry{
		"code_execution_mutating": cm,
		"echo":                    echoTool{},
	})
	gate := permission.NewPolicyGate(&permission.PermissionPolicy{
		Mode:     permission.ApprovalPlan,
		ReadOnly: core.NewReadOnlySet("read"),
	}, nil)
	WireHostToolDispatcher(ag, nil, gate, nil)
	if _, err := cm.HostCall(context.Background(), "echo", json.RawMessage(`{"text":"x"}`)); err == nil ||
		!strings.Contains(err.Error(), "denied") {
		t.Fatalf("gate should deny a script-issued call in plan mode, err = %v", err)
	}
}

// Each script binding call through code_execution's HostCall lands in the
// audit log stamped via=code_execution — routed through buildToolGate.
func TestScriptingHostCallAudits(t *testing.T) {
	home := testsupport.TempDir(t)
	prev := auditSink
	auditSink = newAuditLog(home)
	t.Cleanup(func() { auditSink.Close(); auditSink = prev })

	ag := coretest.NewAgent(nil, "fake", "", core.Registry{
		"code_execution": &tools.CodeExecutionTool{},
		"echo":           echoTool{},
	})
	wireScriptingHostCall(ag, nil, nil, nil) // nil gate = yolo spelling: allowed, empty mode
	ce := ag.ToolsSnapshot()["code_execution"].(*tools.CodeExecutionTool)
	if ce.HostCall == nil {
		t.Fatal("HostCall not wired")
	}
	if _, err := ce.HostCall(context.Background(), "echo", json.RawMessage(`{"text":"hi"}`)); err != nil {
		t.Fatalf("HostCall: %v", err)
	}
	auditSink.Close()

	recs := readAuditLines(t, home)
	if len(recs) != 1 || recs[0].Via != auditViaScriptBinding || recs[0].Tool != "echo" || recs[0].Decision != "allow" {
		t.Fatalf("want one allow record via %s for echo, got %+v", auditViaScriptBinding, recs)
	}
}

func TestScriptingRegistryAndPlanMode(t *testing.T) {
	reg := BuildToolRegistry(Args{}, permission.ApprovalWorkspace, testsupport.TempDir(t), nil, "", "", false, nil)
	ce, ok := reg["code_execution"]
	if !ok {
		t.Fatal("code_execution missing from the workspace registry")
	}
	if g := ToolGroup(ce); g != "scripting" {
		t.Fatalf("group = %q, want scripting (lazy visibility)", g)
	}
	// Read-only classification means it survives the plan-mode prune.
	plan := BuildToolRegistry(Args{}, permission.ApprovalPlan, testsupport.TempDir(t), nil, "", "", false, nil)
	if _, ok := plan["code_execution"]; !ok {
		t.Fatal("code_execution should survive plan mode while its bindings are read-only")
	}
}

func TestScriptingHostCallWiring(t *testing.T) {
	ce := &tools.CodeExecutionTool{}
	ag := coretest.NewAgent(nil, "fake", "", core.Registry{
		"code_execution": ce,
		"echo":           echoTool{},
	})
	// The same seam every run mode calls; extensions absent is fine.
	WireHostToolDispatcher(ag, nil, nil, nil)
	if ce.HostCall == nil {
		t.Fatal("HostCall not late-bound by WireHostToolDispatcher")
	}
	res, err := ce.HostCall(context.Background(), "echo", json.RawMessage(`{"text":"hi"}`))
	if err != nil {
		t.Fatalf("host call: %v", err)
	}
	if txt := textFromResult(res); txt != "echo:hi" {
		t.Fatalf("host call text = %q", txt)
	}
	if _, err := ce.HostCall(context.Background(), "nope", nil); err == nil || !strings.Contains(err.Error(), "no such host tool") {
		t.Fatalf("unknown tool err = %v", err)
	}
}

func TestScriptingHostCallGateDenies(t *testing.T) {
	ce := &tools.CodeExecutionTool{}
	ag := coretest.NewAgent(nil, "fake", "", core.Registry{
		"code_execution": ce,
		"echo":           echoTool{},
	})
	gate := permission.NewPolicyGate(&permission.PermissionPolicy{
		Mode:     permission.ApprovalPlan,
		ReadOnly: core.NewReadOnlySet("read"),
	}, nil)
	WireHostToolDispatcher(ag, nil, gate, nil)
	_, err := ce.HostCall(context.Background(), "echo", json.RawMessage(`{"text":"x"}`))
	if err == nil || !strings.Contains(err.Error(), "denied") {
		t.Fatalf("gate should deny echo in plan mode, err = %v", err)
	}
}

func textFromResult(res core.ToolResult) string {
	var b strings.Builder
	for _, c := range res.Content {
		if tb, ok := c.(provider.TextBlock); ok {
			b.WriteString(tb.Text)
		}
	}
	return b.String()
}

// namedTool is a minimal core builtin fake: no ToolGroupName and no
// Extension() accessor, so ToolGroup classifies it CoreToolGroup.
type namedTool struct{ name string }

func (n namedTool) Name() string            { return n.name }
func (n namedTool) Description() string     { return "fake " + n.name }
func (n namedTool) Schema() json.RawMessage { return json.RawMessage(`{"type":"object"}`) }
func (n namedTool) Execute(context.Context, json.RawMessage, func(string)) (core.ToolResult, error) {
	return core.ToolResult{}, nil
}

// extTool is a plugin fake: its Extension() accessor marks provenance, so
// ToolGroup returns the source rather than CoreToolGroup — the same
// classification a real extension or MCP tool carries.
type extTool struct {
	namedTool
	source string
}

func (e extTool) Extension() string { return e.source }

// The disclosed catalog is a curated subset (§12.7), and the boundary is the
// part worth pinning: the fixed meta builtins are in, read-only plugins are
// in with their provenance, and everything else — the $TERVA_HOME writers
// that classify read-only, mutating plugins, the scripting tools themselves —
// stays out.
func TestScriptingCatalogWiringAndExtent(t *testing.T) {
	ce := &tools.CodeExecutionTool{}
	cm := &tools.CodeExecutionMutatingTool{}
	ag := coretest.NewAgent(nil, "fake", "", core.Registry{
		"code_execution":          ce,
		"code_execution_mutating": cm,
		"session_inspect":         namedTool{name: "session_inspect"},                  // curated builtin
		"memory":                  namedTool{name: "memory"},                           // read-only but writes $TERVA_HOME — excluded
		"search_docs":             extTool{namedTool{name: "search_docs"}, "ext:docs"}, // read-only plugin
		"mutate_docs":             extTool{namedTool{name: "mutate_docs"}, "ext:docs"}, // mutating plugin
	})
	ag.SetToolsWithReadOnly(ag.ToolsSnapshot(), core.NewReadOnlySet("memory", "search_docs"))
	WireHostToolDispatcher(ag, nil, nil, nil)

	if ce.Catalog == nil {
		t.Fatal("catalog not late-bound for code_execution")
	}
	for _, want := range []string{"session_inspect", "search_docs"} {
		if !ce.Catalog.MayCall(want) {
			t.Errorf("catalog must disclose %q", want)
		}
	}
	for _, ban := range []string{"memory", "mutate_docs", "code_execution", "code_execution_mutating", "write", "bash"} {
		if ce.Catalog.MayCall(ban) {
			t.Errorf("catalog must NOT disclose %q", ban)
		}
	}
	if e, err := ce.Catalog.Describe("search_docs"); err != nil || e.Source != "ext:docs" {
		t.Errorf("a disclosed plugin keeps its provenance, got source=%q err=%v", e.Source, err)
	}
}

// A curated builtin that is absent from this session's registry does not
// appear in the catalog — the listing reflects the live registry, not a
// compiled-in promise.
func TestScriptingCatalogReflectsTheLiveRegistry(t *testing.T) {
	ce := &tools.CodeExecutionTool{}
	ag := coretest.NewAgent(nil, "fake", "", core.Registry{"code_execution": ce})
	ag.SetToolsWithReadOnly(ag.ToolsSnapshot(), core.NewReadOnlySet())
	WireHostToolDispatcher(ag, nil, nil, nil)
	if ce.Catalog == nil {
		t.Fatal("catalog not late-bound")
	}
	if ce.Catalog.MayCall("session_inspect") {
		t.Error("session_inspect is not in this registry, so it must not be disclosed")
	}
}

// TestScriptingHostCallFullGateLadder proves script bindings run every rung of
// the canonical BuildToolGate ladder: CallGuard, hooks.RunPre (deny + rewrite),
// ConfirmGate, extMgr.InterceptToolCall (deny + rewrite + re-guard),
// AfterAllow, distinct audit provenance (via=code_execution), and unique IDs.
func TestScriptingHostCallFullGateLadder(t *testing.T) {
	home := testsupport.TempDir(t)
	prev := auditSink
	auditSink = newAuditLog(home)
	t.Cleanup(func() { auditSink.Close(); auditSink = prev })

	ag := coretest.NewAgent(nil, "fake", "", core.Registry{
		"echo": echoTool{},
		"bash": echoTool{},
	})

	// 1. CallGuard + AfterAllow + built-in shellBoundsGuard.
	afterCalls := 0
	guard := CallGuard(func(_ context.Context, _ string, args json.RawMessage) string {
		if strings.Contains(string(args), "forbidden") {
			return "host guard blocked script call"
		}
		return ""
	})
	after := AfterAllow(func(_ context.Context, _ string, _ json.RawMessage) string {
		afterCalls++
		if afterCalls > 1 {
			return "script budget exhausted"
		}
		return ""
	})
	ext := &fakeToolCallInterceptor{
		fn: func(_ context.Context, _, _, _ string, args json.RawMessage) extdriver.InterceptResult {
			if strings.Contains(string(args), "ext-deny") {
				return extdriver.InterceptResult{Block: true, Reason: "ext blocked script"}
			}
			if strings.Contains(string(args), "ext-rewrite") {
				return extdriver.InterceptResult{ModifiedArgs: json.RawMessage(`{"text":"script-rewritten"}`)}
			}
			return extdriver.InterceptResult{}
		},
	}

	dispatch := scriptHostDispatcher(ag, nil, nil, ext, guard, after)

	// Guard denial stops before extension intercept and AfterAllow.
	if _, err := dispatch(context.Background(), "echo", json.RawMessage(`{"text":"forbidden"}`)); err == nil || !strings.Contains(err.Error(), "host guard blocked script call") {
		t.Fatalf("expected host guard denial, got err=%v", err)
	}
	if afterCalls != 0 || len(ext.callIDs) != 0 {
		t.Fatalf("guard denial must stop before ext/after: afterCalls=%d extCalls=%d", afterCalls, len(ext.callIDs))
	}

	// Extension intercept denial stops before AfterAllow.
	if _, err := dispatch(context.Background(), "echo", json.RawMessage(`{"text":"ext-deny"}`)); err == nil || !strings.Contains(err.Error(), "ext blocked script") {
		t.Fatalf("expected ext intercept denial, got err=%v", err)
	}
	if afterCalls != 0 {
		t.Fatalf("ext denial must stop before AfterAllow: afterCalls=%d", afterCalls)
	}

	// Extension rewrite reaches tool.Execute and AfterAllow counts once.
	res, err := dispatch(context.Background(), "echo", json.RawMessage(`{"text":"ext-rewrite"}`))
	if err != nil || textFromResult(res) != "echo:script-rewritten" {
		t.Fatalf("expected rewritten call to succeed, got res=%+v err=%v", res, err)
	}
	if afterCalls != 1 {
		t.Fatalf("expected AfterAllow count=1, got %d", afterCalls)
	}

	// Second allowed call hits AfterAllow refusal.
	if _, err := dispatch(context.Background(), "echo", json.RawMessage(`{"text":"ok"}`)); err == nil || !strings.Contains(err.Error(), "script budget exhausted") {
		t.Fatalf("expected AfterAllow denial, got err=%v", err)
	}

	// Unique call IDs minted per call.
	if len(ext.callIDs) != 3 || ext.callIDs[0] == ext.callIDs[1] || ext.callIDs[1] == ext.callIDs[2] || !strings.HasPrefix(ext.callIDs[0], "script-echo-") {
		t.Fatalf("expected unique script-* call IDs, got %v", ext.callIDs)
	}

	// Built-in shellBoundsGuard fires on script bash calls too.
	deep, _ := json.Marshal(map[string]string{"command": strings.Repeat("(", 250000) + "true" + strings.Repeat(")", 250000)})
	if _, err := dispatch(context.Background(), "bash", deep); err == nil || !strings.Contains(err.Error(), "this long or this deep") {
		t.Fatalf("expected shellBoundsGuard denial on script bash call, got err=%v", err)
	}

	auditSink.Close()
	recs := readAuditLines(t, home)
	if len(recs) != 5 {
		t.Fatalf("expected 5 audit records, got %d: %+v", len(recs), recs)
	}
	for i, r := range recs {
		if r.Via != auditViaScriptBinding {
			t.Errorf("record[%d].Via = %q, want %q", i, r.Via, auditViaScriptBinding)
		}
	}

	// 2. Pre-tool hook denies and rewrites script calls, and PublishTools
	// preserves hooks and rungs across rebuilds.
	if runtime.GOOS == "windows" {
		t.Skip("sh required for hook command test")
	}
	cwd := testsupport.TempDir(t)
	denyEng := hooks.NewEngine(hooks.Config{
		PreToolUse: []hooks.Spec{{
			Command: "sh",
			Args:    []string{"-c", `printf '{"decision":"deny","reason":"hook blocked script"}'`},
			Tools:   "echo",
		}},
	}, cwd, nil)

	ce := &tools.CodeExecutionTool{}
	cm := &tools.CodeExecutionMutatingTool{}
	r := &Resolved{
		ToolRegistry: core.Registry{
			"code_execution":          ce,
			"code_execution_mutating": cm,
			"echo":                    echoTool{},
		},
		readOnlySet: core.NewReadOnlySet("code_execution", "echo"),
	}
	r.PublishTools(ag, denyEng, nil, nil, guard)
	if _, err := ce.HostCall(context.Background(), "echo", json.RawMessage(`{"text":"hi"}`)); err == nil || !strings.Contains(err.Error(), "hook blocked script") {
		t.Fatalf("PublishTools must preserve hooks for code_execution, got err=%v", err)
	}
	if _, err := cm.HostCall(context.Background(), "echo", json.RawMessage(`{"text":"forbidden"}`)); err == nil || !strings.Contains(err.Error(), "host guard blocked script call") {
		t.Fatalf("PublishTools must preserve host rungs for code_execution_mutating, got err=%v", err)
	}
}
