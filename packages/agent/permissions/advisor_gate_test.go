package permissions

import (
	"testing"

	"terva.sh/terva/packages/core/permission"
)

// The advisor tool sends the conversation to the model the person named, and
// it changes nothing. Each mode answers for it as the permissions doc says:
// workspace and yolo run it, plan keeps it, and ask and auto-edit ask, as they
// ask for every call that is not read-only.
func TestEachModeAnswersForTheAdvisor(t *testing.T) {
	for mode, want := range map[permission.ApprovalMode]permission.PolicyVerdict{
		permission.ApprovalPlan:      permission.VerdictAllow,
		permission.ApprovalAsk:       permission.VerdictAsk,
		permission.ApprovalAutoEdit:  permission.VerdictAsk,
		permission.ApprovalWorkspace: permission.VerdictAllow,
		permission.ApprovalYolo:      permission.VerdictAllow,
	} {
		if v, _ := NewPolicy(mode, nil).Evaluate("advisor", nil); v != want {
			t.Errorf("advisor in %s: %v, want %v", mode, v, want)
		}
	}
	if !IsBuiltin("advisor") {
		t.Error("advisor is first-party and must not prompt as a foreign tool")
	}
}

// Plan keeps the advisor and does not put it past the person's rules. A deny
// rule stops it in every mode, and an ask rule makes plan and workspace ask.
func TestARuleStillGovernsTheAdvisor(t *testing.T) {
	for _, mode := range []permission.ApprovalMode{permission.ApprovalPlan, permission.ApprovalWorkspace, permission.ApprovalAsk} {
		deny := NewPolicy(mode, []permission.PermissionRule{{Tool: "advisor", Decision: permission.RuleDeny}})
		if v, _ := deny.Evaluate("advisor", nil); v != permission.VerdictDeny {
			t.Errorf("a deny rule must stop the advisor in %s, got %v", mode, v)
		}
	}
	for _, mode := range []permission.ApprovalMode{permission.ApprovalPlan, permission.ApprovalWorkspace} {
		ask := NewPolicy(mode, []permission.PermissionRule{{Tool: "advisor", Decision: permission.RuleAsk}})
		if v, _ := ask.Evaluate("advisor", nil); v != permission.VerdictAsk {
			t.Errorf("an ask rule must make the advisor ask in %s, got %v", mode, v)
		}
	}
}
