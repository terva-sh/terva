package permission

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"

	"terva.sh/terva/packages/core"
	"terva.sh/terva/packages/core/i18n"
)

// ApprovalMode names how much the agent may do without asking. It is
// one of two orthogonal axes — the other is the sandbox, which bounds
// what a tool can touch once it runs; the mode decides whether a tool
// call runs at all. Keeping the axes separate is deliberate (the
// conflated single-trust-level design is the known failure mode; see
// docs/plans/harness-landscape-2026.md A4/B6).
type ApprovalMode string

const (
	// ApprovalPlan permits read-only tools only. Mutating calls are
	// refused outright — not prompted — so the model is steered to
	// present a plan instead of attempting changes.
	ApprovalPlan ApprovalMode = "plan"
	// ApprovalAsk prompts for every tool call, read-only included:
	// it is the exact posture --no-yolo always had, kept bit-for-bit
	// so that flag can alias to it. A policy's Interactive and AskKeeps
	// name the calls that go to the person, and those do not prompt.
	ApprovalAsk ApprovalMode = "ask"
	// ApprovalAutoEdit auto-allows read-only tools and the file
	// editors (write/edit) and prompts for everything else — the
	// practical middle: file changes are cheap to review in a diff,
	// arbitrary commands are not.
	ApprovalAutoEdit ApprovalMode = "auto-edit"
	// ApprovalWorkspace trusts first-party tools and reads: every
	// built-in tool (read/write/edit/bash, bounded by the sandbox)
	// and every read-only tool — including read-only extension/MCP
	// tools — runs freely, while foreign tools that can have side
	// effects (a writing extension tool, a mutating MCP tool) prompt.
	// The trust axis here is origin (your own tools vs foreign code),
	// not just read-vs-write. The interactive default.
	ApprovalWorkspace ApprovalMode = "workspace"
	// ApprovalYolo auto-allows everything, foreign side-effecting
	// tools included.
	ApprovalYolo ApprovalMode = "yolo"
)

// ParseApprovalMode validates a mode string from a flag or config.
func ParseApprovalMode(s string) (ApprovalMode, error) {
	switch ApprovalMode(s) {
	case ApprovalPlan, ApprovalAsk, ApprovalAutoEdit, ApprovalWorkspace, ApprovalYolo:
		return ApprovalMode(s), nil
	}
	return "", i18n.Errorf("unknown approval mode %q (valid: plan, ask, auto-edit, workspace, yolo)", s)
}

// Authority classifies what kind of effect a tool can have, a finer
// distinction than the single read-only/mutating split. A tool's
// authority is declared by the tool (extension/MCP) or known for a
// built-in; it is advisory data the approval modes and UI consult, not
// a capability grant.
//
// The crucial distinction the read-only bool cannot express is
// network-read: a web fetch reads nothing on the local machine yet can
// leak data, trigger remote logging, or reach a private network, so it
// must NOT be folded into the local-read auto-allow. See
// docs/standard-tools.md.
//
// Unstable: the policy engine carries no promise before 1.0. The approval
// callback (Confirmer, ConfirmDecision, ConfirmRequest, GrantScope) and the
// ConfirmGate that calls it are stable.
type Authority string

// The Authority values.
//
// Unstable: the policy engine carries no promise before 1.0. The approval
// callback (Confirmer, ConfirmDecision, ConfirmRequest, GrantScope) and the
// ConfirmGate that calls it are stable.
const (
	// AuthLocalRead reads files/state under the jail with no process,
	// network, or external side effect. Auto-allowable as "read-only"
	// (plan-permitted, workspace/auto-edit auto-allowed). The legacy
	// read_only=true bool maps here.
	AuthLocalRead Authority = "local-read"
	// AuthLocalData reads AND writes the tool's own host-managed data
	// store — for an extension, its $TERVA_HOME/ext-data/<name> directory —
	// and nothing else: never the user's workspace, a process, the network,
	// or an external service. Because the write is confined to private,
	// host-controlled storage, it carries the same near-zero risk as
	// local-read, so it is auto-allowable too (no approval prompt;
	// permitted in plan mode). Use it for a memory/notes/state tool whose
	// effects never leave its own data dir. (Authority is advisory — the
	// host already controls where ext-data lives, so a tool can't widen
	// its reach by declaring this.)
	AuthLocalData Authority = "local-data"
	// AuthWorkspaceMutate writes files / edits workspace state.
	AuthWorkspaceMutate Authority = "workspace-mutation"
	// AuthProcessExec starts commands or long-running subprocesses.
	AuthProcessExec Authority = "process-execution"
	// AuthNetworkRead fetches URLs / search results. Not local-read:
	// gated like a side-effecting tool until a host network policy
	// (allowlist) opts it in.
	AuthNetworkRead Authority = "network-read"
	// AuthExternalMutate writes to third-party APIs, sends messages,
	// opens PRs, changes remote resources.
	AuthExternalMutate Authority = "external-mutation"
	// AuthUserInteraction blocks to ask the user something (the
	// ask_user_question tool) with no other side effect. Always
	// permitted — gating a question behind an approval prompt, or
	// refusing it in plan mode, is nonsensical.
	AuthUserInteraction Authority = "user-interaction"
)

// IsReadOnlyAuthority reports whether a declared authority is
// auto-allowable as read-only-equivalent: a side-effect-free local read
// (local-read) OR a write confined to the tool's own host-managed data
// store (local-data). Both carry near-zero risk, so both run without an
// approval prompt and stay available in plan mode. An empty/unknown value
// returns false so the caller falls back to the legacy read_only bool
// (empty) or treats the tool as side-effecting (unknown) — the safe
// default.
//
// Unstable: the policy engine carries no promise before 1.0. The approval
// callback (Confirmer, ConfirmDecision, ConfirmRequest, GrantScope) and the
// ConfirmGate that calls it are stable.
func IsReadOnlyAuthority(a string) bool {
	return Authority(a) == AuthLocalRead || Authority(a) == AuthLocalData
}

// RuleDecision is what a matched permission rule does with a call.
//
// Unstable: the policy engine carries no promise before 1.0. The approval
// callback (Confirmer, ConfirmDecision, ConfirmRequest, GrantScope) and the
// ConfirmGate that calls it are stable.
type RuleDecision string

// The RuleDecision values.
//
// Unstable: the policy engine carries no promise before 1.0. The approval
// callback (Confirmer, ConfirmDecision, ConfirmRequest, GrantScope) and the
// ConfirmGate that calls it are stable.
const (
	RuleAllow RuleDecision = "allow"
	RuleDeny  RuleDecision = "deny"
	// RuleAsk forces a confirmation prompt even in modes that would
	// auto-allow the call (and therefore refuses it in headless
	// modes, where no prompt exists) — except in yolo, which never
	// prompts: there an ask rule degrades to allow. Use deny, not ask,
	// to block something in yolo.
	RuleAsk RuleDecision = "ask"
)

// PermissionRule is one compiled, ordered permission rule. Rules are
// data, not config: compilation (regexp, validation, the
// project-rules-cannot-allow restriction) happens at the config
// boundary in packages/agent, so by the time a rule reaches the
// policy it is trusted and total.
//
// Unstable: the policy engine carries no promise before 1.0. The approval
// callback (Confirmer, ConfirmDecision, ConfirmRequest, GrantScope) and the
// ConfirmGate that calls it are stable.
type PermissionRule struct {
	// Tool matches the tool name: exact, or prefix glob when it ends
	// in '*' ("mcp_*").
	Tool string
	// Args, when non-nil, must additionally match the call's
	// arguments. It is tried against every top-level string field
	// value (so `^git (status|diff)` works for bash's command) and
	// against the compact JSON encoding as a fallback.
	Args *regexp.Regexp
	// Decision is what a match does.
	Decision RuleDecision
	// Reason is appended to deny refusals so the model knows why.
	Reason string
	// Source labels where the rule came from ("user", "project") for
	// refusal messages and debugging.
	Source string
}

// matches reports whether the rule applies to this call.
func (r PermissionRule) matches(toolName string, args json.RawMessage) bool {
	if strings.HasSuffix(r.Tool, "*") {
		if !strings.HasPrefix(toolName, strings.TrimSuffix(r.Tool, "*")) {
			return false
		}
	} else if r.Tool != toolName {
		return false
	}
	if r.Args == nil {
		return true
	}
	for _, txt := range argsMatchTexts(args) {
		if r.Args.MatchString(txt) {
			return true
		}
	}
	return false
}

// argsMatchTexts returns the strings a rule's Args pattern is tried
// against: each top-level string field value, then the compact JSON.
// Matching field values directly keeps patterns human ("^git status"
// instead of escaping JSON quoting around it).
func argsMatchTexts(args json.RawMessage) []string {
	var out []string
	var m map[string]any
	if err := json.Unmarshal(args, &m); err == nil {
		for _, v := range m {
			if s, ok := v.(string); ok && s != "" {
				out = append(out, s)
			}
		}
	}
	if b := strings.TrimSpace(string(args)); b != "" {
		out = append(out, b)
	}
	return out
}

// askKeeps reports a call that AskKeeps names. A policy with no AskKeeps
// keeps none.
func (p *PermissionPolicy) askKeeps(toolName string, args json.RawMessage) bool {
	return p.AskKeeps != nil && p.AskKeeps(toolName, args)
}

// PolicyVerdict is the outcome of evaluating a call against the
// policy, before any session memory or interactive prompt is
// consulted.
//
// Unstable: the policy engine carries no promise before 1.0. The approval
// callback (Confirmer, ConfirmDecision, ConfirmRequest, GrantScope) and the
// ConfirmGate that calls it are stable.
type PolicyVerdict int

// The PolicyVerdict values.
//
// Unstable: the policy engine carries no promise before 1.0. The approval
// callback (Confirmer, ConfirmDecision, ConfirmRequest, GrantScope) and the
// ConfirmGate that calls it are stable.
const (
	// VerdictAsk defers to the session cache and the Confirmer.
	VerdictAsk PolicyVerdict = iota
	// VerdictAllow runs the call without prompting.
	VerdictAllow
	// VerdictDeny refuses the call with a model-readable reason.
	VerdictDeny
)

// PermissionPolicy is the typed permission contract: an approval
// mode, an ordered rule list (first match wins), and the tool
// classification the modes need. The classification is explicit data
// supplied at construction — never derived by probing tool types —
// and unknown tools (extensions, MCP) default to mutating.
//
// Unstable: the policy engine carries no promise before 1.0. The approval
// callback (Confirmer, ConfirmDecision, ConfirmRequest, GrantScope) and the
// ConfirmGate that calls it are stable.
type PermissionPolicy struct {
	Mode ApprovalMode
	// Rules are evaluated in order; the first match decides. The
	// config layer orders project rules (restrict-only) ahead of
	// user rules.
	Rules []PermissionRule
	// ReadOnly names side-effect-free tools: auto-allowed in
	// auto-edit, the only tools permitted in plan. Built-ins seed it;
	// extension/MCP tools that declare read_only join at merge time.
	ReadOnly *core.ReadOnlySet
	// EditTools names the file editors auto-allowed in auto-edit
	// (write/edit). Static: only built-ins can be edit tools.
	EditTools map[string]bool
	// Builtin names the first-party tools (read/write/edit/bash and
	// the other tools terva itself registers). Used by workspace
	// mode to tell trusted built-ins from foreign extension/MCP
	// tools. Static, set at construction; anything not listed is
	// treated as foreign.
	Builtin map[string]bool
	// Interactive names tools whose only effect is asking the user
	// (ask_user_question). They are permitted in every mode, plan
	// included, and never prompt — gating a question behind approval is
	// nonsensical. Static, set at construction.
	Interactive map[string]bool
	// PlanKeeps names side-effecting tools that plan mode still permits.
	// Unlike Interactive, they get no free pass: a deny or ask rule still
	// stops them. Plan never prompts, so with no rule a kept tool runs
	// without an approval. Static, set at construction.
	PlanKeeps map[string]bool
	// AskKeeps, when set, reports a call that ask and auto-edit run with no
	// prompt. It is for a call whose only effect is to put something before
	// the person: a request that the person must still approve, or a message
	// to the person. A prompt for it asks the person whether they may be
	// asked. Like PlanKeeps, it gets no free pass: a deny or ask rule still
	// stops the call. It reads the arguments, because one tool can reach the
	// person or another party.
	AskKeeps func(toolName string, args json.RawMessage) bool
	// Personal names tools whose every call a person answers. The gate
	// takes no session grant for such a call, and no approval from a
	// classifier, because each call adds authority that no earlier answer
	// covered. The mode and the rules decide as for any tool: yolo and an
	// allow rule still run the call unasked, and a deny refuses it.
	// Static, set at construction.
	Personal map[string]bool
	// DecomposeCommand, when set, splits a single tool call into the
	// sequence of distinct command scopes it will run, returning one
	// synthetic args object per scope. A compound shell command like
	// `git diff && rm -rf /` becomes two args objects so each command
	// is judged against the rules on its own — an allow rule scoped to
	// `git *` cannot clear the `rm`, and an anchored deny (`^rm `)
	// matches the second command even though the line starts with git.
	// Core never parses a shell itself (it stays dependency-free); the
	// agent layer injects an AST-based splitter. Returning fewer than
	// two scopes (a simple command, a non-shell tool, an unparsable
	// line) means "judge as one unit" — the historical behavior.
	DecomposeCommand func(toolName string, args json.RawMessage) []json.RawMessage
}

// Evaluate runs the decision ladder for one call:
//
//  1. plan mode refuses anything not read-only — before rules, so an
//     allow rule cannot punch a hole in an explicit plan posture;
//  2. first matching rule decides (deny refuses, allow runs, ask
//     forces a prompt even in auto-allowing modes);
//  3. the mode's default applies.
func (p *PermissionPolicy) Evaluate(toolName string, args json.RawMessage) (PolicyVerdict, string) {
	// No policy means no opinion: defer to the gate's session cache
	// and Confirmer, which is exactly the historical NewConfirmGate
	// (--no-yolo) behavior. Yolo's allow-everything lives in the nil
	// *gate* fast path, not here.
	if p == nil {
		return VerdictAsk, ""
	}
	// Interactive tools (ask the user) are permitted in every mode,
	// before the plan-deny check and without prompting: blocking a
	// clarifying question behind approval — or refusing it in plan —
	// makes no sense. The tool has no side effect beyond the prompt.
	if p.Interactive[toolName] {
		return VerdictAllow, ""
	}
	if p.Mode == ApprovalPlan && !p.ReadOnly.Has(toolName) && !p.PlanKeeps[toolName] {
		return VerdictDeny, "tool call refused: approval mode 'plan' permits read-only tools only; present the intended change to the user instead of making it"
	}
	// Compound-command decomposition. A single shell call can run several
	// commands; judging each independently stops an allow rule scoped to
	// one program from clearing the others (and lets an anchored deny
	// match a command that isn't first on the line). Engaged whenever a
	// decomposer is wired — including with zero rules, where today every
	// scope resolves to the same mode default and only a parse is spent.
	// That uniformity is deliberate: the moment any default becomes
	// arg-sensitive, a rules-gated split would silently judge a rules-free
	// session's `git diff && rm -rf /` as one unit. The sandbox has always
	// split unconditionally; the policy now matches it.
	if p.DecomposeCommand != nil {
		if scopes := p.DecomposeCommand(toolName, args); len(scopes) >= 2 {
			sawAsk := false
			for _, sa := range scopes {
				switch v, reason := p.evalRulesAndDefault(toolName, sa); v {
				case VerdictDeny:
					// Deny-first: any denied command denies the whole line.
					return VerdictDeny, reason
				case VerdictAsk:
					sawAsk = true
				}
			}
			// Auto-run only if every command would; otherwise prompt once
			// for the line.
			if sawAsk {
				return VerdictAsk, ""
			}
			return VerdictAllow, ""
		}
	}
	return p.evalRulesAndDefault(toolName, args)
}

// evalRulesAndDefault runs the ordered rule list (first match wins) then
// the approval-mode default for one call. It is the single-unit core of
// Evaluate, factored out so the compound-command path can reuse it per
// scope. Assumes the plan-mode and interactive checks already ran (they
// are properties of the tool, not of an individual command scope).
func (p *PermissionPolicy) evalRulesAndDefault(toolName string, args json.RawMessage) (PolicyVerdict, string) {
	for _, r := range p.Rules {
		if !r.matches(toolName, args) {
			continue
		}
		switch r.Decision {
		case RuleDeny:
			msg := fmt.Sprintf("tool call denied by %s permission rule", r.Source)
			if r.Reason != "" {
				msg += ": " + r.Reason
			}
			return VerdictDeny, msg
		case RuleAllow:
			return VerdictAllow, ""
		case RuleAsk:
			// yolo means "never prompt me": an ask rule only asks to
			// prompt, so in yolo it has nothing to enforce and the call
			// runs. deny rules still block above — deny, not ask, is how
			// you stop something even in yolo.
			if p.Mode == ApprovalYolo {
				return VerdictAllow, ""
			}
			return VerdictAsk, ""
		}
	}
	switch p.Mode {
	case ApprovalYolo:
		return VerdictAllow, ""
	case ApprovalWorkspace:
		// Trust first-party tools and reads (including read-only
		// foreign tools); foreign side-effecting tools fall through
		// to a prompt.
		if p.Builtin[toolName] || p.ReadOnly.Has(toolName) {
			return VerdictAllow, ""
		}
	case ApprovalAutoEdit:
		if p.ReadOnly.Has(toolName) || p.EditTools[toolName] || p.askKeeps(toolName, args) {
			return VerdictAllow, ""
		}
	case ApprovalAsk:
		if p.askKeeps(toolName, args) {
			return VerdictAllow, ""
		}
	case ApprovalPlan:
		// A read-only call, or one PlanKeeps names that no rule stopped
		// (every other mutating call was refused above).
		return VerdictAllow, ""
	}
	return VerdictAsk, ""
}
