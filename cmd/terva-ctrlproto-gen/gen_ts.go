package main

import (
	"bytes"
	"fmt"
	"go/ast"
	"sort"
	"strings"
)

// supervisorOnlyVerbs are served by the `terva serve` supervisor on its own
// connection (proposal D8), never by a workspace daemon. Excluded from the
// workspace web client's Verb union and VerbParams/VerbResults maps.
var supervisorOnlyVerbs = map[string]bool{
	"tenants.list":    true,
	"tenants.suspend": true,
	"tenants.resume":  true,
}

// supervisorOnlyStructs are wire types belonging solely to the supervisor's
// /supervisor surface (excluded from the workspace client bundle).
var supervisorOnlyStructs = map[string]bool{
	"TenantRef":          true,
	"TenantInfo":         true,
	"TenantsContainment": true,
	"TenantRefusal":      true,
	"TenantsListResult":  true,
}

// skippedStructs are omitted from top-level TS interfaces:
// - Error would shadow JS's global Error constructor and is represented inline on Frame.error.
var skippedStructs = map[string]bool{
	"Error": true,
}

// goToTSName preserves the existing TypeScript interface names where the web
// client already adopted a distinct identifier for a Go wire struct.
var goToTSName = map[string]string{
	"Event":           "WireEvent",
	"FileEntry":       "WireFileEntry",
	"GroupView":       "Group",
	"Hello":           "ServerHello",
	"ListItem":        "ListItemW",
	"PermissionRule":  "PermissionRuleInfo",
	"UsageWindowInfo": "UsageWindow",
}

type fieldOverride struct {
	tsType   string // if non-empty, overrides the generated TS type
	optional *bool  // if non-nil, overrides field optionality
}

func optTrue() *bool  { v := true; return &v }
func optFalse() *bool { v := false; return &v }

// fieldOverrides narrows plain Go string fields into the closed TypeScript
// discriminated unions that web components switch on, and preserves the two
// optional handshake fields that client unit tests construct minimally.
// Every key is validated against parsed Go structs so stale overrides fail generation.
var fieldOverrides = map[string]fieldOverride{
	"Frame.method":                   {tsType: "string"},
	"Frame.error":                    {tsType: "{ code: string; message: string }"},
	"Hello.protocol":                 {optional: optTrue()},
	"Hello.groups":                   {tsType: "string[]", optional: optTrue()},
	"SessionInfo.waiting":            {tsType: "'approval' | 'question'"},
	"ModelInfo.auth":                 {tsType: "'oauth' | 'apikey'"},
	"Widget.type":                    {tsType: "'heading' | 'text' | 'meter' | 'keyvalue' | 'table' | 'list' | 'group' | 'note' | 'action' | 'divider'"},
	"Widget.tone":                    {tsType: "WidgetTone"},
	"SessionProposal.kind":           {tsType: "'lore_entry' | 'open_thread' | 'cast_promotion' | 'scene_state' | 'scene_break' | 'lore_retire' | 'character_new'"},
	"SecretsKey.state":               {tsType: "'present' | 'absent' | 'missing' | 'unusable'"},
	"SecretsFile.state":              {tsType: "'absent' | 'encrypted' | 'plaintext' | 'unreadable'"},
	"SecretsGrant.mode":              {tsType: "'use' | 'read'"},
	"AuthFlowStep.kind":              {tsType: "'form' | 'display' | 'info'"},
	"AuthField.type":                 {tsType: "'text' | 'secret' | 'integer'"},
	"AuthState.kind":                 {tsType: "'started' | 'success' | 'error' | 'canceled'"},
	"TalkootSummary.state":           {tsType: "TeamState"},
	"TalkootView.color":              {optional: optTrue()},
	"TalkootView.state":              {tsType: "TeamState", optional: optTrue()},
	"TalkootMember.mark":             {optional: optTrue()},
	"TalkootRoutineSetParams.action": {tsType: "'pause' | 'resume' | 'delete'"},
	"TalkootMember.model_source":     {tsType: "'session' | 'model' | 'tier' | 'default'"},
	"TalkootCard.kind":               {tsType: "'permission' | 'ask' | 'proposal' | 'kickoff'"},
	"TalkootKickoff.state":           {tsType: "'waiting' | 'running' | 'done' | 'skipped'"},
	"TalkootOp.op":                   {tsType: "'add' | 'edit' | 'remove' | 'look'"},
	"TalkootOp.set":                  {tsType: "Record<string, TalkootOpValue>"},
	"TalkootTeamChange.field":        {tsType: "'title' | 'color' | 'charter' | 'budget_usd_per_day'"},
	"TalkootTeamChange.class":        {tsType: "'look' | 'voice' | 'authority'"},
	"TalkootProposal.class":          {tsType: "'look' | 'voice' | 'authority'"},
	"TalkootProposal.status":         {tsType: "'pending' | 'approved' | 'declined'"},
	"TalkootDecideParams.decision":   {tsType: "'approve' | 'decline'"},
}

// clientOnlyFields documents fields the web client attaches locally onto wire
// shapes (never sent over the wire). Checked by types-shape.test.ts.
var clientOnlyFields = map[string][]string{
	"GroupView": {"  system?: boolean"},
}

func generateTypesTS(spec *repoSpec) ([]byte, error) {
	// Build dynamic overrides derived from Go sources (workflow run statuses and
	// model param kinds) so those domains are never restated by hand.
	dynOverrides := make(map[string]fieldOverride, len(fieldOverrides)+2)
	for k, v := range fieldOverrides {
		dynOverrides[k] = v
	}
	dynOverrides["WorkflowRunInfo.status"] = fieldOverride{
		tsType: formatStringUnion(spec.workflowStatuses),
	}
	dynOverrides["ModelParamSpec.kind"] = fieldOverride{
		tsType: formatStringUnion(spec.modelParamKinds),
	}

	// Build unified lookup of emitted structs for validation.
	allStructs := map[string]*structSpec{}
	for name, st := range spec.coreStructs {
		allStructs[name] = st
	}
	for name, st := range spec.ctrlStructs {
		allStructs[name] = st
	}

	// Validate every override names a real struct and real json field.
	for key := range dynOverrides {
		parts := strings.SplitN(key, ".", 2)
		st, ok := allStructs[parts[0]]
		if !ok {
			return nil, fmt.Errorf("fieldOverrides references unknown struct %q", parts[0])
		}
		found := false
		for _, f := range st.Fields {
			if f.JSONName == parts[1] {
				found = true
				break
			}
		}
		if !found {
			return nil, fmt.Errorf("fieldOverrides references unknown field %q on %s", parts[1], parts[0])
		}
	}

	addrWorkspace := spec.addrConsts["AddrWorkspace"]
	addrTalkootPrefix := spec.addrConsts["AddrTalkootPrefix"]
	if addrWorkspace == "" || addrTalkootPrefix == "" {
		return nil, fmt.Errorf("missing AddrWorkspace or AddrTalkootPrefix in ctrlproto/addr.go")
	}

	var b bytes.Buffer
	b.WriteString("// Code generated by cmd/terva-ctrlproto-gen. DO NOT EDIT.\n")
	b.WriteString("//\n")
	b.WriteString("// Source: packages/agent/ctrlproto/*.go, packages/core/wire.go,\n")
	b.WriteString("//         packages/agent/workflow/runs/record.go, and\n")
	b.WriteString("//         packages/agent/workspace/workspace_modelparams.go.\n")
	b.WriteString("// Regenerate with: go run ./cmd/terva-ctrlproto-gen\n\n")

	// Addresses & client connection status.
	fmt.Fprintf(&b, "export const ADDR_WORKSPACE = '%s'\n\n", addrWorkspace)
	fmt.Fprintf(&b, "export const ADDR_TALKOOT_PREFIX = '%s'\n\n", addrTalkootPrefix)
	b.WriteString("export function talkootAddr(id: string): string {\n")
	b.WriteString("  return ADDR_TALKOOT_PREFIX + id\n")
	b.WriteString("}\n\n")
	b.WriteString("export type Status = 'connecting' | 'open' | 'closed'\n\n")
	b.WriteString("export type WidgetTone = 'default' | 'muted' | 'danger' | 'ok' | 'warn'\n\n")
	b.WriteString("export type TeamState = 'offline' | 'needs-you' | 'busy' | 'paused' | 'online'\n\n")
	b.WriteString("export type TalkootOpValue = string | number | boolean | null | string[] | TalkootMark\n\n")

	// Control-plane event type union derived from ctrlproto/event.go.
	b.WriteString("export type ControlEventType =\n")
	for _, ev := range spec.eventTypes {
		fmt.Fprintf(&b, "  | '%s'\n", ev)
	}
	b.WriteString("\n")

	// Verb union (formatted with `  | '<verb>'` lines followed by a blank line,
	// matching verbs.test.ts).
	var wsVerbs []string
	for _, v := range spec.verbs {
		if supervisorOnlyVerbs[v] {
			continue
		}
		wsVerbs = append(wsVerbs, v)
	}
	b.WriteString("export type Verb =\n")
	for _, v := range wsVerbs {
		fmt.Fprintf(&b, "  | '%s'\n", v)
	}
	b.WriteString("\n")

	// Emit core wire structs (excluding core.WireEvent, which is flattened into ctrlproto's WireEvent).
	var coreNames []string
	for name := range spec.coreStructs {
		if name == "WireEvent" {
			continue
		}
		coreNames = append(coreNames, name)
	}
	sort.Strings(coreNames)
	for _, name := range coreNames {
		writeTSInterface(&b, spec.coreStructs[name], spec, dynOverrides)
	}

	// Emit ctrlproto wire structs in sorted order.
	var ctrlNames []string
	for name := range spec.ctrlStructs {
		if supervisorOnlyStructs[name] || skippedStructs[name] {
			continue
		}
		ctrlNames = append(ctrlNames, name)
	}
	sort.Strings(ctrlNames)
	for _, name := range ctrlNames {
		writeTSInterface(&b, spec.ctrlStructs[name], spec, dynOverrides)
	}

	// Compatibility type aliases and helpers kept on the wire types module.
	b.WriteString("// PromptImage is an alias for Image (base64 inbound prompt attachment).\n")
	b.WriteString("export type PromptImage = Image\n\n")
	b.WriteString("// PersonaRefParams is an alias for PersonaGetParams / PersonaDeleteParams.\n")
	b.WriteString("export type PersonaRefParams = PersonaGetParams\n\n")
	b.WriteString("// askQuestions normalises single- and multi-question AskRequest shapes into a list.\n")
	b.WriteString("export function askQuestions(r: AskRequest): AskQuestion[] {\n")
	b.WriteString("  if (r.questions?.length) return r.questions\n")
	b.WriteString("  return [\n")
	b.WriteString("    {\n")
	b.WriteString("      question: r.question,\n")
	b.WriteString("      options: r.options,\n")
	b.WriteString("      recommended_options: r.recommended_options,\n")
	b.WriteString("      multi_select: r.multi_select,\n")
	b.WriteString("      allow_custom: r.allow_custom,\n")
	b.WriteString("    },\n")
	b.WriteString("  ]\n")
	b.WriteString("}\n\n")

	// Emit complete VerbParams and VerbResults maps for every workspace verb.
	b.WriteString("export type NoParams = Record<string, never> | null | undefined\n\n")

	b.WriteString("export interface VerbParams {\n")
	for _, v := range wsVerbs {
		de, ok := spec.dispatch[v]
		if !ok || de.ParamsType == "" {
			fmt.Fprintf(&b, "  '%s': NoParams\n", v)
			continue
		}
		fmt.Fprintf(&b, "  '%s': %s\n", v, tsTypeName(de.ParamsType))
	}
	b.WriteString("}\n\n")

	b.WriteString("export interface VerbResults {\n")
	for _, v := range wsVerbs {
		de, ok := spec.dispatch[v]
		if !ok || de.ResultType == "" {
			fmt.Fprintf(&b, "  '%s': void\n", v)
			continue
		}
		fmt.Fprintf(&b, "  '%s': %s\n", v, tsTypeName(de.ResultType))
	}
	b.WriteString("}\n\n")

	b.WriteString("export type ParamsFor<V extends Verb> = V extends keyof VerbParams ? VerbParams[V] : unknown\n\n")
	b.WriteString("export type ResultFor<V extends Verb> = V extends keyof VerbResults ? VerbResults[V] : unknown\n")

	return b.Bytes(), nil
}

func writeTSInterface(b *bytes.Buffer, st *structSpec, spec *repoSpec, overrides map[string]fieldOverride) {
	tsName := tsTypeName(st.Name)

	// Handle Go struct embedding:
	// - Event embeds core.WireEvent and maps to WireEvent: flatten core.WireEvent fields directly.
	// - Single embedded struct (e.g. CardView embeds CardSummary) emits `extends <Parent>`.
	var parent string
	var flattened []fieldSpec
	if st.Name == "Event" {
		if coreEv, ok := spec.coreStructs["WireEvent"]; ok {
			flattened = append(flattened, coreEv.Fields...)
		}
	} else if len(st.Embeds) == 1 {
		parent = tsTypeName(stripPkgPrefix(st.Embeds[0]))
	} else if len(st.Embeds) > 1 {
		for _, emb := range st.Embeds {
			bare := stripPkgPrefix(emb)
			if donor, ok := spec.ctrlStructs[bare]; ok {
				flattened = append(flattened, donor.Fields...)
			} else if donor, ok := spec.coreStructs[bare]; ok {
				flattened = append(flattened, donor.Fields...)
			}
		}
	}

	if parent != "" {
		fmt.Fprintf(b, "export interface %s extends %s {\n", tsName, parent)
	} else {
		fmt.Fprintf(b, "export interface %s {\n", tsName)
	}

	emitField := func(owner string, f fieldSpec) {
		key := owner + "." + f.JSONName
		ov, hasOv := overrides[key]
		tsTyp := goExprToTS(f.TypeExpr, spec)
		if f.StringEncoded && isJSONStringEncodable(f.TypeExpr) {
			tsTyp = "string"
		}
		if _, isPtr := f.TypeExpr.(*ast.StarExpr); isPtr && !f.OmitEmpty && tsTyp != "unknown" {
			tsTyp += " | null"
		}
		if hasOv && ov.tsType != "" {
			tsTyp = ov.tsType
		}
		opt := f.OmitEmpty
		if hasOv && ov.optional != nil {
			opt = *ov.optional
		}
		q := ""
		if opt {
			q = "?"
		}
		fmt.Fprintf(b, "  %s%s: %s\n", f.JSONName, q, tsTyp)
	}

	for _, f := range flattened {
		emitField("WireEvent", f)
	}
	for _, f := range st.Fields {
		emitField(st.Name, f)
	}
	for _, extra := range clientOnlyFields[st.Name] {
		b.WriteString(extra)
		b.WriteByte('\n')
	}
	b.WriteString("}\n\n")
}

func goExprToTS(e ast.Expr, spec *repoSpec) string {
	switch t := e.(type) {
	case *ast.Ident:
		switch t.Name {
		case "string":
			return "string"
		case "bool":
			return "boolean"
		case "int", "int8", "int16", "int32", "int64",
			"uint", "uint8", "uint16", "uint32", "uint64", "uintptr",
			"float32", "float64":
			return "number"
		case "any":
			return "unknown"
		case "Method":
			return "Verb"
		case "Group":
			return "string"
		default:
			if vals, ok := spec.stringEnums[t.Name]; ok && len(vals) > 0 {
				return formatStringUnion(vals)
			}
			return tsTypeName(t.Name)
		}
	case *ast.StarExpr:
		return goExprToTS(t.X, spec)
	case *ast.ArrayType:
		if id, ok := t.Elt.(*ast.Ident); ok && id.Name == "byte" {
			return "string" // Go []byte marshals as base64 JSON string
		}
		elt := goExprToTS(t.Elt, spec)
		if strings.Contains(elt, " | ") {
			return "(" + elt + ")[]"
		}
		return elt + "[]"
	case *ast.MapType:
		return "Record<" + goExprToTS(t.Key, spec) + ", " + goExprToTS(t.Value, spec) + ">"
	case *ast.SelectorExpr:
		pkg := exprString(t.X)
		sel := t.Sel.Name
		switch {
		case pkg == "time" && sel == "Time":
			return "string"
		case pkg == "json" && sel == "RawMessage":
			return "unknown"
		case pkg == "core":
			return tsTypeName(sel)
		default:
			return "unknown"
		}
	case *ast.InterfaceType:
		return "unknown"
	default:
		return "unknown"
	}
}

func tsTypeName(goName string) string {
	goName = stripPkgPrefix(goName)
	if renamed, ok := goToTSName[goName]; ok {
		return renamed
	}
	return goName
}

func stripPkgPrefix(s string) string {
	if i := strings.LastIndex(s, "."); i >= 0 {
		return s[i+1:]
	}
	return s
}

func formatStringUnion(vals []string) string {
	parts := make([]string, len(vals))
	for i, v := range vals {
		parts[i] = "'" + v + "'"
	}
	return strings.Join(parts, " | ")
}

// isJSONStringEncodable reports whether encoding/json honors the ",string" tag
// option for e (string, boolean, integer, and floating-point types, or a
// pointer to one).
func isJSONStringEncodable(e ast.Expr) bool {
	if ptr, ok := e.(*ast.StarExpr); ok {
		e = ptr.X
	}
	id, ok := e.(*ast.Ident)
	if !ok {
		return false
	}
	switch id.Name {
	case "string", "bool",
		"int", "int8", "int16", "int32", "int64",
		"uint", "uint8", "uint16", "uint32", "uint64", "uintptr",
		"float32", "float64":
		return true
	default:
		return false
	}
}
