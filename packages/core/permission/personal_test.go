package permission

import (
	"encoding/json"
	"strings"
	"testing"

	"terva.sh/terva/packages/core"
)

// personalPolicy is a workspace-mode policy in which "watch" is personal and
// foreign, as the agent layer builds it.
func personalPolicy() *PermissionPolicy {
	return &PermissionPolicy{
		Mode: ApprovalWorkspace, ReadOnly: ro(), EditTools: edits(),
		Builtin:  map[string]bool{"bash": true},
		Personal: map[string]bool{"watch": true},
	}
}

// 🚨 Each call of a personal tool reaches the person. An "always" answer to
// the first call must not answer the second one, for the session or for good.
func TestPersonalToolTakesNoGrant(t *testing.T) {
	asked := 0
	persisted := 0
	g := NewPolicyGate(personalPolicy(), confirmFunc(func(string, string) ConfirmDecision {
		asked++
		return ConfirmDecision{Allow: true, RememberTool: true, PersistTool: true}
	}))
	g.SetPersist(func(string, string) { persisted++ })
	for i := 0; i < 2; i++ {
		if ok, _ := check(g, "watch"); !ok {
			t.Fatalf("call %d was refused", i+1)
		}
	}
	if asked != 2 {
		t.Fatalf("the person was asked %d times for two calls, want 2", asked)
	}
	if persisted != 0 {
		t.Fatalf("a personal tool's grant was saved %d times, and a saved rule would answer for the person", persisted)
	}
	if _, tools := g.Grants(); len(tools) != 0 {
		t.Fatalf("the session holds grants %v for a personal tool", tools)
	}
}

// A grant for the whole session ("yes, always") still answers no call of a
// personal tool. Other tools keep it.
func TestPersonalToolIgnoresAllowAll(t *testing.T) {
	asked := []string{}
	g := NewPolicyGate(personalPolicy(), confirmFunc(func(tool, _ string) ConfirmDecision {
		asked = append(asked, tool)
		return ConfirmDecision{Allow: true, RememberAll: true}
	}))
	check(g, "mcp_write") // a foreign tool, which asks, and the person says always
	check(g, "mcp_write")
	check(g, "watch")
	if strings.Join(asked, ",") != "mcp_write,watch" {
		t.Fatalf("the person was asked for %v, want mcp_write once and watch once", asked)
	}
}

// 🚨 An "always" for every tool on a personal call grants nothing: the next
// call of another tool still asks.
func TestAPersonalApprovalGrantsNoOtherTool(t *testing.T) {
	asked := []string{}
	g := NewPolicyGate(personalPolicy(), confirmFunc(func(tool, _ string) ConfirmDecision {
		asked = append(asked, tool)
		return ConfirmDecision{Allow: true, RememberAll: true}
	}))
	check(g, "watch")
	check(g, "mcp_write")
	if strings.Join(asked, ",") != "watch,mcp_write" {
		t.Fatalf("the person was asked for %v: an approval of watch granted mcp_write", asked)
	}
}

// A classifier in approve mode answers for the person on other tools. On a
// personal tool its approval is dropped and the person is asked. Its deny
// still holds, because a deny only takes authority away.
func TestPersonalToolTakesNoClassifierApproval(t *testing.T) {
	reached := false
	g := NewPolicyGate(personalPolicy(), alwaysAsk(&reached))
	g.SetClassifier(classifyFunc(func(ClassifyRequest) ClassifyResult {
		return ClassifyResult{Verdict: ClassifyApprove}
	}), ClassifierApprove)
	if ok, _ := check(g, "watch"); ok || !reached {
		t.Fatalf("ok=%v reached=%v: the classifier's approval answered for the person", ok, reached)
	}
	// The positive control: the same classifier approves a foreign tool
	// that is not personal.
	reached = false
	if ok, _ := check(g, "mcp_write"); !ok || reached {
		t.Fatalf("ok=%v reached=%v: approve mode did not answer a tool that is not personal", ok, reached)
	}

	g.SetClassifier(classifyFunc(func(ClassifyRequest) ClassifyResult {
		return ClassifyResult{Verdict: ClassifyDeny, Reason: "no"}
	}), ClassifierApprove)
	reached = false
	if ok, _ := check(g, "watch"); ok || reached {
		t.Fatalf("ok=%v reached=%v: a classifier's deny of a personal tool did not hold", ok, reached)
	}
}

// The mode and the rules still decide first: yolo runs a personal tool, an
// allow rule runs it, and plan refuses it.
func TestPersonalToolKeepsTheModeAndTheRules(t *testing.T) {
	for _, tc := range []struct {
		name  string
		mode  ApprovalMode
		rules []PermissionRule
		want  PolicyVerdict
	}{
		{"yolo", ApprovalYolo, nil, VerdictAllow},
		{"plan", ApprovalPlan, nil, VerdictDeny},
		{"workspace", ApprovalWorkspace, nil, VerdictAsk},
		{"ask", ApprovalAsk, nil, VerdictAsk},
		{"auto-edit", ApprovalAutoEdit, nil, VerdictAsk},
		{"allow rule", ApprovalAsk, []PermissionRule{{Tool: "watch", Decision: RuleAllow}}, VerdictAllow},
		{"deny rule", ApprovalYolo, []PermissionRule{{Tool: "watch", Decision: RuleDeny}}, VerdictDeny},
	} {
		p := personalPolicy()
		p.Mode, p.Rules = tc.mode, tc.rules
		if v, _ := p.Evaluate("watch", json.RawMessage(`{}`)); v != tc.want {
			t.Errorf("%s: got %v, want %v", tc.name, v, tc.want)
		}
	}
}

type longPreviewTool struct {
	core.Tool
	limit int
	text  string
}

func (t longPreviewTool) Preview(json.RawMessage, int) string { return t.text }
func (t longPreviewTool) PreviewLimit() int                   { return t.limit }

// A tool can ask for a longer preview, and the cap still holds.
func TestToolPreviewLimit(t *testing.T) {
	long := strings.Repeat("x", 3000)
	if got := ToolPreview(longPreviewTool{limit: 600, text: long}, nil, 120); len(got) != 600 {
		t.Fatalf("a tool that asked for 600 got %d", len(got))
	}
	if got := ToolPreview(longPreviewTool{limit: 1 << 20, text: long}, nil, 120); len(got) != MaxPreviewLimit {
		t.Fatalf("a tool that asked for more than the cap got %d, want %d", len(got), MaxPreviewLimit)
	}
	// A limit below the caller's does not shorten the preview.
	if got := ToolPreview(longPreviewTool{limit: 10, text: long}, nil, 120); len(got) != 120 {
		t.Fatalf("a tool that asked for 10 got %d, want the caller's 120", len(got))
	}
	if got := ToolPreview(nil, json.RawMessage(`{"command":"`+long+`"}`), 120); len(got) != 120 {
		t.Fatalf("a nil tool got %d, want 120", len(got))
	}
}

// 🚨 Work that no person leads takes no grant that a person gave before, and
// no classifier's approval. The same gate answers from the grant again once
// a person leads.
func TestUnattendedWorkTakesNoGrant(t *testing.T) {
	asked := 0
	g := NewPolicyGate(personalPolicy(), confirmFunc(func(string, string) ConfirmDecision {
		asked++
		return ConfirmDecision{Allow: true, RememberAll: true}
	}))
	lone := false
	g.SetUnattended(func() bool { return lone })
	check(g, "mcp_write") // the person says always
	check(g, "mcp_write")
	if asked != 1 {
		t.Fatalf("asked %d times in attended work, want once", asked)
	}
	lone = true
	check(g, "mcp_write")
	if asked != 2 {
		t.Fatal("an earlier always answered a call of unattended work")
	}
	g.SetClassifier(classifyFunc(func(ClassifyRequest) ClassifyResult {
		return ClassifyResult{Verdict: ClassifyApprove}
	}), ClassifierApprove)
	check(g, "mcp_write")
	if asked != 3 {
		t.Fatal("a classifier's approval answered a call of unattended work")
	}
	lone = false
	g.SetClassifier(nil, ClassifierOff)
	check(g, "mcp_write")
	if asked != 3 {
		t.Fatal("the grant did not answer again once a person led")
	}
}
