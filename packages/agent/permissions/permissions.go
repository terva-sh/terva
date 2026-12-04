// Package permissions decides what a run may do: the effective approval mode,
// the layered rule set the confirm gate evaluates, the sandbox's jail posture,
// and the workspace-trust verdict those lean on.
//
// It is the config boundary of the permission subsystem. The evaluation ladder
// itself is packages/core/permission/policy.go; the store, the paths and the
// on-disk state are packages/agent/config's. What lives here is the policy in between.
//
// # It does not import package build, and that is the point
//
// This was six files inside build, the DI container, where a resolver could
// read any of Args's seventy-three fields by reaching for it. The seven it
// actually reads are Inputs now, and build projects itself into that
// (Args.PermInputs) rather than this package reaching in. The dependency points
// one way: build asks permissions what is allowed, never the reverse. A back
// edge would be an import cycle, so the compiler is the guard.
//
// # Classifications are functions, not maps
//
// Which tools are read-only, first-party, editors, or interactive is what the
// ladder trusts. Those tables stay unexported and are reached through
// RegisterReadOnly/RegisterBuiltin to write and IsReadOnly/IsBuiltin (plus the
// *Names and *Set accessors) to read — because an exported map would let any
// importer silently reclassify a mutating tool as read-only, which is the one
// mistake the classification exists to prevent.
package permissions

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"terva.sh/terva/packages/agent/config"
	"terva.sh/terva/packages/agent/mcp"
	"terva.sh/terva/packages/agent/mcpbridge"
	"terva.sh/terva/packages/agent/mode"
	"terva.sh/terva/packages/agent/talkoot"
	"terva.sh/terva/packages/agent/tools"
	"terva.sh/terva/packages/core"
	"terva.sh/terva/packages/core/permission"
	"terva.sh/terva/packages/envcompat"
)

// This file is the config boundary of the permission subsystem: it
// resolves the effective approval mode, compiles JSON rule configs
// into typed permission.PermissionRules (enforcing the project-layer
// self-approval ban), and assembles the permission.PermissionPolicy the
// confirm gate evaluates. The evaluation ladder itself lives in
// packages/core/permission/policy.go.

// readOnly names the built-in tools with no side effects. This
// is the explicit classification the approval modes consume — plan
// permits only these, auto-edit auto-allows them. Tools not listed
// here (including every extension/MCP tool) are treated as mutating;
// a new built-in must be added deliberately.
var readOnly = map[string]bool{
	"read":            true,
	"grep":            true,
	"glob":            true,
	"terva_status":    true,
	"session_inspect": true,
	// Cross-session search reads this project's own transcripts and writes
	// nothing — the same class as session_inspect, and the same reason it must
	// survive plan-mode pruning: recalling what a previous session decided is
	// exactly the work plan mode exists to do.
	"session_search": true,
	// Enumeration of terva's own session store. It opens no transcript beyond
	// one bounded meta row per listed session and writes nothing, so it is the
	// same class as the two above. Plan mode needs it most of all: finding
	// which earlier session decided a thing is the work plan mode exists to do,
	// and a plan-mode agent that cannot list sessions cannot start.
	"session_list": true,
	"skill":        true,
	// The task tools mutate only terva's own task board under $TERVA_HOME — never
	// the workspace — so they auto-admit and stay available in plan mode like a
	// read-only tool (the built-in equivalent of the former extension's
	// AuthorityLocalData). task_list is a pure read; create/update/archive touch
	// only that board, which never appears in a workspace diff.
	"task_list":    true,
	"task_create":  true,
	"task_update":  true,
	"task_archive": true,
	// memory is the same case as the task board: it writes ONLY terva's own
	// durable memory files under $TERVA_HOME, never the workspace, so it never
	// appears in a diff and auto-admits. Staying available in plan mode is the
	// point rather than an accident — a model that cannot record what it just
	// learned, in the mode meant for investigation, loses exactly the findings
	// that mode exists to produce.
	"memory": true,
	// watchers lists and cancels this session's own watchers. A cancel only
	// takes authority away, and the records live under $TERVA_HOME, never in
	// the workspace. So it runs unasked and stays in plan mode, where a
	// session that waits on nothing should still be able to stop a check.
	"watchers": true,
	// goal records the model's report on the session's goal: done, blocked
	// or wait. It touches no file and grants no authority, so it runs unasked
	// and stays in plan mode, where a goal's turns still need to report.
	"goal": true,
	// activate_tools only changes which tool schemas are advertised this session
	// (lazy tool visibility, retro H2·b) — visibility, never authority — so it
	// auto-admits without a confirm, like session_inspect. Each tool it reveals
	// still faces its own gate when actually called.
	"activate_tools": true,
	// deliver_result writes only the swarm state dir under the terva home —
	// never the workspace — the same AuthorityLocalData rationale as the task
	// tools above. Read-only classification also keeps it alive in plan mode,
	// where a dispatched reviewer must still deliver its findings.
	"deliver_result": true,
	// share_file copies a file the agent could ALREADY read into terva's own
	// share area under $TERVA_HOME — never the workspace, never a diff — so the
	// same AuthorityLocalData rationale holds. Its reach is the sandbox's read
	// set, and its audience is the single user who owns the daemon; it grants no
	// authority the agent did not already have, it only makes the bytes
	// clickable. Alive in plan mode for deliver_result's reason: a session that
	// has drafted something for the user should be able to hand it over.
	"share_file": true,
	// worktree_list joins git's own worktree bookkeeping with the managed
	// registry and mutates neither beyond reconciling entries git already
	// dropped — the read-only pre-decision call. Its four siblings
	// (create/claim/release/remove) mutate git state and stay out of this map
	// on purpose: they classify like write/edit, not like reads.
	"worktree_list": true,
	// The five ticket_* read tools read the .tickets store through
	// git-ticket's ticket package and write nothing — the read half of
	// docs/plans/git-ticket.md. Their six write siblings (create/update/
	// transition/claim/comment/fix) stay out of this map on purpose: a ticket
	// store lives in the user's repository and lands in their next commit,
	// so they classify like write/edit, not like reads.
	//
	// ticket_fix is the trap in that list. It is ticket_check's other half
	// and it reads like one more validator, but it moves and rewrites files
	// in the store. A name that rhymes with a read is not a reason to grant
	// it a read's authority.
	"ticket_list":   true,
	"ticket_search": true,
	"ticket_get":    true,
	"ticket_ready":  true,
	"ticket_check":  true,
	// ticket_store selects which configured store the tools above and their
	// write siblings reach. It classifies like activate_tools: it changes what
	// the tools reach and grants no authority of its own. User configuration
	// already named every store it can select, and each write to the selected
	// store still faces its own gate. See docs/permissions.md.
	"ticket_store": true,
	// talkoot_roster reads the roster and each member's status. Its siblings
	// talkoot_send and talkoot_handoff are not here: an envelope starts
	// another member's turn, which spends that member's budget. Plan mode
	// still permits them, through planKeeps.
	"talkoot_roster": true,
	// talkoot_teams lists the daemon's talkoots for the team manager. It reads
	// rosters and states, as talkoot_roster does.
	"talkoot_teams": true,
	// talkoot_templates lists the team templates for the team manager, or
	// returns the text of one. It reads the files the builder reads.
	"talkoot_templates": true,
	// The two note tools read and write only the talkoot's notes under
	// $TERVA_HOME, never the workspace: the AuthorityLocalData rationale of
	// the task tools and memory above. A note wakes nobody and spends
	// nothing, so no router guard is skipped. A planning member's plan note
	// is the work plan mode exists to produce.
	"talkoot_note_write": true,
	"talkoot_note_read":  true,
}

// editTools names the file editors auto-edit additionally allows:
// their effects show up in diffs and the session transcript, unlike
// arbitrary shell commands.
var editTools = map[string]bool{
	"write": true,
	"edit":  true,
}

// interactive names tools whose only effect is asking the user
// (permission.AuthUserInteraction). They are permitted in every mode, plan
// included, and never prompt — and they are exempt from plan mode's
// registry pruning so the model can still ask while planning.
var interactive = map[string]bool{
	"ask_user_question": true,
}

// personal names tools whose every call a person answers
// (permission.PermissionPolicy.Personal): no session grant and no classifier
// answers for the person.
//
// watch is outside the first-party trusted set, so workspace mode asks for
// it as it asks for a foreign tool, and plan refuses it. A watcher runs a
// command on a timer and starts turns that no person typed, so each one is a
// new grant of authority (TKT-01M8JK186).
var personal = map[string]bool{
	"watch": true,
}

// planKeeps names side-effecting tools that plan mode still permits. A
// talkoot member in plan posture only plans, and its plan reaches the team as
// an envelope: without these tools it could not reply at all. They are not
// interactive, so a deny or ask rule still stops them. Plan itself never
// prompts, so with no rule they run unasked. The router's spend, turn, hop,
// and rate guards bound every send.
//
// ⚠️ An envelope starts the recipient's turn in the recipient's own posture.
// A planning member can wake a member that writes. A person who wants each
// send approved writes an ask rule for talkoot_send and talkoot_handoff.
//
// talkoot_propose writes a proposal and changes no roster. Only a person's
// approval applies it, so a planning member may propose.
var planKeeps = map[string]bool{
	"talkoot_send":    true,
	"talkoot_handoff": true,
	"talkoot_propose": true,
	// talkoot_draft saves a draft under $TERVA_HOME and writes no roster. Only
	// the person's Create makes the team, so a planning manager may draft.
	"talkoot_draft": true,
	// talkoot_workspace moves a workspace: either member into its worktree.
	// Outside the worktree the member runs in plan, so without this it could
	// never enter.
	"talkoot_workspace": true,
	// talkoot_wake plans one later turn of the member itself, in its own
	// posture, so a planning member that waits on a result may set one. The
	// person's talkoot_wakes caps bound it, and a deny or ask rule stops it.
	"talkoot_wake": true,
	// talkoot_routine writes a proposal, as talkoot_propose does. Only a
	// person's approval stores the routine, so a planning member may ask.
	// memberAskKeeps gives ask and auto-edit the same answer for it.
	"talkoot_routine": true,
	// advisor changes nothing in the workspace or outside it, which is the
	// promise of plan mode, and a plan is where advice is worth the most. It
	// sends the conversation to the provider the person named for that, and
	// advisor.max_uses bounds it. A deny or ask rule still stops it.
	"advisor": true,
}

// builtin names the first-party tools workspace mode trusts (alongside
// read-only tools); it asks only for foreign extension/MCP tools — and for
// the three first-party names deliberately kept OUT of this set (see
// toolclass_test.go's outside-trusted-origin list: generate_image and the
// restart pair prompt on purpose). Lists names that may not be registered in
// a given session (swarm_spawn, chat_send_*, the play tools) so they
// classify correctly whenever they are; anything not listed is treated as
// foreign.
var builtin = map[string]bool{
	"read":               true,
	"write":              true,
	"edit":               true,
	"bash":               true,
	"grep":               true,
	"glob":               true,
	"terva_status":       true,
	"session_inspect":    true,
	"session_search":     true,
	"session_list":       true,
	"skill":              true,
	"task_list":          true,
	"task_create":        true,
	"task_update":        true,
	"task_archive":       true,
	"memory":             true,
	"activate_tools":     true,
	"deliver_result":     true,
	"swarm_spawn":        true,
	"chat_send_image":    true,
	"chat_send_file":     true,
	"talkoot_send":       true,
	"talkoot_handoff":    true,
	"talkoot_roster":     true,
	"talkoot_teams":      true,
	"talkoot_templates":  true,
	"talkoot_draft":      true,
	"talkoot_note_write": true,
	"talkoot_note_read":  true,
	"talkoot_propose":    true,
	"talkoot_workspace":  true,
	"talkoot_wake":       true,
	"talkoot_routine":    true,
	"watchers":           true,
	"goal":               true,
	"share_file":         true,
	"ask_user_question":  true,
	"worktree_list":      true,
	"worktree_create":    true,
	"worktree_claim":     true,
	"worktree_release":   true,
	"worktree_remove":    true,
	"ticket_list":        true,
	"ticket_search":      true,
	"ticket_get":         true,
	"ticket_ready":       true,
	"ticket_check":       true,
	"ticket_create":      true,
	"ticket_update":      true,
	"ticket_transition":  true,
	"ticket_claim":       true,
	"ticket_comment":     true,
	"ticket_fix":         true,
	"ticket_store":       true,
	// ticket_init creates the store the other eleven work. It is first-party
	// and it is a write: it puts .tickets/, .gitattributes and AGENTS.md in
	// the user's repository, so it stays out of readOnly with its six write
	// siblings and is pruned in plan mode with them.
	"ticket_init": true,
	// The play-and-deliberation four, trusted by decision (2026-07-27) after
	// the classification audit found them prompting as foreign while
	// swarm_spawn — which spawns TOOL-BEARING children at yolo — was trusted.
	// world_note/world_reveal touch only narrative state (append + reveal;
	// edits stay user verbs); actor_spawn voices a cast the user declared at
	// session creation, which WAS the consent; raati_convene spends model
	// calls but holds no tool authority and has swarm_spawn's live opt-in.
	"world_note":    true,
	"world_reveal":  true,
	"actor_spawn":   true,
	"raati_convene": true,
	// advisor sends the conversation to the model the person named in the
	// user file, and it changes nothing. Naming that model was the consent,
	// and advisor.max_uses bounds the calls of each turn, so workspace mode
	// does not ask. It is not read-only: ask and auto-edit ask for it, as
	// they ask for every call that leaves the machine (TKT-01M8K145G).
	"advisor": true,
}

// Inputs is everything the permission resolvers read out of Args: seven
// fields of seventy-three.
//
// The resolvers used to take the whole Args, which said nothing true about
// their blast radius — you had to grep to learn that adding a field to Args
// could not affect a permission decision, and nothing stopped a resolver from
// quietly starting to read one. The seven are declared here instead, so the
// dependency is a thing you can read and a thing a guard can hold
// (TestPermissionLogicReadsOnlyPermArgs).
//
// It is deliberately NOT exported. The five exported entry points still take
// Args and project it here — every one of their eleven callers already holds
// an Args, so exporting this type would buy them a conversion at the call site
// and buy the reader nothing. What it buys is that the logic below the
// adapters no longer mentions Args, which is the precondition for moving this
// cluster out of package build (Q8 step b).
type Inputs struct {
	// Mode keys modePosture — the defaults a session inherits.
	Mode mode.Mode
	// CWD is the project whose trust state, project config, and persisted
	// unjail entry apply.
	CWD string
	// Approval is --approval, the highest-precedence answer.
	Approval string
	// NoYolo is --no-yolo, the alias for --approval=ask.
	NoYolo bool
	// Jail and NoJail are this run's explicit sandbox flags. NoJail wins if
	// both are given, as it always has.
	Jail   bool
	NoJail bool
	// Trust is --trust: trust the working directory for this invocation only.
	Trust bool
	// TalkootMember is set for a session that holds a seat in a talkoot. Its
	// policy then refuses the git ticket CLI through bash (memberTicketRule).
	TalkootMember bool
	// TeamBridge is set for a worker that reaches its talkoot through the
	// Talkoot MCP bridge (--team-socket). Its policy then lets the bridge's
	// tools through in every posture (teamBridgeRules).
	TeamBridge bool
}

// TeamBridgeTools names the Talkoot bridge's tools as terva's MCP client
// registers them: mcp_terva_talkoot_talkoot_send and its siblings.
func TeamBridgeTools() []string {
	out := make([]string, len(talkoot.BridgeTools))
	for i, t := range talkoot.BridgeTools {
		out[i] = mcp.NamespaceTool(mcpbridge.TeamServerName, t)
	}
	return out
}

// teamBridgeRules allows each of the Talkoot bridge's tools.
//
// 🔑 The daemon is these tools' one gate (decision 0023). It runs the person's
// hooks and rules against the native tool name and opens the card in the
// talkoot's inbox, as it does for a claude worker, which pre-approves the same
// three tools. A gate here as well would ask the person twice for one send.
// The rules go first, so a worker's own rule for mcp_* does not stop a call the
// daemon has still to judge.
func teamBridgeRules() []permission.PermissionRule {
	var rules []permission.PermissionRule
	for _, name := range TeamBridgeTools() {
		rules = append(rules, permission.PermissionRule{
			Tool:     name,
			Decision: permission.RuleAllow,
			Reason:   "the talkoot's daemon gates this call",
			Source:   "talkoot",
		})
	}
	return rules
}

// memberTicketRule refuses a Talkoot member the git ticket CLI. A member works
// tickets through the ticket tools. They write under the member's own actor,
// record its claims, and check that it did not author a change it closes
// (TKT-01M396R1T). The CLI writes as the person, and a claim through it would
// leave no record.
//
// 🔑 It goes first, so a user or project allow rule cannot reach past it, and
// it denies rather than asks, so it holds in yolo. It refuses every git ticket
// command, reads too, because a subcommand or status can be quoted or cased
// past any list of them. The ticket tools cover the reads.
//
// ⚠️ It steers a model off the CLI, and it is not a boundary. It reads command
// text, so a git alias, a variable, eval, or another interpreter gets past it,
// and so does an edit of the ticket file. Every one of those writes a file
// under .tickets/, and the diff shows it to the member's reviewer.
var memberTicketRule = permission.PermissionRule{
	Tool:     "bash",
	Args:     memberTicketCLI,
	Decision: permission.RuleDeny,
	Reason:   "a Talkoot member works tickets through the ticket tools, which write under its own actor, record its claims, and check that it did not author a change it closes",
	Source:   "talkoot",
}

// memberTicketCLI matches a git ticket invocation: git, any global options,
// then ticket, or git-ticket. It matches where a command starts: at the start
// of the line, after a separator or an opening bracket, after a runner such
// as sudo, env, xargs, or eval and its options, or inside sh -c. So a message or an echo that
// only names git ticket passes. Quotes, ANSI-C quotes ($'x'), and backslashes
// may sit around or inside the words, as the shell removes them. An option
// value may be quoted with spaces in it, and case is ignored.
var memberTicketCLI = func() *regexp.Regexp {
	const q = `(?:\$?['"]|\\)*`
	letters := func(w string) string { return q + strings.Join(strings.Split(w, ""), q) + q }
	gap := q + `\s+` + q
	val := `(?:"[^"]*"|'[^']*'|\S+)`
	start := `(?:^|[\n;&|({` + "`" + `]|\$\(|\b(?:ba|z|da|k)?sh(?:\s+-\S+)*\s+-\w*c\s|\s-(?:exec|execdir|ok|okdir)\s)\s*`
	runner := `(?:\w+=` + val + `\s+|(?:sudo|doas|env|command|builtin|exec|nohup|nice|ionice|time|xargs|eval|setsid|stdbuf|timeout|chrt|taskset)(?:\s+(?:-\S+(?:\s+[^-\s]\S*)?|\d\S*))*\s+)*`
	path := `(?:[^\s'"]*/)?`
	opt := `-(?:[Cc]` + gap + val + `|-(?:git-dir|work-tree|namespace|config-env|super-prefix)` + gap + val + `|[\w-]*(?:=` + val + `)?)`
	return regexp.MustCompile(`(?i)` + start + runner + q + path + letters("git") +
		`(?:-` + letters("ticket") + `|(?:` + gap + opt + `)*` + gap + letters("ticket") + `)(?:[\s;|&()<>` + "`" + `]|$)`)
}()

// modePosture is the security posture a run mode inherits when nothing
// overrides it: the approval mode its sessions default to, and whether the
// sandbox starts locked to the cwd.
//
// It is one table for the same reason modeSurface is (surface.go): a new run
// mode has to ANSWER what a session may do unattended, not inherit an answer
// from the tail of a boolean chain. Both halves used to be `||` chains in the
// two resolvers below, with this table living in hostcaps_test.go as a
// hand-maintained mirror asserted against them. The mirror is the code now —
// the rows cannot drift from the resolvers because the resolvers read them.
//
// docs/architecture/06-extensibility.md §1.5 carries the full host capability
// matrix, of which this is the security half.
//
// The rows worth reading twice:
//
//   - mode.Web is the one workspace-approval mode that is NOT jailed. That pair
//     is deliberate: workspace approval's trust-the-built-ins premise leans on
//     cwd confinement, which the web host provides by serving the workspace it
//     was started in.
//   - mode.Bot is jailed for a stronger reason than the other two: its user is
//     whoever can type into a chat room. It has always been jailed, but it rode
//     mode.Interactive's default to get there until it had a mode of its own;
//     botcmd's comment ("Jail is left alone: built-in file/shell tools stay
//     confined to the cwd") records that as deliberate. Named here now rather
//     than inherited by accident — the same fix as its approval row, where a
//     typo'd config value used to hand a chat room un-gated tools.
//   - mode.SwarmAgent runs yolo, and with no --approval on its argv (pinned in
//     swarm/runner_test.go) a child never even builds a gate object. It still
//     runs full extension discovery and the user's MCP set, so this row is a
//     security boundary, not a default: tightening or loosening it is a
//     decision, made here.
//   - mode.Attach and mode.Replay assemble no agent of their own; their rows say
//     what the resolvers would answer if one ever did.
var modePosture = map[mode.Mode]struct {
	approval permission.ApprovalMode
	jailed   bool
}{
	// A real user is present to answer the foreign-tool prompts, so the
	// permission round-trip engages out of the box: in ACP a
	// session/request_permission to the editor, in web a broadcast approval
	// dialog to the browser, in a bot an ask in the paired chat via its
	// ChatConfirmer.
	mode.Interactive: {permission.ApprovalWorkspace, true},
	mode.ACP:         {permission.ApprovalWorkspace, true},
	mode.Bot:         {permission.ApprovalWorkspace, true},
	mode.Web:         {permission.ApprovalWorkspace, false},

	// Nobody to prompt, so a prompting default would refuse foreign tools and
	// break unattended automation; and no jail, so that automation isn't
	// surprised by path confinement.
	mode.Print:      {permission.ApprovalYolo, false},
	mode.JSON:       {permission.ApprovalYolo, false},
	mode.RPC:        {permission.ApprovalYolo, false},
	mode.SwarmAgent: {permission.ApprovalYolo, false},
	mode.Attach:     {permission.ApprovalYolo, false},
	mode.Replay:     {permission.ApprovalYolo, false},

	// A member has nobody to prompt either, and it still does NOT get yolo.
	//
	// The modes above are unattended automation that the operator started on
	// the machine it runs on, for one run they are watching. A member is a
	// long-lived daemon on another box, and the whole point of it is that
	// somebody elsewhere reads and eventually drives it. Granting an unjailed
	// yolo here would make check-in itself an escalation: dial a hub, and the
	// sessions on this machine quietly gain the right to run any tool anywhere
	// on the filesystem.
	//
	// So it fails closed, the same way postureOf fails closed for a mode with
	// no row at all. Today that costs nothing, because the hub refuses to route
	// commands to a member and no turn starts through this daemon. When
	// fleet-control lands, routing an approval prompt back to whoever is
	// driving is part of that design, and this row is where the answer changes.
	mode.Member: {permission.ApprovalWorkspace, true},
	// The supervisor runs no agent and opens no session, so nothing ever
	// inherits this row — every tenant's posture is decided in that tenant's
	// own child process, which resolves as mode.Web.
	//
	// It is nonetheless the MOST RESTRICTIVE pair rather than a convenient one,
	// on the same reasoning as the surface row: a value that is never read is a
	// value nobody is checking, so the day something does read it, it must not
	// hand a process that terminates authentication for other people the
	// posture we give unattended automation.
	mode.Serve: {permission.ApprovalWorkspace, true},
}

// postureOf answers for a mode with no posture row, and it fails CLOSED: ask
// before every tool, and keep the sandbox locked to the cwd.
//
// It used to fail open — yolo, unjailed — because that is what the boolean
// chains it replaced did, by falling off the end rather than by deciding. That
// is the wrong direction for this question, and it is the wrong direction for
// the same reason SurfaceOf gives for going the other way: the two mistakes are
// not symmetric. An unknown mode wrongly asked to confirm costs a prompt
// somebody can answer. An unknown mode wrongly handed yolo runs every tool
// unconfirmed, anywhere on the filesystem, and says nothing while it does.
//
// Nothing in the shipping binary reaches this branch. Every declared Mode has a
// row (TestModePostureTableIsExhaustive), ParseArgs defaults Mode to
// mode.Interactive, and the two production sites that build an Args literal
// without one — ResolveAttachToken's and resolveProjectScoped's — read
// disjoint fields and never consult a posture. So this is a guard against a
// future caller, not a fix for a live defect: it costs nothing today and it
// decides which way the floor tilts when someone does reach it.
//
// The safe answer is ApprovalAsk rather than ApprovalWorkspace because
// workspace mode trusts the built-in tools, and trusting anything requires
// knowing what is running. We do not know that here. A host with no confirmer
// wired degrades this to refusal (HeadlessConfirmGate), which is also safe.
func postureOf(m mode.Mode) (permission.ApprovalMode, bool) {
	if p, ok := modePosture[m]; ok {
		return p.approval, p.jailed
	}
	return permission.ApprovalAsk, true
}

// ResolveApprovalMode picks the effective mode: flag beats the
// --no-yolo alias beats the user-config default beats the mode's
// built-in default (modePosture).
//
// A bot rarely reaches that last step — botRun settles args.Approval to yolo
// first, and an explicit --approval/--no-yolo/config value is answered above.
// It reaches it in exactly one case: a config `approval` string that does not
// parse. That case must fail toward asking, not toward running, which is what
// its posture row says.
func ResolveApprovalMode(p Inputs, cfg config.Config) permission.ApprovalMode {
	if p.Approval != "" {
		if m, err := permission.ParseApprovalMode(p.Approval); err == nil {
			return m
		}
	}
	if p.NoYolo {
		return permission.ApprovalAsk
	}
	if cfg.Approval != "" {
		if m, err := permission.ParseApprovalMode(cfg.Approval); err == nil {
			return m
		}
	}
	approval, _ := postureOf(p.Mode)
	return approval
}

// ResolveJail decides the sandbox's startup lock state.
//
// Precedence, highest first:
//
//	--jail / --no-jail        this run only (--no-jail wins if both are
//	                          given, as it always has). Either flag settles
//	                          it, so a stored exception never overrides what
//	                          the user just typed.
//	unjailed.json             a persisted per-directory exception
//	mode default              modePosture's jailed cell
//
// The default is on for the modes with a real user because it pairs with their
// workspace approval mode: that premise — trust the built-ins — holds precisely
// BECAUSE the built-ins are confined to the cwd. Web is the documented
// exception; modePosture says why.
//
// A store that cannot be read leaves the jail on and the error is surfaced by
// the caller (JailNotice). Failing closed is the only safe direction: a
// sandbox must never come down because a file was corrupt.
func ResolveJail(p Inputs) bool {
	switch {
	case p.NoJail:
		return false
	case p.Jail:
		return true
	}
	if unjailed, err := config.IsPathUnjailed(p.CWD); err == nil && unjailed {
		return false
	}
	_, jailed := postureOf(p.Mode)
	return jailed
}

// JailNotice describes the resolved jail posture for the user-facing surfaces.
// Persisted reports that the sandbox is down because of a stored decision
// rather than a flag — a state the user made once and will not otherwise be
// reminded of.
type JailNotice struct {
	Jailed    bool
	Persisted bool
	Entry     config.UnjailEntry
	// AutoApproved is the combination worth saying out loud: the sandbox is
	// down AND the approval mode auto-approves the built-in tools. Each is a
	// deliberate choice; together they mean built-in tools may write anywhere
	// on the filesystem without asking, and nothing else on screen says so.
	AutoApproved bool
	Err          error
}

// ResolveJailNotice resolves the jail posture along with why, for the callers
// that have to tell the user about it.
func ResolveJailNotice(p Inputs, cfg config.Config) JailNotice {
	n := JailNotice{Jailed: ResolveJail(p)}
	if p.Jail || p.NoJail {
		return n // an explicit flag this run: the user just said it, don't nag
	}
	store, err := config.LoadUnjailStore()
	if err != nil {
		n.Err = err
		return n
	}
	ok, e := store.IsUnjailed(p.CWD)
	if !ok {
		return n
	}
	n.Persisted = true
	n.Entry = e
	switch ResolveApprovalMode(p, cfg) {
	case permission.ApprovalWorkspace, permission.ApprovalYolo:
		n.AutoApproved = true
	}
	return n
}

// Message renders the notice for a user-facing surface, or "" when there is
// nothing worth saying. A persisted unjail is worth saying: unlike a flag, the
// user set it once — possibly long ago — and the status bar signals it only by
// the ABSENCE of a "jailed" badge, which is no signal at all.
func (n JailNotice) Message() string {
	if n.Err != nil {
		// The store is unreadable, so the jail stayed on. Say so: silence here
		// would look identical to "you have no unjail rules", and the user
		// would wonder why their directory is suddenly confined.
		return fmt.Sprintf("could not read the unjail list (%v) — staying jailed", n.Err)
	}
	if !n.Persisted {
		return ""
	}
	// Says WRITE, not "read and write": reads are unconfined whether or not
	// the jail is on, so naming them here implied the rule had granted
	// something it did not, and buried the thing it actually granted.
	if n.AutoApproved {
		return fmt.Sprintf("unjailed by a saved rule for %s, and the approval mode auto-approves built-in tools: "+
			"they may write anywhere without asking. `terva jail` to undo", n.Entry.Real)
	}
	return fmt.Sprintf("unjailed by a saved rule for %s — tools may write outside it. `terva jail` to undo", n.Entry.Real)
}

// JailNoticeFor is ResolveJailNotice with the user config loaded, for the call
// sites that don't already hold one (same convenience shape as
// EffectiveApprovalMode).
func JailNoticeFor(p Inputs) JailNotice {
	cfg, err := config.LoadConfig()
	if err != nil {
		cfg = config.Config{}
	}
	return ResolveJailNotice(p, cfg)
}

// WarnPersistentlyUnjailed prints the notice to stderr for the modes with no
// status line. The counterpart of WarnRestrictedWorkspace (trust_cli.go), and
// the same stance: inform, never prompt.
func WarnPersistentlyUnjailed(p Inputs) {
	if msg := JailNoticeFor(p).Message(); msg != "" {
		fmt.Fprintf(os.Stderr, "terva: %s\n", msg)
	}
}

// EffectiveApprovalMode is ResolveApprovalMode with the user config
// loaded — for call sites (tool-registry build) that don't already
// hold a Config.
func EffectiveApprovalMode(p Inputs) permission.ApprovalMode {
	cfg, _ := config.LoadConfig()
	return ResolveApprovalMode(p, cfg)
}

// compilePermissionRules turns config rules into typed rules.
// projectLayer enforces the self-approval ban: an untrusted project
// rule may deny or ask, never allow. Broken rules (bad decision, bad
// regexp, empty tool) are dropped with a warning instead of failing
// startup — a typo in one rule must not take the whole binary down.
func compilePermissionRules(rules []config.PermissionRuleConfig, source string, projectLayer bool) ([]permission.PermissionRule, []string) {
	var out []permission.PermissionRule
	var warns []string
	for i, rc := range rules {
		warn := func(msg string) {
			warns = append(warns, fmt.Sprintf("%s permission rule %d dropped: %s", source, i+1, msg))
		}
		if strings.TrimSpace(rc.Tool) == "" {
			warn("tool is required")
			continue
		}
		dec := permission.RuleDecision(strings.ToLower(strings.TrimSpace(rc.Decision)))
		switch dec {
		case permission.RuleAllow, permission.RuleDeny, permission.RuleAsk:
		default:
			warn(fmt.Sprintf("unknown decision %q (valid: allow, deny, ask)", rc.Decision))
			continue
		}
		if projectLayer && dec == permission.RuleAllow {
			warn("project rules may not allow (a cloned repo cannot grant itself tool access); use deny or ask")
			continue
		}
		var re *regexp.Regexp
		if rc.Args != "" {
			var err error
			re, err = regexp.Compile(rc.Args)
			if err != nil {
				warn(fmt.Sprintf("args regexp: %v", err))
				continue
			}
		}
		out = append(out, permission.PermissionRule{
			Tool:     strings.TrimSpace(rc.Tool),
			Args:     re,
			Decision: dec,
			Reason:   rc.Reason,
			Source:   source,
		})
	}
	return out, warns
}

// BuildPolicy assembles the policy for this invocation:
// effective mode, the layered rule list, and the built-in tool
// classification. Returns nil when the mode is yolo and no rules exist
// — the historical no-gate fast path.
//
// Layer order (first match wins): user, then project, then extension.
// The user is sovereign on their own machine — an explicit user rule
// outranks any restrict-only layer, and the user layer is the only one
// that may `allow`. The restrict-only layers apply only where no
// higher layer already decided: a repo-specific project rule beats a
// global extension default, both can tighten but never grant.
//
// A user config that cannot be read is a warning here, and the policy is
// built from whatever the parse left behind. So is a project config that
// exists but cannot be read or parsed: its rules are left out, and the warning
// says so. A host with a person to read the warning prints it. LoadPolicy is
// the form for a host with nobody to tell.
func BuildPolicy(p Inputs) (*permission.PermissionPolicy, []string) {
	var warns []string
	cfg, err := config.LoadConfig()
	if err != nil {
		warns = append(warns, fmt.Sprintf("permissions: user config unreadable, rules ignored: %v", err))
	}
	pol, more, perr := policyFromConfig(p, cfg)
	if perr != nil {
		warns = append(warns, projectConfigWarning(perr))
	}
	return pol, append(warns, more...)
}

// projectConfigWarning is the warning BuildPolicy gives for a project config
// that exists but cannot be read or parsed. It names what was lost, not only
// the file. Every setting in config.ProjectRestrictions can only tighten, so
// leaving them out runs the agent with fewer checks than the repository's
// author wrote: its deny and ask rules do not apply, and extensions and MCP
// servers it disables can start.
//
// It is the one report for the whole file, not only for its permission rules.
// Every host that starts an agent builds a policy, so this reaches the user
// wherever terva runs (TKT-01M372ESJB): stderr for the headless modes, the
// first-turn error notice in the daemon and the TUI, and a refusal from
// LoadPolicy for the SDK. It warns rather than refusing to start extensions and
// MCP servers, so that a typo in a repository's file cannot take away the
// user's own tools.
func projectConfigWarning(err error) string {
	return fmt.Sprintf("config: project config unreadable, so none of its settings apply until it is fixed. "+
		"These restrictions are NOT applied: %s. Extensions and MCP servers it disables can start: %v",
		projectRestrictionList(), err)
}

// projectRestrictionList renders config.ProjectRestrictions for a message,
// saying what the permissions field holds.
func projectRestrictionList() string {
	names := make([]string, len(config.ProjectRestrictions))
	for i, n := range config.ProjectRestrictions {
		if n == "permissions" {
			n = "permissions (its deny and ask rules)"
		}
		names[i] = n
	}
	return strings.Join(names, ", ")
}

// LoadPolicy is BuildPolicy that fails when the user config cannot be read,
// or when a project config exists and cannot be read or parsed.
//
// 🚨 That failure takes the user's permission rules and approval mode with it.
// Under a headless default of yolo, BuildPolicy then finds nothing to enforce
// and returns nil, which a host reads as "no gate needed". A host that prints
// the warning leaves the user a signal. A host that prints nothing, such as the
// SDK, would run every tool unchecked without one, so it takes the error and
// refuses to start instead. A broken project config is the same failure for
// the project's deny and ask rules, and gets the same answer. The remaining
// warnings, for single rules dropped as malformed, are returned as BuildPolicy
// returns them.
func LoadPolicy(p Inputs) (*permission.PermissionPolicy, []string, error) {
	cfg, err := config.LoadConfig()
	if err != nil {
		return nil, nil, fmt.Errorf("permissions: user config unreadable, so its permission rules and approval mode cannot be applied: %w", err)
	}
	pol, warns, perr := policyFromConfig(p, cfg)
	if perr != nil {
		return nil, nil, fmt.Errorf("config: project config unreadable, so its restrictions cannot be applied (%s): %w", projectRestrictionList(), perr)
	}
	return pol, warns, nil
}

// policyFromConfig is BuildPolicy after the user config is loaded. The error
// is a project config that exists but cannot be read or parsed. The policy is
// still built without it, and each caller decides whether that is a warning or
// a refusal. A missing project config is not an error.
func policyFromConfig(p Inputs, cfg config.Config) (*permission.PermissionPolicy, []string, error) {
	var warns []string
	mode := ResolveApprovalMode(p, cfg)

	var rules []permission.PermissionRule
	if p.TeamBridge {
		rules = append(rules, teamBridgeRules()...)
	}
	if p.TalkootMember {
		rules = append(rules, memberTicketRule)
	}
	ur, uw := compilePermissionRules(cfg.Permissions, "user", false)
	rules = append(rules, ur...)
	warns = append(warns, uw...)
	pc, projErr := config.LoadProjectConfig(p.CWD)
	if pc != nil {
		pr, w := compilePermissionRules(pc.Permissions, "project", true)
		rules = append(rules, pr...)
		warns = append(warns, w...)
	}
	// Extension-suggested rules from PROJECT extension bundles are gated
	// on Workspace Trust: an untrusted project's extensions don't load,
	// so their suggested deny/ask rules must not apply either. User-ext
	// (global) suggestions always apply. The project's own restrict-only
	// rules above stay honored even when untrusted — they can only tighten
	// (rows 4/5 of docs/plans/workspace-trust.md).
	er, ew := extensionPermissionRules(p.CWD, ResolveTrustState(p.CWD, p.Trust).IsTrusted())
	rules = append(rules, er...)
	warns = append(warns, ew...)

	if mode == permission.ApprovalYolo && len(rules) == 0 {
		return nil, warns, projErr
	}
	pol := NewPolicy(mode, rules)
	if p.TalkootMember {
		pol.AskKeeps = memberAskKeeps
	}
	if p.TeamBridge {
		// Plan refuses before the rules run. A planning member replies to its
		// team as a native one does, through planKeeps.
		for _, name := range TeamBridgeTools() {
			pol.PlanKeeps[name] = true
		}
	}
	return pol, warns, projErr
}

// memberAskKeeps names the calls of a Talkoot member that ask and auto-edit
// run with no approval card: a request for a routine, and a message to the
// person alone (TKT-01M7TCSS9). Each only puts something before the person.
// A routine's own card still waits for an approval, and a message to the
// person starts no turn and spends no budget.
//
// The two postures above plan asked for both tools, and plan ran both through
// planKeeps. So the stricter posture was the looser one. With nobody present
// a card ends the work at the deadline, so a routine of a member in ask or
// auto-edit could not report what it found.
//
// 🚨 It holds only while routines are on in the user configuration, and it
// reads that key at each call. Routines are what make a member work with
// nobody present, and a person turns them on from the user layer alone. A
// person who never turned them on keeps every card that ask and auto-edit
// opened before. Turning routines off brings the cards back at the next call.
//
// 🚨 A message with a member among its recipients still asks. An envelope
// starts that member's turn, in that member's posture, on that member's
// budget. talkoot.AddressesPerson holds for every roster, so this needs no
// roster. A person's bare name is not such an address, and a send to it asks.
// The router refuses an address of a person who is not at the chain's root.
//
// A deny rule or an ask rule that a person wrote still decides the call,
// because the policy reads its rules first.
func memberAskKeeps(toolName string, args json.RawMessage) bool {
	switch toolName {
	case "talkoot_routine", "talkoot_send":
	default:
		return false
	}
	if !config.TalkootRoutines().On {
		return false
	}
	if toolName == "talkoot_routine" {
		return true
	}
	// 🔑 The tool's own decode. The gate must read the recipients that the
	// tool then sends to. Arguments that the tool refuses get the card.
	to, ok := tools.TalkootSendTo(args)
	if !ok || len(to) == 0 {
		return false
	}
	for _, recipient := range to {
		if !talkoot.AddressesPerson(recipient) {
			return false
		}
	}
	return true
}

// decomposeBashForPolicy is the shell splitter the permission policy
// injects (permission.PermissionPolicy.DecomposeCommand). For a bash call that
// runs more than one command it returns one synthetic `{"command": …}`
// args object per command, so the policy judges each against the rules
// independently; for anything else it returns nil and the call is judged
// as a single unit. The shell parsing lives here in packages/agent/tools
// so packages/core stays free of a shell grammar.
func decomposeBashForPolicy(toolName string, args json.RawMessage) []json.RawMessage {
	if toolName != "bash" {
		return nil
	}
	var a struct {
		Command string `json:"command"`
	}
	if err := json.Unmarshal(args, &a); err != nil {
		return nil
	}
	scopes := tools.DecomposeBashCommand(a.Command)
	if len(scopes) < 2 {
		return nil
	}
	out := make([]json.RawMessage, 0, len(scopes))
	for _, s := range scopes {
		b, err := json.Marshal(struct {
			Command string `json:"command"`
		}{Command: s})
		if err != nil {
			continue
		}
		out = append(out, b)
	}
	if len(out) < 2 {
		return nil
	}
	return out
}

// DeriveGrantScopes is the narrow-grant deriver hosts install on a
// ConfirmGate (permission.ConfirmGate.SetScopeDeriver): for a bash call it turns
// the command into the anchored "always allow <command>" options the
// permission dialog offers next to the blanket grant. Bash-only on
// purpose — other tools' args have no command grammar to anchor on, and
// mode defaults already auto-allow the read-only ones. Same layering as
// decomposeBashForPolicy above: the shell parsing stays out of core.
func DeriveGrantScopes(toolName string, args json.RawMessage) []permission.GrantScope {
	if toolName != "bash" {
		return nil
	}
	var a struct {
		Command string `json:"command"`
	}
	if err := json.Unmarshal(args, &a); err != nil {
		return nil
	}
	return tools.BashGrantScopes(a.Command)
}

// extensionPermissionRules collects suggested rules from installed
// extension bundles (the `permissions` Key in extension.json — see
// docs/extensions.md). Extensions are code the user installed, but
// their *suggested policy* still may only restrict: like project
// rules, allow is rejected, so installing a bundle can tighten the
// posture but never grant tool access the user didn't. Evaluated last
// (after user and project): a bundle's ask/deny is a default the user
// can always override with an explicit allow in their own config, and
// a project rule wins over it where the user is silent.
// trustProject gates the PROJECT extension roots: an untrusted workspace
// contributes no project-ext-suggested rules (its extensions don't load).
// The user-ext (global) root is always read.
func extensionPermissionRules(cwd string, trustProject bool) ([]permission.PermissionRule, []string) {
	var roots []string
	if home := config.TervaHome(); home != "" {
		roots = append(roots, filepath.Join(home, "extensions"))
	}
	if cwd != "" && trustProject {
		for _, dirName := range envcompat.ProjectDirNames() {
			roots = append(roots, filepath.Join(cwd, dirName, "extensions"))
		}
	}
	var rules []permission.PermissionRule
	var warns []string
	for _, root := range roots {
		entries, err := os.ReadDir(root)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if !e.IsDir() {
				continue
			}
			mb, err := os.ReadFile(filepath.Join(root, e.Name(), "extension.json"))
			if err != nil {
				continue
			}
			var m struct {
				Name        string                        `json:"name"`
				Enabled     *bool                         `json:"enabled"`
				Permissions []config.PermissionRuleConfig `json:"permissions"`
			}
			if json.Unmarshal(mb, &m) != nil || (m.Enabled != nil && !*m.Enabled) || len(m.Permissions) == 0 {
				continue
			}
			source := "extension"
			if m.Name != "" {
				source = "extension " + m.Name
			}
			r, w := compilePermissionRules(m.Permissions, source, true)
			rules = append(rules, r...)
			warns = append(warns, w...)
		}
	}
	return rules, warns
}

// BuiltinReadOnlySet seeds the policy's dynamic read-only registry
// with the built-in classification. Extension/MCP tools that declare
// read_only join later via Resolved.MergeExtensionTools.
func BuiltinReadOnlySet() *core.ReadOnlySet {
	names := make([]string, 0, len(readOnly))
	for n := range readOnly {
		names = append(names, n)
	}
	return core.NewReadOnlySet(names...)
}

// The classification tables are maps, and a map is not an API.
//
// scripting_on.go (a build-tagged file in package build) adds code_execution to
// two of them at registration time. While everything lived in one package that
// was a map write; across a package boundary it would have to be an EXPORTED
// map write, which hands every importer the ability to reclassify any tool —
// including silently marking a mutating tool read-only, which is the one
// mistake this classification exists to prevent. So the mutation gets a name
// and the reads get predicates, and the maps stay unexported.
//
// Registration happens during package init and is not safe to call afterwards:
// the tables are read without synchronization by every gate check.

// RegisterReadOnly classifies a tool as having no side effects — plan mode
// permits it and auto-edit auto-allows it. The claim must follow the tool's
// actual capability: a tool that gains a mutating path has to lose this entry
// in the same commit.
func RegisterReadOnly(name string) { readOnly[name] = true }

// RegisterBuiltin marks a tool as first-party, so workspace mode trusts it
// instead of prompting the way it does for extension and MCP tools.
func RegisterBuiltin(name string) { builtin[name] = true }

// IsReadOnly reports the read-only classification. Plan mode's registry pruning
// asks this; so does the policy ladder, through BuiltinReadOnlySet.
func IsReadOnly(name string) bool { return readOnly[name] }

// IsInteractive reports whether a tool's only effect is asking the user
// (permission.AuthUserInteraction). Those are permitted in every mode, plan included,
// and are exempt from plan mode's pruning so the model can still ask.
func IsInteractive(name string) bool { return interactive[name] }

// The name accessors exist for one caller: build's tool-classification census,
// which checks that every registered tool is classified and that no
// classification outlives its tool. That check needs the registry (build's) and
// the tables (this package's), and package permissions must not import build —
// so the tables come to it, as sorted copies rather than the live maps.

// IsBuiltin reports whether a tool is first-party and therefore trusted by
// workspace approval mode.
func IsBuiltin(name string) bool { return builtin[name] }

// BuiltinNames, ReadOnlyNames and EditToolNames return each classification's
// members, sorted, as a fresh slice.
func BuiltinNames() []string     { return sortedKeys(builtin) }
func ReadOnlyNames() []string    { return sortedKeys(readOnly) }
func EditToolNames() []string    { return sortedKeys(editTools) }
func InteractiveNames() []string { return sortedKeys(interactive) }

func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// EditToolSet and BuiltinSet return a classification as a fresh map, for a
// caller assembling a permission.PermissionPolicy by hand — acp_mode.go does, and so
// do the ladder tests. Copies, so a hand-built policy cannot reclassify the
// real one, which an exported map would have allowed.
func EditToolSet() map[string]bool {
	out := make(map[string]bool, len(editTools))
	for k, v := range editTools {
		out[k] = v
	}
	return out
}

// InteractiveSet returns the ask-the-user classification as a fresh map.
//
// It did not exist, and its absence is why a policy built elsewhere was missing
// the field: acp_mode.go had accessors for ReadOnly, EditTools and Builtin and
// reached for all three, because those were the ones on offer.
func InteractiveSet() map[string]bool {
	out := make(map[string]bool, len(interactive))
	for k, v := range interactive {
		out[k] = v
	}
	return out
}

// NewPolicy returns a PermissionPolicy in mode carrying rules, plus EVERY
// static field the evaluator needs.
//
// It exists because those fields were chosen in two places, and the second
// place set four of the seven. acp_mode.go's synthYoloPolicy omitted:
//
//   - Interactive, so ask_user_question was gated behind approval — and in
//     plan mode, which an ACP client can reach with session/set_mode, a
//     question can never be approved at all. The field's own doc calls gating
//     a question behind approval nonsensical.
//   - DecomposeCommand, so a compound `git diff && rm -rf /` was judged as ONE
//     unit against rules written per command. An allow rule scoped to `git *`
//     covers the whole line, which is the exact attack that field's doc
//     describes.
//
// Its comment claimed the maps were "the same ones buildPermissionPolicy uses,
// so a later switch to ask/auto-edit/workspace evaluates tools the same way".
// Three of them were; the two that decide what a rule MEANS were absent.
func NewPolicy(mode permission.ApprovalMode, rules []permission.PermissionRule) *permission.PermissionPolicy {
	return &permission.PermissionPolicy{
		Mode:             mode,
		Rules:            rules,
		ReadOnly:         BuiltinReadOnlySet(),
		EditTools:        EditToolSet(),
		Builtin:          BuiltinSet(),
		Interactive:      InteractiveSet(),
		PlanKeeps:        maps.Clone(planKeeps),
		Personal:         maps.Clone(personal),
		DecomposeCommand: decomposeBashForPolicy,
	}
}

// BuiltinSet returns the first-party classification as a fresh map.
func BuiltinSet() map[string]bool {
	out := make(map[string]bool, len(builtin))
	for k, v := range builtin {
		out[k] = v
	}
	return out
}
