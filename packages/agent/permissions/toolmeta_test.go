package permissions

import (
	"context"
	"encoding/json"
	"testing"

	"terva.sh/terva/packages/core"
	"terva.sh/terva/packages/core/permission"
)

type plainTestTool struct{ name string }

func (t plainTestTool) Name() string            { return t.name }
func (t plainTestTool) Description() string     { return t.name }
func (t plainTestTool) Schema() json.RawMessage { return json.RawMessage(`{}`) }
func (t plainTestTool) Execute(context.Context, json.RawMessage, func(string)) (core.ToolResult, error) {
	return core.ToolResult{}, nil
}

type metaTestTool struct {
	plainTestTool
	meta core.ToolPermissionMeta
}

func (t metaTestTool) PermissionMeta() core.ToolPermissionMeta { return t.meta }

// TestPermissionMetaFailsClosedForUnknownAndExternalTools checks that nil
// tools, tools not implementing core.ToolPermissionMetadata, and unregistered
// names all yield the zero (fail-closed) classification.
func TestPermissionMetaFailsClosedForUnknownAndExternalTools(t *testing.T) {
	var zero core.ToolPermissionMeta
	if got := core.PermissionMetaOf(nil); got != zero {
		t.Errorf("PermissionMetaOf(nil) = %+v, want zero", got)
	}
	if got := core.PermissionMetaOf(plainTestTool{name: "mcp_ext_write"}); got != zero {
		t.Errorf("PermissionMetaOf(plain) = %+v, want zero", got)
	}
	if got := ToolMeta("mcp_ext_write"); got != zero {
		t.Errorf("ToolMeta(unknown) = %+v, want zero", got)
	}
	if IsReadOnly("mcp_ext_write") || IsBuiltin("mcp_ext_write") || IsEdit("mcp_ext_write") ||
		IsInteractive("mcp_ext_write") || IsPlanKeep("mcp_ext_write") || IsPersonal("mcp_ext_write") {
		t.Error("unknown tool must fail closed on every classification predicate")
	}
}

// TestPolicyForRegistryReadsToolPermissionMeta verifies that PolicyForRegistry
// builds its approval-mode posture directly from each tool's declared
// core.ToolPermissionMetadata and fails closed for tools without it.
func TestPolicyForRegistryReadsToolPermissionMeta(t *testing.T) {
	reg := core.Registry{
		"ro":      metaTestTool{plainTestTool{"ro"}, core.ToolPermissionMeta{ReadOnly: true, Builtin: true}},
		"editor":  metaTestTool{plainTestTool{"editor"}, core.ToolPermissionMeta{Builtin: true, Edit: true}},
		"mut":     metaTestTool{plainTestTool{"mut"}, core.ToolPermissionMeta{Builtin: true}},
		"ask_u":   metaTestTool{plainTestTool{"ask_u"}, core.ToolPermissionMeta{Builtin: true, Interactive: true}},
		"kept":    metaTestTool{plainTestTool{"kept"}, core.ToolPermissionMeta{Builtin: true, PlanKeep: true}},
		"pers":    metaTestTool{plainTestTool{"pers"}, core.ToolPermissionMeta{Personal: true}},
		"foreign": plainTestTool{name: "foreign"},
	}

	cases := []struct {
		mode permission.ApprovalMode
		tool string
		want permission.PolicyVerdict
	}{
		{permission.ApprovalPlan, "ro", permission.VerdictAllow},
		{permission.ApprovalPlan, "ask_u", permission.VerdictAllow},
		{permission.ApprovalPlan, "kept", permission.VerdictAllow},
		{permission.ApprovalPlan, "editor", permission.VerdictDeny},
		{permission.ApprovalPlan, "mut", permission.VerdictDeny},
		{permission.ApprovalPlan, "pers", permission.VerdictDeny},
		{permission.ApprovalPlan, "foreign", permission.VerdictDeny},
		{permission.ApprovalPlan, "unregistered", permission.VerdictDeny},

		{permission.ApprovalAutoEdit, "ro", permission.VerdictAllow},
		{permission.ApprovalAutoEdit, "editor", permission.VerdictAllow},
		{permission.ApprovalAutoEdit, "ask_u", permission.VerdictAllow},
		{permission.ApprovalAutoEdit, "mut", permission.VerdictAsk},
		{permission.ApprovalAutoEdit, "kept", permission.VerdictAsk},
		{permission.ApprovalAutoEdit, "pers", permission.VerdictAsk},
		{permission.ApprovalAutoEdit, "foreign", permission.VerdictAsk},

		{permission.ApprovalWorkspace, "ro", permission.VerdictAllow},
		{permission.ApprovalWorkspace, "editor", permission.VerdictAllow},
		{permission.ApprovalWorkspace, "mut", permission.VerdictAllow},
		{permission.ApprovalWorkspace, "ask_u", permission.VerdictAllow},
		{permission.ApprovalWorkspace, "kept", permission.VerdictAllow},
		{permission.ApprovalWorkspace, "pers", permission.VerdictAsk},
		{permission.ApprovalWorkspace, "foreign", permission.VerdictAsk},

		{permission.ApprovalAsk, "ask_u", permission.VerdictAllow},
		{permission.ApprovalAsk, "ro", permission.VerdictAsk},
		{permission.ApprovalAsk, "foreign", permission.VerdictAsk},

		{permission.ApprovalYolo, "foreign", permission.VerdictAllow},
	}

	for _, tc := range cases {
		pol := PolicyForRegistry(tc.mode, nil, reg)
		if got, _ := pol.Evaluate(tc.tool, nil); got != tc.want {
			t.Errorf("mode=%s tool=%s: Evaluate = %v, want %v", tc.mode, tc.tool, got, tc.want)
		}
		if !pol.Personal["pers"] {
			t.Errorf("mode=%s: Personal set missing pers", tc.mode)
		}
		if pol.Personal["foreign"] {
			t.Errorf("mode=%s: foreign unexpectedly marked Personal", tc.mode)
		}
	}
}

// TestOutsideTrustedOriginBuiltinsKeepPrompting pins the four first-party tools
// deliberately kept outside Builtin (generate_image, terva_restart,
// terva_arm_restart, watch) so refactoring to tool metadata cannot weaken their
// approval posture.
func TestOutsideTrustedOriginBuiltinsKeepPrompting(t *testing.T) {
	wsPol := NewPolicy(permission.ApprovalWorkspace, nil)
	planPol := NewPolicy(permission.ApprovalPlan, nil)

	for _, name := range []string{"generate_image", "terva_restart", "terva_arm_restart", "watch"} {
		if IsBuiltin(name) {
			t.Errorf("%q must NOT be classified as Builtin", name)
		}
		if v, _ := wsPol.Evaluate(name, nil); v != permission.VerdictAsk {
			t.Errorf("workspace mode on %q = %v, want VerdictAsk", name, v)
		}
		if v, _ := planPol.Evaluate(name, nil); v != permission.VerdictDeny {
			t.Errorf("plan mode on %q = %v, want VerdictDeny", name, v)
		}
	}
	if !IsPersonal("watch") || !wsPol.Personal["watch"] {
		t.Error("watch must remain Personal")
	}
}
