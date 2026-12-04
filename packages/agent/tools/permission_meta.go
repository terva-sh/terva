package tools

import "terva.sh/terva/packages/core"

// Built-in tool permission metadata.
//
// Every first-party core.Tool in package tools declares its own static
// core.ToolPermissionMeta here (and scripting tools declare theirs in their
// terva_scripting build-tagged files). packages/agent/permissions reads this
// metadata through core.PermissionMetaOf instead of duplicating six parallel
// tool-name maps; permission_meta_test.go enforces that every core.Tool in
// this package implements core.ToolPermissionMetadata and appears in
// BuiltinTools.

// BuiltinTools returns zero-value instances of every non-build-tagged built-in
// core.Tool defined in package tools so permission policy builders can read
// their declared ToolPermissionMeta without hardcoding name tables.
func BuiltinTools() []core.Tool {
	return []core.Tool{
		// Core file & shell tools
		&ReadTool{},
		&WriteTool{},
		&EditTool{},
		&BashTool{},
		&GrepTool{},
		&GlobTool{},

		// Status, session inspection & local-data built-ins
		&StatusTool{},
		&SessionInspectTool{},
		&SessionSearchTool{},
		&SessionListTool{},
		&MemoryTool{},
		&ActivateToolsTool{},
		&DeliverResultTool{},
		&ShareFileTool{},
		&WatchersTool{},
		&AskUserTool{},

		// Worktree tools
		&WorktreeListTool{},
		&WorktreeCreateTool{},
		&WorktreeClaimTool{},
		&WorktreeReleaseTool{},
		&WorktreeRemoveTool{},

		// Git-ticket tools
		&TicketListTool{},
		&TicketSearchTool{},
		&TicketGetTool{},
		&TicketReadyTool{},
		&TicketCheckTool{},
		&TicketStoreTool{},
		&TicketCreateTool{},
		&TicketUpdateTool{},
		&TicketTransitionTool{},
		&TicketClaimTool{},
		&TicketCommentTool{},
		&TicketFixTool{},
		&TicketInitTool{},

		// Orchestration, chat, deliberation & advisor tools
		&SwarmSpawnTool{},
		&ChatSendImageTool{},
		&ChatSendFileTool{},
		&ActorSpawnTool{},
		&RaatiConveneTool{},
		&AdvisorTool{},

		// Talkoot tools
		&TalkootSendTool{},
		&TalkootHandoffTool{},
		&TalkootRosterTool{},
		&TalkootTeamsTool{},
		&TalkootTemplatesTool{},
		&TalkootDraftTool{},
		&TalkootNoteWriteTool{},
		&TalkootNoteReadTool{},
		&TalkootProposeTool{},
		&TalkootWorkspaceTool{},
		&TalkootWakeTool{},
		&TalkootRoutineTool{},

		// First-party tools deliberately kept OUTSIDE the trusted builtin set
		// (workspace mode prompts for them as foreign; watch is also personal).
		&GenerateImageTool{},
		&RestartTool{},
		&ArmRestartTool{},
		&WatchTool{},
	}
}

// --- Core file & shell tools ---

// PermissionMeta classifies read as a side-effect-free local read.
func (*ReadTool) PermissionMeta() core.ToolPermissionMeta {
	return core.ToolPermissionMeta{ReadOnly: true, Builtin: true}
}

// PermissionMeta classifies write as a trusted file editor (auto-allowed in
// auto-edit and workspace; refused in plan).
func (*WriteTool) PermissionMeta() core.ToolPermissionMeta {
	return core.ToolPermissionMeta{Builtin: true, Edit: true}
}

// PermissionMeta classifies edit as a trusted file editor (auto-allowed in
// auto-edit and workspace; refused in plan).
func (*EditTool) PermissionMeta() core.ToolPermissionMeta {
	return core.ToolPermissionMeta{Builtin: true, Edit: true}
}

// PermissionMeta classifies bash as a trusted built-in with side effects.
func (*BashTool) PermissionMeta() core.ToolPermissionMeta {
	return core.ToolPermissionMeta{Builtin: true}
}

// PermissionMeta classifies grep as a side-effect-free local read.
func (*GrepTool) PermissionMeta() core.ToolPermissionMeta {
	return core.ToolPermissionMeta{ReadOnly: true, Builtin: true}
}

// PermissionMeta classifies glob as a side-effect-free local read.
func (*GlobTool) PermissionMeta() core.ToolPermissionMeta {
	return core.ToolPermissionMeta{ReadOnly: true, Builtin: true}
}

// --- Status, session inspection & local-data built-ins ---

// PermissionMeta classifies terva_status as a side-effect-free local read.
func (*StatusTool) PermissionMeta() core.ToolPermissionMeta {
	return core.ToolPermissionMeta{ReadOnly: true, Builtin: true}
}

// PermissionMeta classifies session_inspect as a side-effect-free local read.
func (*SessionInspectTool) PermissionMeta() core.ToolPermissionMeta {
	return core.ToolPermissionMeta{ReadOnly: true, Builtin: true}
}

// PermissionMeta classifies session_search as a side-effect-free local read
// over this project's own transcripts.
func (*SessionSearchTool) PermissionMeta() core.ToolPermissionMeta {
	return core.ToolPermissionMeta{ReadOnly: true, Builtin: true}
}

// PermissionMeta classifies session_list as a side-effect-free local read over
// terva's own session store.
func (*SessionListTool) PermissionMeta() core.ToolPermissionMeta {
	return core.ToolPermissionMeta{ReadOnly: true, Builtin: true}
}

// PermissionMeta classifies memory as read-only-equivalent (AuthorityLocalData:
// writes only terva's own durable memory files under $TERVA_HOME, never the
// workspace, so it auto-admits and stays available in plan mode).
func (*MemoryTool) PermissionMeta() core.ToolPermissionMeta {
	return core.ToolPermissionMeta{ReadOnly: true, Builtin: true}
}

// PermissionMeta classifies activate_tools as read-only: it changes only tool
// advertisement visibility, never authority.
func (*ActivateToolsTool) PermissionMeta() core.ToolPermissionMeta {
	return core.ToolPermissionMeta{ReadOnly: true, Builtin: true}
}

// PermissionMeta classifies deliver_result as read-only-equivalent
// (AuthorityLocalData: writes only swarm state under $TERVA_HOME, keeping it
// available to plan-mode reviewers).
func (*DeliverResultTool) PermissionMeta() core.ToolPermissionMeta {
	return core.ToolPermissionMeta{ReadOnly: true, Builtin: true}
}

// PermissionMeta classifies share_file as read-only-equivalent
// (AuthorityLocalData: copies already-readable files into terva's share dir
// under $TERVA_HOME, never mutating the workspace).
func (*ShareFileTool) PermissionMeta() core.ToolPermissionMeta {
	return core.ToolPermissionMeta{ReadOnly: true, Builtin: true}
}

// PermissionMeta classifies watchers as read-only-equivalent: listing and
// cancelling this session's own watchers only removes authority and touches
// only $TERVA_HOME.
func (*WatchersTool) PermissionMeta() core.ToolPermissionMeta {
	return core.ToolPermissionMeta{ReadOnly: true, Builtin: true}
}

// PermissionMeta classifies ask_user_question as interactive
// (permission.AuthUserInteraction): permitted in every mode, plan included,
// without prompting.
func (*AskUserTool) PermissionMeta() core.ToolPermissionMeta {
	return core.ToolPermissionMeta{Builtin: true, Interactive: true}
}

// --- Worktree tools ---

// PermissionMeta classifies worktree_list as a read-only pre-decision call.
func (*WorktreeListTool) PermissionMeta() core.ToolPermissionMeta {
	return core.ToolPermissionMeta{ReadOnly: true, Builtin: true}
}

// PermissionMeta classifies worktree_create as a mutating built-in.
func (*WorktreeCreateTool) PermissionMeta() core.ToolPermissionMeta {
	return core.ToolPermissionMeta{Builtin: true}
}

// PermissionMeta classifies worktree_claim as a mutating built-in.
func (*WorktreeClaimTool) PermissionMeta() core.ToolPermissionMeta {
	return core.ToolPermissionMeta{Builtin: true}
}

// PermissionMeta classifies worktree_release as a mutating built-in.
func (*WorktreeReleaseTool) PermissionMeta() core.ToolPermissionMeta {
	return core.ToolPermissionMeta{Builtin: true}
}

// PermissionMeta classifies worktree_remove as a mutating built-in.
func (*WorktreeRemoveTool) PermissionMeta() core.ToolPermissionMeta {
	return core.ToolPermissionMeta{Builtin: true}
}

// --- Git-ticket tools ---

// PermissionMeta classifies ticket_list as a read-only built-in.
func (*TicketListTool) PermissionMeta() core.ToolPermissionMeta {
	return core.ToolPermissionMeta{ReadOnly: true, Builtin: true}
}

// PermissionMeta classifies ticket_search as a read-only built-in.
func (*TicketSearchTool) PermissionMeta() core.ToolPermissionMeta {
	return core.ToolPermissionMeta{ReadOnly: true, Builtin: true}
}

// PermissionMeta classifies ticket_get as a read-only built-in.
func (*TicketGetTool) PermissionMeta() core.ToolPermissionMeta {
	return core.ToolPermissionMeta{ReadOnly: true, Builtin: true}
}

// PermissionMeta classifies ticket_ready as a read-only built-in.
func (*TicketReadyTool) PermissionMeta() core.ToolPermissionMeta {
	return core.ToolPermissionMeta{ReadOnly: true, Builtin: true}
}

// PermissionMeta classifies ticket_check as a read-only built-in.
func (*TicketCheckTool) PermissionMeta() core.ToolPermissionMeta {
	return core.ToolPermissionMeta{ReadOnly: true, Builtin: true}
}

// PermissionMeta classifies ticket_store as read-only: selecting among
// user-configured ticket stores grants no authority of its own, and each write
// to the selected store still faces its own gate.
func (*TicketStoreTool) PermissionMeta() core.ToolPermissionMeta {
	return core.ToolPermissionMeta{ReadOnly: true, Builtin: true}
}

// PermissionMeta classifies ticket_create as a mutating built-in (writes into
// the repository's .tickets store).
func (*TicketCreateTool) PermissionMeta() core.ToolPermissionMeta {
	return core.ToolPermissionMeta{Builtin: true}
}

// PermissionMeta classifies ticket_update as a mutating built-in.
func (*TicketUpdateTool) PermissionMeta() core.ToolPermissionMeta {
	return core.ToolPermissionMeta{Builtin: true}
}

// PermissionMeta classifies ticket_transition as a mutating built-in.
func (*TicketTransitionTool) PermissionMeta() core.ToolPermissionMeta {
	return core.ToolPermissionMeta{Builtin: true}
}

// PermissionMeta classifies ticket_claim as a mutating built-in.
func (*TicketClaimTool) PermissionMeta() core.ToolPermissionMeta {
	return core.ToolPermissionMeta{Builtin: true}
}

// PermissionMeta classifies ticket_comment as a mutating built-in.
func (*TicketCommentTool) PermissionMeta() core.ToolPermissionMeta {
	return core.ToolPermissionMeta{Builtin: true}
}

// PermissionMeta classifies ticket_fix as a mutating built-in: unlike
// ticket_check, it moves and rewrites files in the repository's ticket store.
func (*TicketFixTool) PermissionMeta() core.ToolPermissionMeta {
	return core.ToolPermissionMeta{Builtin: true}
}

// PermissionMeta classifies ticket_init as a mutating built-in: it creates
// .tickets/, .gitattributes, and AGENTS.md in the user's repository.
func (*TicketInitTool) PermissionMeta() core.ToolPermissionMeta {
	return core.ToolPermissionMeta{Builtin: true}
}

// --- Orchestration, chat, deliberation & advisor tools ---

// PermissionMeta classifies swarm_spawn as a trusted built-in with side effects.
func (*SwarmSpawnTool) PermissionMeta() core.ToolPermissionMeta {
	return core.ToolPermissionMeta{Builtin: true}
}

// PermissionMeta classifies chat_send_image as a trusted built-in.
func (*ChatSendImageTool) PermissionMeta() core.ToolPermissionMeta {
	return core.ToolPermissionMeta{Builtin: true}
}

// PermissionMeta classifies chat_send_file as a trusted built-in.
func (*ChatSendFileTool) PermissionMeta() core.ToolPermissionMeta {
	return core.ToolPermissionMeta{Builtin: true}
}

// PermissionMeta classifies actor_spawn as a trusted built-in.
func (*ActorSpawnTool) PermissionMeta() core.ToolPermissionMeta {
	return core.ToolPermissionMeta{Builtin: true}
}

// PermissionMeta classifies raati_convene as a trusted built-in.
func (*RaatiConveneTool) PermissionMeta() core.ToolPermissionMeta {
	return core.ToolPermissionMeta{Builtin: true}
}

// PermissionMeta classifies advisor as a trusted built-in kept in plan mode:
// it changes nothing in the workspace, and advisor.max_uses bounds its calls,
// while leaving ReadOnly false so ask/auto-edit still prompt for egress.
func (*AdvisorTool) PermissionMeta() core.ToolPermissionMeta {
	return core.ToolPermissionMeta{Builtin: true, PlanKeep: true}
}

// --- Talkoot tools ---

// PermissionMeta classifies talkoot_send as a trusted built-in kept in plan
// mode so a planning member can deliver envelopes (subject to deny/ask rules
// and router guards).
func (*TalkootSendTool) PermissionMeta() core.ToolPermissionMeta {
	return core.ToolPermissionMeta{Builtin: true, PlanKeep: true}
}

// PermissionMeta classifies talkoot_handoff as a trusted built-in kept in plan
// mode alongside talkoot_send.
func (*TalkootHandoffTool) PermissionMeta() core.ToolPermissionMeta {
	return core.ToolPermissionMeta{Builtin: true, PlanKeep: true}
}

// PermissionMeta classifies talkoot_roster as a read-only built-in.
func (*TalkootRosterTool) PermissionMeta() core.ToolPermissionMeta {
	return core.ToolPermissionMeta{ReadOnly: true, Builtin: true}
}

// PermissionMeta classifies the team-manager talkoot_roster variant identically
// to TalkootRosterTool.
func (*TalkootManagerRosterTool) PermissionMeta() core.ToolPermissionMeta {
	return core.ToolPermissionMeta{ReadOnly: true, Builtin: true}
}

// PermissionMeta classifies the recruiter talkoot_roster variant identically to
// TalkootRosterTool.
func (*TalkootRecruitRosterTool) PermissionMeta() core.ToolPermissionMeta {
	return core.ToolPermissionMeta{ReadOnly: true, Builtin: true}
}

// PermissionMeta classifies talkoot_teams as a read-only built-in.
func (*TalkootTeamsTool) PermissionMeta() core.ToolPermissionMeta {
	return core.ToolPermissionMeta{ReadOnly: true, Builtin: true}
}

// PermissionMeta classifies talkoot_templates as a read-only built-in.
func (*TalkootTemplatesTool) PermissionMeta() core.ToolPermissionMeta {
	return core.ToolPermissionMeta{ReadOnly: true, Builtin: true}
}

// PermissionMeta classifies talkoot_draft as a trusted built-in kept in plan
// mode: drafting writes only under $TERVA_HOME and creates no team until the
// user approves.
func (*TalkootDraftTool) PermissionMeta() core.ToolPermissionMeta {
	return core.ToolPermissionMeta{Builtin: true, PlanKeep: true}
}

// PermissionMeta classifies talkoot_note_write as read-only-equivalent
// (AuthorityLocalData: writes only the talkoot's notes under $TERVA_HOME and
// wakes nobody).
func (*TalkootNoteWriteTool) PermissionMeta() core.ToolPermissionMeta {
	return core.ToolPermissionMeta{ReadOnly: true, Builtin: true}
}

// PermissionMeta classifies talkoot_note_read as read-only-equivalent.
func (*TalkootNoteReadTool) PermissionMeta() core.ToolPermissionMeta {
	return core.ToolPermissionMeta{ReadOnly: true, Builtin: true}
}

// PermissionMeta classifies talkoot_propose as a trusted built-in kept in plan
// mode: only a person's approval applies the proposal.
func (*TalkootProposeTool) PermissionMeta() core.ToolPermissionMeta {
	return core.ToolPermissionMeta{Builtin: true, PlanKeep: true}
}

// PermissionMeta classifies the team-manager talkoot_propose variant identically
// to TalkootProposeTool.
func (*TalkootManagerProposeTool) PermissionMeta() core.ToolPermissionMeta {
	return core.ToolPermissionMeta{Builtin: true, PlanKeep: true}
}

// PermissionMeta classifies the recruiter talkoot_propose variant identically
// to TalkootProposeTool.
func (*TalkootRecruitProposeTool) PermissionMeta() core.ToolPermissionMeta {
	return core.ToolPermissionMeta{Builtin: true, PlanKeep: true}
}

// PermissionMeta classifies talkoot_workspace as a trusted built-in kept in
// plan mode so a workspace: either member in plan posture can enter its
// worktree.
func (*TalkootWorkspaceTool) PermissionMeta() core.ToolPermissionMeta {
	return core.ToolPermissionMeta{Builtin: true, PlanKeep: true}
}

// PermissionMeta classifies talkoot_wake as a trusted built-in kept in plan
// mode (bounded by talkoot_wakes caps and user rules).
func (*TalkootWakeTool) PermissionMeta() core.ToolPermissionMeta {
	return core.ToolPermissionMeta{Builtin: true, PlanKeep: true}
}

// PermissionMeta classifies the runner talkoot_wake variant identically to
// TalkootWakeTool.
func (*TalkootRunWakeTool) PermissionMeta() core.ToolPermissionMeta {
	return core.ToolPermissionMeta{Builtin: true, PlanKeep: true}
}

// PermissionMeta classifies talkoot_routine as a trusted built-in kept in plan
// mode: only a person's approval stores the routine.
func (*TalkootRoutineTool) PermissionMeta() core.ToolPermissionMeta {
	return core.ToolPermissionMeta{Builtin: true, PlanKeep: true}
}

// --- First-party tools deliberately outside the trusted builtin origin ---

// PermissionMeta deliberately leaves Builtin false on generate_image: model-
// initiated imagegen spend has no natural bound, so workspace mode prompts as
// foreign unless the user grants an explicit rule.
func (*GenerateImageTool) PermissionMeta() core.ToolPermissionMeta {
	return core.ToolPermissionMeta{}
}

// PermissionMeta deliberately leaves Builtin false on terva_restart:
// restarting the process always deserves a human speed bump.
func (*RestartTool) PermissionMeta() core.ToolPermissionMeta {
	return core.ToolPermissionMeta{}
}

// PermissionMeta deliberately leaves Builtin false on terva_arm_restart:
// arming a restart is the same act as terva_restart, delayed.
func (*ArmRestartTool) PermissionMeta() core.ToolPermissionMeta {
	return core.ToolPermissionMeta{}
}

// PermissionMeta deliberately leaves Builtin false and sets Personal true on
// watch (TKT-01M8JK186): a watcher runs a command on a timer and starts turns
// no person typed, so workspace mode asks as foreign, plan refuses it, and
// neither a session grant nor a classifier may answer for the person.
func (*WatchTool) PermissionMeta() core.ToolPermissionMeta {
	return core.ToolPermissionMeta{Personal: true}
}
