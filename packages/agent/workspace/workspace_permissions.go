package workspace

import (
	"slices"
	"strings"

	"terva.sh/terva/packages/agent/config"
	"terva.sh/terva/packages/agent/ctrlproto"
	"terva.sh/terva/packages/agent/permissions"
	"terva.sh/terva/packages/core/permission"
	"terva.sh/terva/packages/i18n"
)

// The permissions inspector surface: the session's approval mode + compiled
// rules and the live "always-allow" grants. Backed by the per-session
// ConfirmGate. Grant revocation is session-scoped; rule add/remove edits USER
// config and applies live to every session (gate.SetRules), since user rules are
// process-global. Only user rules are editable here — project rules can't hold
// allow (the self-approval ban) and extension/builtin rules aren't config.

// permissionsView builds the permissions pane from the session's gate.
func (s *wsSession) permissionsView() *ctrlproto.PermissionsView {
	// Trust is set before the gate check: a pure-yolo session has no approval
	// rules to inspect but still has a trust posture, and it is the one a yolo
	// user most wants stated — nothing is asking, so trust is what is left.
	v := &ctrlproto.PermissionsView{
		Mode:    string(permission.ApprovalYolo),
		CWD:     s.cwd,
		Trusted: s.trusted.Load(),
	}
	if s.ws != nil && s.ws.sandbox != nil && s.ws.sandbox.Locked() {
		v.Jailed = true
		v.WritableRoots = s.ws.sandbox.Roots()
	}
	if s.gate == nil {
		return v // pure-yolo: no gate, nothing else to inspect
	}
	v.Mode = string(s.gate.Mode())
	for _, r := range s.gate.Rules() {
		args := ""
		if r.Args != nil {
			args = r.Args.String()
		}
		v.Rules = append(v.Rules, ctrlproto.PermissionRule{
			Tool: r.Tool, Args: args, Decision: string(r.Decision), Reason: r.Reason,
			Source: r.Source, Removable: r.Source == "user" || r.Source == "project",
		})
	}
	v.AllowAll, v.Grants = s.gate.Grants()
	return v
}

// permissionsAction handles grant revocation (session-scoped) and user-rule
// add/remove (persisted to user config + applied live to every session).
func (s *wsSession) permissionsAction(action string, args map[string]string) error {
	if s.gate == nil {
		return ctrlproto.Errorf(ctrlproto.CodeUnsupported, "%s", i18n.T("no permission gate for this session"))
	}
	switch action {
	case "revoke":
		tool := args["tool"]
		if tool == "" {
			return ctrlproto.Errorf(ctrlproto.CodeBadRequest, "%s", i18n.T("revoke: missing tool"))
		}
		s.gate.Revoke(tool)
		s.broadcast(ctrlproto.SurfaceUpdatedEvent("permissions"))
	case "revoke_all":
		s.gate.ClearAllowAll()
		s.broadcast(ctrlproto.SurfaceUpdatedEvent("permissions"))
	case "add_rule":
		tool := strings.TrimSpace(args["tool"])
		decision := strings.ToLower(strings.TrimSpace(args["decision"]))
		if tool == "" {
			return ctrlproto.Errorf(ctrlproto.CodeBadRequest, "%s", i18n.T("add_rule: missing tool"))
		}
		if !validRuleDecision(decision) {
			return ctrlproto.Errorf(ctrlproto.CodeBadRequest, "%s", i18n.T("add_rule: decision must be allow, deny, or ask"))
		}
		rule := config.PermissionRuleConfig{Tool: tool, Args: strings.TrimSpace(args["args"]), Decision: decision, Reason: strings.TrimSpace(args["reason"])}
		var err error
		if args["scope"] == "project" {
			// Project rules are restrict-only — the self-approval ban forbids allow.
			if decision == string(permission.RuleAllow) {
				return ctrlproto.Errorf(ctrlproto.CodeBadRequest, "%s", i18n.T("add_rule: project rules can't grant allow"))
			}
			err = setProjectPermissionRule(s.cwd, rule, true)
		} else {
			err = addUserPermissionRule(rule)
		}
		if err != nil {
			return ctrlproto.Errorf(ctrlproto.CodeInternal, "add_rule: %v", err)
		}
		s.ws.refreshAllPolicies()
		s.ws.BroadcastAll(ctrlproto.SurfaceUpdatedEvent("permissions"))
	case "remove_rule":
		rule := config.PermissionRuleConfig{Tool: args["tool"], Args: args["args"], Decision: strings.ToLower(args["decision"])}
		var err error
		if args["scope"] == "project" {
			err = setProjectPermissionRule(s.cwd, rule, false)
		} else {
			err = removeUserPermissionRule(rule)
		}
		if err != nil {
			return ctrlproto.Errorf(ctrlproto.CodeInternal, "remove_rule: %v", err)
		}
		s.ws.refreshAllPolicies()
		s.ws.BroadcastAll(ctrlproto.SurfaceUpdatedEvent("permissions"))
	default:
		return ctrlproto.Errorf(ctrlproto.CodeBadRequest, "%s", i18n.T("unknown permissions action %q", action))
	}
	return nil
}

func validRuleDecision(d string) bool {
	switch d {
	case string(permission.RuleAllow), string(permission.RuleDeny), string(permission.RuleAsk):
		return true
	}
	return false
}

// addUserPermissionRule appends a rule to the user config (idempotent on an
// exact duplicate), via MutateConfig's atomic read-modify-write. The sole
// durable-grant writer: both the permissions pane's add_rule and the confirm
// dialog's PersistTool answer (wired in workspace_session.go) land here.
func addUserPermissionRule(rule config.PermissionRuleConfig) error {
	return config.MutateConfig(func(c *config.Config) {
		if slices.Contains(c.Permissions, rule) {
			return
		}
		c.Permissions = append(c.Permissions, rule)
	})
}

// removeUserPermissionRule deletes the first user rule matching tool+args+
// decision (the fields the pane sends back for a listed rule).
func removeUserPermissionRule(match config.PermissionRuleConfig) error {
	return config.MutateConfig(func(c *config.Config) {
		for i, r := range c.Permissions {
			if r.Tool == match.Tool && r.Args == match.Args && strings.EqualFold(r.Decision, match.Decision) {
				c.Permissions = append(c.Permissions[:i], c.Permissions[i+1:]...)
				return
			}
		}
	})
}

// setProjectPermissionRule adds or removes a rule in the project config's
// permissions array (.terva/config.json). add=false just drops the matching
// rule. Project rules are restrict-only and apply even in an untrusted
// workspace.
//
// The generic-map round-trip is config.MutateProjectConfig's, not a fourth copy
// of it: this and the three setters in packages/agent/config edit different keys
// of ONE document, so they have to agree about how it is read, published and
// serialized — and being in a different package meant nothing forced them to.
func setProjectPermissionRule(cwd string, rule config.PermissionRuleConfig, add bool) error {
	return config.MutateProjectConfig(cwd, func(doc map[string]any) {
		var list []any
		if arr, ok := doc["permissions"].([]any); ok {
			for _, e := range arr {
				if m, ok := e.(map[string]any); ok && projectRuleMatches(m, rule) {
					continue // drop the match (dedup on add, delete on remove)
				}
				list = append(list, e)
			}
		}
		if add {
			obj := map[string]any{"tool": rule.Tool, "decision": rule.Decision}
			if rule.Args != "" {
				obj["args"] = rule.Args
			}
			if rule.Reason != "" {
				obj["reason"] = rule.Reason
			}
			list = append(list, obj)
		}
		if len(list) == 0 {
			delete(doc, "permissions")
			return
		}
		doc["permissions"] = list
	})
}

func projectRuleMatches(m map[string]any, r config.PermissionRuleConfig) bool {
	tool, _ := m["tool"].(string)
	args, _ := m["args"].(string)
	dec, _ := m["decision"].(string)
	return tool == r.Tool && args == r.Args && strings.EqualFold(dec, r.Decision)
}

// refreshAllPolicies rebuilds every live session's rule set from config and
// swaps it onto the gate (SetRules preserves each session's live Mode). Used
// after a user-rule edit, since user rules are process-global.
func (w *Workspace) refreshAllPolicies() {
	w.mu.Lock()
	sess := make([]*wsSession, 0, len(w.sessions))
	for _, s := range w.sessions {
		sess = append(sess, s)
	}
	w.mu.Unlock()
	for _, s := range sess {
		if s.gate == nil {
			continue
		}
		// A nil policy (yolo + no rules) means "no rules" — clear them, or a
		// just-removed rule would linger on the gate.
		var rules []permission.PermissionRule
		pol, warns := permissions.BuildPolicy(s.argsSnapshot().PermInputs())
		if pol != nil {
			rules = pol.Rules
		}
		s.gate.SetRules(rules)
		s.reloadPolicyWarnings(warns)
	}
}

// reloadPolicyWarnings replaces the pending policy warnings after a live rule
// reload. They go out at once when a client is attached to read them; with none
// attached they wait for the next turn, as the warnings from a session build do,
// because a notice broadcast to no one is lost.
func (s *wsSession) reloadPolicyWarnings(warns []string) {
	s.setPolicyWarnings(warns)
	if s.hub.attached() {
		s.flushPolicyWarnings()
	}
}

// setPolicyWarnings records the warnings from building this session's
// permission policy, replacing any not yet shown.
//
// A session-build diagnostic reaches stderr before the TUI owns the screen, a
// muted note, or the daemon's log, and no web client at all. That was tolerable
// for most diagnostics and not for these: a project config that cannot be
// parsed drops every restriction it holds (its deny and ask rules, and the
// extension and MCP disable lists among them), so the agent runs with fewer
// checks than the repository's author wrote, and nothing the user reads said so. The
// warnings are kept here and sent as error notices by flushPolicyWarnings.
func (s *wsSession) setPolicyWarnings(warns []string) {
	s.mu.Lock()
	s.policyNotice = append([]string(nil), warns...)
	s.mu.Unlock()
}

// flushPolicyWarnings sends the pending policy warnings to every attached
// client as error notices, once. It runs when a turn starts, because a notice
// is not replayed in a snapshot, and at session build no client has attached
// yet. The TUI and the web client both render notices.
func (s *wsSession) flushPolicyWarnings() {
	s.mu.Lock()
	pending := s.policyNotice
	s.policyNotice = nil
	s.mu.Unlock()
	for _, w := range pending {
		s.broadcast(ctrlproto.NoticeEvent("error", "", w))
	}
}
