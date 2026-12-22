package ctrlproto

import (
	"strings"

	"terva.sh/terva/packages/core"

	"terva.sh/terva/packages/core/permission"
)

// Method names a command carried in a [KindCmd] frame. Names are grouped by
// method group; the group a method belongs to gates whether a peer may call it
// (see [Contract]).
type Method string

const (
	// --- conversation group ---

	MethodPrompt        Method = "prompt"         // params PromptParams
	MethodQueue         Method = "queue"          // params QueueParams
	MethodQueueSet      Method = "queue.set"      // params QueueSetParams (edit/cancel pending queue)
	MethodQueueSend     Method = "queue.send"     // params QueueSendParams (interrupt the turn with queued entries)
	MethodCancel        Method = "cancel"         // no params
	MethodCompact       Method = "compact"        // no params; summarize+replace the transcript
	MethodClear         Method = "clear"          // no params; wipe the transcript (no summary)
	MethodMessageEdit   Method = "message.edit"   // params MessageEditParams; edit a message in place
	MethodMessageDelete Method = "message.delete" // params MessageDeleteParams; remove a message
	MethodTurnSwipe     Method = "turn.swipe"     // params TurnSwipeParams; switch the tail span's active variant
	MethodTurnRetry     Method = "turn.retry"     // params TurnRetryParams; regenerate the last response, keeping the old
	MethodTurnContinue  Method = "turn.continue"  // params TurnContinueParams; extend the trailing assistant (optional ContinueController)
	MethodTurnResume    Method = "turn.resume"    // params TurnResumeParams; run the loop again on a turn that died without a reply
	MethodApprove       Method = "approve"        // params ApproveParams
	MethodAnswer        Method = "answer"         // params AnswerParams
	MethodSubscribe     Method = "subscribe"      // no params; streams events for the frame's sess
	MethodUnsubscribe   Method = "unsubscribe"    // no params

	// --- session group ---

	MethodSessionsList  Method = "sessions.list"   // result SessionsResult
	MethodSessionCreate Method = "sessions.create" // params CreateOpts, result SessionResult
	MethodSessionResume Method = "sessions.resume" // result SessionResult (sess in frame)
	MethodSessionFork   Method = "sessions.fork"   // params SessionForkParams, result SessionResult (parent sess in frame)
	MethodSessionRename Method = "sessions.rename" // params RenameParams (sess in frame)
	// MethodSessionGenerateTitle regenerates sess's title from its transcript
	// with a one-shot model call — the on-demand sibling of the automatic
	// auto_title pass, and the backfill for old untitled sessions. BLOCKS on
	// the model (same synchronous posture as compact). An explicit request
	// overwrites whatever title exists, manual renames included.
	MethodSessionGenerateTitle Method = "sessions.generate_title" // result GenerateTitleResult (sess in frame)
	MethodSessionDelete        Method = "sessions.delete"         // no params (sess in frame)
	// MethodSessionArchive compresses sess's transcript into the directory's
	// archive: it leaves every listing without leaving the disk. The middle
	// verb between keeping a session in the picker forever and deleting it.
	MethodSessionArchive      Method = "sessions.archive"       // result ArchivedSessionInfo (sess in frame)
	MethodSessionsArchived    Method = "sessions.archived"      // result ArchivedSessionsResult; read-only
	MethodSessionRestore      Method = "sessions.restore"       // params RestoreSessionParams, result SessionInfo
	MethodSessionDiscardDraft Method = "sessions.discard_draft" // no params (sess in frame); served by an optional DraftController
	// MethodSessionState reads sess's state sidecar — durable per-session CLIENT
	// state, kept beside the transcript. Read-only, and whole-document: a front
	// end asks once on bind and gets every tenant it knows about.
	MethodSessionState Method = "sessions.state" // result SessionStateResult (sess in frame); served by an optional SessionStateController
	// MethodSessionSetComposer writes ONE tenant of that sidecar, the composer
	// draft. Tenant-scoped rather than whole-document on purpose; see
	// session_state.go for why there is no sessions.set_state.
	MethodSessionSetComposer Method = "sessions.set_composer" // params ComposerDraft (sess in frame)
	MethodUsageGet           Method = "usage.get"             // result UsageResult (sess in frame)
	// MethodStatusGet runs sess's terva_status tool with no model call and
	// returns its text and its details. Read-only. See status.go.
	MethodStatusGet     Method = "status.get"        // result StatusResult (sess in frame); served by an optional StatusController
	MethodUsageSnapshot Method = "usage.snapshot"    // params UsageSnapshotParams, result UsageSnapshotResult (sess in frame)
	MethodResetsList    Method = "usage.resets.list" // result ResetsListResult (sess in frame); read-only
	MethodContextGet    Method = "context.get"       // result ContextResult (sess in frame)
	MethodContextNode   Method = "context.node"      // params ContextNodeParams, result ContextNodeResult (sess in frame)
	MethodSurfacesList  Method = "surfaces.list"     // result SurfacesResult (sess in frame)
	MethodSurfaceGet    Method = "surface.get"       // params SurfaceGetParams, result SurfaceResult
	MethodSurfaceAction Method = "surface.action"    // params SurfaceActionParams (sess in frame)
	MethodToolsDisplay  Method = "tools.display"     // result ToolsDisplayResult (sess in frame); read-only
	MethodI18nCatalog   Method = "i18n.catalog"      // params I18nCatalogParams, result I18nCatalogResult (session-independent)
	MethodFilesList     Method = "files.list"        // params FilesListParams, result FilesListResult (session-independent)

	// The workflow dashboard (optional; served only by a WorkflowsController).
	// Read-only and session-independent: a run is a workspace artifact, not a
	// session, and observing one needs no authority — which is why these sit
	// here rather than in the control group. See workflows.go.
	MethodWorkflowsList Method = "workflows.list" // result WorkflowRunsResult; read-only
	MethodWorkflowsGet  Method = "workflows.get"  // params WorkflowGetParams, result WorkflowRunView; read-only

	// The daemon's timers (optional; served only by a TimersController).
	// Read-only: an owner inside the daemon sets and cancels its timers, and
	// this shows a person what the daemon will do by itself. See timers.go.
	MethodTimersList Method = "timers.list" // result TimersResult; read-only

	// A session's goal (optional; served only by a GoalController). Start and
	// resume spend as a prompt does, because each queues a turn. See goal.go.
	MethodGoalStart  Method = "goal.start"  // params GoalStartParams, result GoalResult
	MethodGoalStop   Method = "goal.stop"   // no params, result GoalResult
	MethodGoalResume Method = "goal.resume" // no params, result GoalResult
	MethodGoalGet    Method = "goal.get"    // no params, result GoalResult; read-only

	// The files this session's agent handed to the user with share_file
	// (optional; served only by a SharedFilesController). Read-only, and in the
	// session group because a share is scoped to the conversation that produced
	// it. See shared.go.
	MethodSharedList  Method = "shared.list"  // result SharedFilesResult (sess in frame); read-only
	MethodSharedFetch Method = "shared.fetch" // params SharedFileRef, result SharedFileContent (sess in frame); read-only

	// MethodConversationReveal returns the turns a compaction checkpoint
	// summarized away. They are not gone: a compaction row is an append-only
	// checkpoint the loader honors, never a rewrite of the rows above it, so the
	// superseded messages are still in the session file. This reads them back so
	// a client can keep them in the scrollback above the compaction divider —
	// dimmed, out of context, but READABLE — instead of the conversation simply
	// appearing to have lost its history. See docs/proposals/scrollback-history.md.
	//
	// The span it returns EXCLUDES the tail the checkpoint kept verbatim, so it
	// cannot overlap the live transcript: a client prepends it and is done. No
	// dedup, no reordering, no identity reconciliation. That property is what
	// keeps this cheap, and it is pinned by a test.
	//
	// In the SESSION group, not the conversation group, for the reason
	// MethodAuthProviders gives: it grants no authority. It hands back the same
	// transcript a subscriber already streams, only older. Every verb in the
	// conversation group MUTATES a turn; this one reads.
	//
	// Requires a persisted session (an ephemeral one has no file to read):
	// CodeNotFound, which the client renders as "earlier turns unavailable"
	// rather than an error.
	MethodConversationReveal Method = "conversation.reveal" // params RevealParams, result RevealResult (sess in frame)

	// MethodConversationHistory pages BACKWARD through the live transcript — the
	// part a windowed snapshot did not carry (see FeatureHistoryWindow).
	//
	// Distinct from conversation.reveal, and the distinction is the whole shape of
	// this system: history walks within the transcript the model still has, served
	// from memory; reveal goes BEHIND a compaction, to turns the model no longer has,
	// served from the session file. A client scrolling up uses history until Base
	// reaches 0, then finds the compaction divider and uses reveal.
	//
	// Refuses a stale epoch (CodeConflict) rather than serving indexes into a
	// transcript that has since been replaced — which, silently, would hand back
	// somebody else's messages.
	MethodConversationHistory Method = "conversation.history" // params HistoryParams, result HistoryResult (sess in frame)

	// MethodAuthProviders reports the workspace's MODEL-PROVIDER credential
	// state: who terva can log into, who it is logged into, and how. Read-only
	// and session-independent; it reveals state, never material (see
	// ProvidersView — nothing it returns is a secret).
	//
	// It sits in the SESSION group, not the control group, because it grants no
	// authority: a client that can read your transcripts already learns which
	// provider you use from the first usage event. The verbs that CHANGE a
	// credential are the separate, higher-authority auth group declared below,
	// which a daemon advertises only when it will serve a login — see
	// docs/proposals/archive/web-provider-login.md.
	MethodAuthProviders Method = "auth.providers" // result ProvidersView (session-independent)

	// --- auth group (optional; advertised only when the daemon will serve a
	// login). These CHANGE the credential terva uses to reach a model provider,
	// which is why they are not in the session group with the read verb above.
	MethodAuthLoginStart  Method = "auth.login.start"  // params AuthLoginStartParams, result AuthFlowStep
	MethodAuthLoginSubmit Method = "auth.login.submit" // params AuthLoginSubmitParams; carries the secret
	MethodAuthLoginCancel Method = "auth.login.cancel" // params AuthFlowRef
	MethodAuthLogout      Method = "auth.logout"       // params AuthLogoutParams
	// MethodAuthEndpointRemove forgets a named openai-compatible endpoint. In the
	// auth group, not the session one: defining or forgetting a backend the agent
	// will talk to is at least as privileged as holding its key.
	MethodAuthEndpointRemove Method = "auth.endpoint.remove" // params AuthEndpointRemoveParams

	// --- secrets group (optional; advertised only when the daemon will serve it).
	// The AT-REST posture and the store's authorization model. Nothing here
	// returns a secret value, and rotation is not on this wire at all — see
	// secrets.go for why.
	MethodSecretsStatus Method = "secrets.status" // result SecretsStatus
	MethodSecretsList   Method = "secrets.list"   // result SecretsListResult (names, never values)
	MethodSecretsGrant  Method = "secrets.grant"  // params SecretsGrantParams
	MethodSecretsRevoke Method = "secrets.revoke" // params SecretsRevokeParams
	MethodSecretsForget Method = "secrets.forget" // params SecretsForgetParams, result SecretsForgetResult

	// Per-model overrides (models.json): context window, max tokens, temperature.
	// In the control group — they change what the running agent talks to, and a
	// base URL among them points it at a different machine entirely.
	MethodModelParams      Method = "models.params"       // params ModelParamsParams, result ModelParamsView
	MethodModelParamsSet   Method = "models.params.set"   // params ModelParamsSetParams
	MethodModelParamsReset Method = "models.params.reset" // params ModelParamsParams
	// Creates a models.json entry for a model no lower layer knows about, so a
	// user can reach one the catalog has not shipped yet. Separate from
	// models.params.set because that method refuses an id it cannot resolve, and
	// that refusal is what stops an edit landing on the wrong provider's copy of
	// a shared id. This method carries the opposite guard instead.
	MethodModelAdd Method = "models.add" // params ModelAddParams
	// Asks a provider for its model list now, and replaces what the catalog
	// holds for it. The control group, like models.add: it changes what every
	// picker offers. It reaches a list endpoint and no model, so it spends
	// nothing.
	MethodModelsRefresh Method = "models.refresh" // params ModelsRefreshParams, result ModelsRefreshResult

	// The swarm tier ladder for one provider (config.json `swarm_tiers`): which
	// model a sub-agent gets for tier weak / medium / strong, and how hard it
	// thinks. Same group and the same reason as models.params — a rung decides
	// what a spawned sub-agent talks to, and a raati gate is trusted on the
	// strength of the rung it names.
	MethodModelTiers      Method = "models.tiers"       // params ModelTiersParams, result ModelTiersView
	MethodModelTiersSet   Method = "models.tiers.set"   // params ModelTiersSetParams
	MethodModelTiersReset Method = "models.tiers.reset" // params ModelTiersResetParams

	// Side chat: an ephemeral, tool-less completion against a FROZEN snapshot of
	// a session, leaving no trace in its transcript. Backs the /btw overlay.
	MethodSideChatOpen  Method = "sidechat.open"  // result SideChatOpenResult (sess in frame)
	MethodSideChatAsk   Method = "sidechat.ask"   // params SideChatAskParams, result SideChatAskResult
	MethodSideChatClose Method = "sidechat.close" // params SideChatCloseParams

	// Suggest a reply (optional; served only by a SuggestController). Drafts the
	// player's next message from the session transcript + user persona; a composer
	// aid that never writes the transcript. Session rides the frame's sess.
	MethodSuggestReply Method = "suggest.reply" // params SuggestParams, result SuggestResult (sess in frame)

	// Suggest the user's next line (optional; served only by a
	// NextStepController). One ephemeral completion on the session's own
	// prefix, offered as ghost text while the user is idle; records nothing.
	// No params — the session rides the frame's sess.
	MethodSuggestNextStep Method = "suggest.next_step" // result NextStepResult (sess in frame)

	// --- control group ---

	MethodModelsList    Method = "models.list"     // result ModelsResult
	MethodModelSwitch   Method = "models.switch"   // params ModelSwitchParams (sess in frame)
	MethodModelFavorite Method = "models.favorite" // params FavoriteParams
	// MethodModelHide hides a model from the pickers, or brings it back.
	//
	// The counterpart to MethodModelFavorite, and needed for the same catalogue
	// that made favourites necessary: pinning six models does nothing about the
	// three hundred you still scroll past. Favourites raise a few; this lowers
	// the rest.
	MethodModelHide Method = "models.hide" // params HideParams
	// MethodModelSetDefault persists a model as the default for NEW sessions.
	// Distinct from MethodModelSwitch, which changes one live session and
	// touches no config: this writes to disk and outlives the daemon, which is
	// why it sits in the control group rather than the session one.
	MethodModelSetDefault Method = "models.set_default" // params SetDefaultParams
	// MethodSessionReasoning sets ONE session's thinking depth. It stands to the
	// settings "reasoning" control exactly as MethodModelSwitch stands to
	// MethodModelSetDefault: this changes a single live session and writes no
	// config, while the settings control moves the default every session
	// inherits and leaves an overridden one alone.
	MethodSessionReasoning Method = "models.reasoning" // params ReasoningSetParams (sess in frame)
	MethodTrust            Method = "control.trust"    // params TrustParams; grant Workspace Trust to cwd
	MethodUntrust          Method = "control.untrust"  // no params; revoke Workspace Trust for cwd
	MethodSandboxJail      Method = "control.jail"     // params SandboxJailParams, result SandboxJailResult; confine tools to workspace roots
	MethodSandboxUnjail    Method = "control.unjail"   // params SandboxUnjailParams, result SandboxUnjailResult; lift workspace sandbox
	MethodRestart          Method = "control.restart"  // no params; re-execs the daemon (Tier-1 self-restart)
	// Session skills inspection & reload (optional; served by a SkillsController).
	MethodSkillsList         Method = "skills.list"          // result SkillsListResult (sess in frame)
	MethodSkillsReload       Method = "skills.reload"        // result SkillsReloadResult (sess in frame)
	MethodSkillsReloadPrompt Method = "skills.reload_prompt" // result SkillsReloadPromptResult (sess in frame)
	// Extension and MCP stderr log tail (optional; served by a LogTailController).
	MethodLogsTail Method = "logs.tail" // params LogsTailParams, result LogsTailResult
	// Interactive extension command invocation and reload (optional; served by an ExtensionsHostController).
	MethodExtensionsInvoke Method = "extensions.invoke" // params ExtInvokeParams, result ExtInvokeResult (sess in frame)
	MethodExtensionsReload Method = "extensions.reload" // result ExtReloadResult (sess in frame)
	// MethodResetsConsume redeems a usage-reset credit — irreversible and spends
	// a scarce provider grant, so it sits in the control group (categorically
	// higher authority than the read-only usage.resets.list in the session
	// group). The host still requires explicit user confirmation before calling.
	MethodResetsConsume Method = "usage.resets.consume" // params ResetConsumeParams, result ResetConsumeResult (sess in frame)

	// The character-card library (optional; served only by a CardsController).
	// In the control group: a card is workspace-wide state that outlives any one
	// session, like the model defaults above.
	MethodCardsList      Method = "cards.list"      // result CardsListResult
	MethodCardsGet       Method = "cards.get"       // params CardGetParams, result CardView
	MethodCardsImport    Method = "cards.import"    // params CardImportParams, result CardView
	MethodCardsEdit      Method = "cards.edit"      // params CardEditParams, result CardView
	MethodCardsDuplicate Method = "cards.duplicate" // params CardDuplicateParams, result CardView
	MethodCardsDelete    Method = "cards.delete"    // params CardDeleteParams
	MethodCardsExport    Method = "cards.export"    // params CardExportParams, result CardExport
	MethodCardsLint      Method = "cards.lint"      // params CardLintParams, result CardLintResult
	MethodCardsFavorite  Method = "cards.favorite"  // params CardFavoriteParams
	MethodCardsHistory   Method = "cards.history"   // params CardHistoryParams, result CardHistoryResult
	MethodCardsRestore   Method = "cards.restore"   // params CardRestoreParams, result CardView
	MethodCardsRevision  Method = "cards.revision"  // params CardRevisionParams, result CardRevisionView

	// The LLM card doctor (optional; served only by a DoctorController). Reads a
	// card + its deterministic lint and proposes structured per-field edits.
	MethodCardsDoctor  Method = "cards.doctor"  // params DoctorParams, result DoctorResult
	MethodWorldsDoctor Method = "worlds.doctor" // params WorldDoctorParams, result WorldDoctorResult (sess in frame)

	// MethodSessionsDoctor runs the session doctor (Dramaturgi) over a live
	// immersive session — typed proposals in the card doctor's negotiation
	// shape. Session in the frame, like suggest.
	MethodSessionsDoctor Method = "sessions.doctor" // params SessionDoctorParams, result SessionDoctorResult (sess in frame)

	// MethodSessionsNextScene starts the next scene of a played session (SD5):
	// propose drafts the recap + cold open, commit creates the scene carrying
	// this session's live World state. Session in the frame.
	MethodSessionsNextScene Method = "sessions.next_scene" // params NextSceneParams, result NextSceneResult (sess in frame)

	// MethodSessionsRealize turns a cartographer conversation into a playable
	// world (creator C3): propose extracts the structure with a Kartoittaja
	// call, commit seeds a play session from it. Session in the frame.
	MethodSessionsRealize Method = "sessions.realize" // params RealizeParams, result RealizeResult (sess in frame)

	// MethodSessionsExport serializes a session for something outside terva.
	//
	// Deliberately ONE verb with a format discriminator rather than a verb per
	// format, matching cards.export: "markdown" renders the played scene as a
	// readable story, "tervasession" is the lossless raw-JSONL round-trip
	// docs/proposals/archive/tui-ctrlproto-parity.md reserved this name for.
	// Those are different audiences for the same act, not different acts.
	MethodSessionsExport Method = "sessions.export" // params SessionExportParams, result SessionExport (sess in frame)

	// The persona library (optional; served only by a PersonasController). In the
	// control group with cards; create/edit are trusted-tier (gated in the
	// workspace), so they change what the running agent IS, like the model
	// defaults and per-model overrides above.
	MethodPersonasList   Method = "personas.list"   // result PersonasListResult
	MethodPersonasGet    Method = "personas.get"    // params PersonaGetParams, result PersonaView
	MethodPersonasCreate Method = "personas.create" // params PersonaWriteParams, result PersonaView
	MethodPersonasEdit   Method = "personas.edit"   // params PersonaEditParams, result PersonaView
	MethodPersonasDelete Method = "personas.delete" // params PersonaDeleteParams

	// Scene backdrops (optional; served only by a BackgroundsController). The
	// store is global like cards; bind is per-session (sess in frame).
	MethodBackgroundsList    Method = "backgrounds.list"     // result BackgroundsListResult
	MethodBackgroundsImport  Method = "backgrounds.import"   // params BackgroundImportParams, result BackgroundView
	MethodBackgroundsDelete  Method = "backgrounds.delete"   // params BackgroundDeleteParams
	MethodBackgroundBind     Method = "backgrounds.bind"     // params BackgroundBindParams (sess in frame)
	MethodBackgroundGenerate Method = "backgrounds.generate" // params BackgroundGenerateParams, result BackgroundView (sess in frame)

	// The author's note (optional; served only by a NoteController). Per-session
	// steering injected into the uncached tail — set live, no cache bust.
	MethodNoteSet Method = "note.set" // params NoteSetParams (sess in frame)

	// A "!" shell escape's result (optional; served only by a
	// ShellResultController). The client ran the command; this offers its output
	// to the session's next request. Rides the uncached tail and is spent once.
	MethodShellResult Method = "shell.result" // params ShellResultParams (sess in frame)

	// The user persona (optional; served only by a UserController). Binds who the
	// user is in the story — the description rides the free tail, the name rebuilds
	// the cached prefix.
	MethodUserBind Method = "user.bind" // params UserBindParams (sess in frame)

	// Saved user personas (optional; served only by a UserPersonasController). The
	// reusable user identities a chat can pre-fill or swap between.
	MethodUserPersonasList      Method = "userpersonas.list"        // result UserPersonasListResult
	MethodUserPersonaSave       Method = "userpersonas.save"        // params UserPersonaView, result UserPersonaView
	MethodUserPersonaDelete     Method = "userpersonas.delete"      // params UserPersonaRef
	MethodUserPersonaSetDefault Method = "userpersonas.set_default" // params UserPersonaRef
	// userpersonas.set_line_length sets the room for a Suggest draft of the
	// player's own line.
	MethodUserLineLengthSet Method = "userpersonas.set_line_length" // params UserLineLengthSetParams

	// The play cast (optional; served only by a CastController). Edit a play
	// session's ensemble mid-scene; each change rebuilds the actor_spawn tool.
	MethodCastAdd    Method = "cast.add"    // params CastMemberParams (sess in frame)
	MethodCastRemove Method = "cast.remove" // params CastMemberParams (sess in frame)
	MethodCastSpeak  Method = "cast.speak"  // params CastSpeakParams (sess in frame); runs a turn

	// World lore (optional; served only by a WorldController). Session-scoped
	// shared lore (Worlds L1) — like the author's note it rides the uncached
	// per-turn tail, edited live with no cache bust. State reads ride
	// SessionInfo.WorldLore.
	MethodWorldLorePut    Method = "world.lore.put"    // params WorldLorePutParams (sess in frame)
	MethodWorldLoreDelete Method = "world.lore.delete" // params WorldLoreDeleteParams (sess in frame)
	// World settings (W3): today, the meta-narrator coordination mode. State
	// reads ride SessionInfo.Coordination.
	MethodWorldSet Method = "world.set" // params WorldSetParams (sess in frame)
	// Saved Worlds (W5): list the library, promote/update a session's World
	// into it, remove one. Membership reads ride SessionInfo.World. W5b adds
	// sessionless metadata edits (rename/description/cover) and the bundle
	// verbs — export a World with its cards embedded, import one elsewhere.
	MethodWorldsList              Method = "worlds.list"                // result WorldsListResult
	MethodWorldsSave              Method = "worlds.save"                // params WorldSaveParams, result WorldView (sess in frame)
	MethodWorldsDelete            Method = "worlds.delete"              // params WorldDeleteParams
	MethodWorldsUpdate            Method = "worlds.update"              // params WorldUpdateParams, result WorldView
	MethodWorldsSetCharacterModel Method = "worlds.set_character_model" // params WorldSetCharacterModelParams, result WorldView
	MethodWorldsSetModel          Method = "worlds.set_model"           // params WorldSetModelParams, result WorldView
	MethodWorldsExport            Method = "worlds.export"              // params WorldExportParams, result WorldExport
	MethodWorldsImport            Method = "worlds.import"              // params WorldImportParams, result WorldView
	// Saved-World CONTENT, sessionless (WS-1) — the roster, lorebook, and
	// coordination a saved World carries, editable without opening a scene in
	// it. The naming carries the scope: `world.*` writes the session's working
	// copy, `worlds.*` writes the saved World by id.
	MethodWorldsLorePut         Method = "worlds.lore.put"         // params WorldsLorePutParams, result WorldView
	MethodWorldsLoreDelete      Method = "worlds.lore.delete"      // params WorldsLoreDeleteParams, result WorldView
	MethodWorldsSet             Method = "worlds.set"              // params WorldsSetParams, result WorldView
	MethodWorldsAddCharacter    Method = "worlds.add_character"    // params WorldsAddCharacterParams, result WorldView
	MethodWorldsRemoveCharacter Method = "worlds.remove_character" // params WorldsRemoveCharacterParams, result WorldView
	// A roster character's card edited WITHOUT the change escaping the World:
	// the card is forked and the roster re-pointed, so the shared library card
	// other Worlds are playing is never rewritten.
	MethodWorldsEditCharacter   Method = "worlds.edit_character"   // params WorldsEditCharacterParams, result WorldsEditCharacterResult
	MethodWorldsCreateCharacter Method = "worlds.create_character" // params WorldsCreateCharacterParams, result WorldsCreateCharacterResult

	// Card groups (optional; served only by a CardGroupsController). A group is a
	// terva-owned membership bucket for browsing the card library — workspace-wide
	// state like the worlds above, and distinct from a card's embedded CCv2 tags.
	MethodCardGroupsList      Method = "cardgroups.list"        // result CardGroupsResult
	MethodCardGroupSave       Method = "cardgroups.save"        // params CardGroupSaveParams, result GroupView
	MethodCardGroupDelete     Method = "cardgroups.delete"      // params CardGroupDeleteParams
	MethodCardGroupSetMembers Method = "cardgroups.set_members" // params CardGroupSetMembersParams, result GroupView

	// Session groups (optional; served only by a SessionGroupsController). The
	// same membership bucket over session ids, shown on both the Stage library and
	// the control panel. Workspace-wide state, like the card groups above.
	MethodSessionGroupsList      Method = "sessiongroups.list"        // result SessionGroupsResult
	MethodSessionGroupSave       Method = "sessiongroups.save"        // params SessionGroupSaveParams, result GroupView
	MethodSessionGroupDelete     Method = "sessiongroups.delete"      // params SessionGroupDeleteParams
	MethodSessionGroupSetMembers Method = "sessiongroups.set_members" // params SessionGroupSetMembersParams, result GroupView

	// Per-card default model (optional; served only by a CardModelController). A
	// card's default is terva-owned metadata like a group — a seed for a session
	// started from the card, NOT stored on the card. models.default_for is the one
	// authority that resolves the effective default for any context (Card → World →
	// Workspace); cardmodel.set writes or clears a card's rung.
	MethodModelDefaultFor Method = "models.default_for" // params DefaultForParams, result DefaultForResult
	MethodCardModelSet    Method = "cardmodel.set"      // params CardModelSetParams
	// cardmodel.set_max_tokens writes or clears a card's output cap, leaving
	// its model alone.
	MethodCardMaxTokensSet Method = "cardmodel.set_max_tokens" // params CardMaxTokensSetParams
	// cardmodel.set_user_persona names the saved user persona a new chat with
	// the card opens as.
	MethodCardUserPersonaSet Method = "cardmodel.set_user_persona" // params CardUserPersonaSetParams
	// cardmodel.set_suggest_model pins the model Suggest drafts with in one
	// card's chats.
	MethodCardSuggestModelSet Method = "cardmodel.set_suggest_model" // params CardSuggestModelSetParams
	// models.set_suggest_default pins the Stage-wide Suggest model.
	MethodSuggestDefaultSet Method = "models.set_suggest_default" // params SuggestDefaultSetParams

	// Directed authorship (optional; served only by a DirectController). Posts an
	// approved character/narrator line INTO the transcript — the commit half of
	// Stage's suggest→review→post loop (Phase 6). Mutates the transcript (like an
	// edit), so it sits in the conversation group; the session rides the frame's
	// sess.
	MethodPostLine Method = "post.line" // params PostLineParams (sess in frame); appends an attributed message
	// MethodDirectTurn runs one turn steered by an out-of-character direction —
	// the "apply-as-direction" disposition (Phase 6b). Runs the model (a turn), so
	// it sits in the conversation group like a prompt.
	MethodDirectTurn Method = "direct.turn" // params DirectTurnParams (sess in frame); runs a steered turn
	// MethodTurnAdvance runs one turn on the transcript as it stands — Stage's
	// "▶ Advance". No params: the whole point is that nothing is injected. Runs the
	// model, so it sits in the conversation group like a prompt.
	MethodTurnAdvance Method = "turn.advance" // no params (sess in frame); runs a turn on the transcript as-is

	// Message-scoped variant cleanup (optional; served only by a VariantsController).
	MethodVariantsPrune Method = "variants.prune" // params VariantsPruneParams (sess in frame)
	MethodVariantsDrop  Method = "variants.drop"  // params VariantsDropParams (sess in frame)

	// --- replay group (optional; served only by a ReplayController) ---

	MethodReplayControl Method = "replay.control" // params ReplayControlParams, result ReplayStateResult (sess in frame)
	MethodReplayState   Method = "replay.state"   // result ReplayStateResult (sess in frame)

	// --- talkoot group (optional; served only by a TalkootController) ---
	//
	// Session-independent: a talkoot is a team of sessions, not one of them, so
	// its id travels in params. The read verbs need CapRead. The rest also need
	// CapSteer (capability.go). See talkoot.go.

	MethodTalkootList      Method = "talkoot.list"      // result TalkootListResult; read-only
	MethodTalkootGet       Method = "talkoot.get"       // params TalkootRef, result TalkootView; read-only
	MethodTalkootRoom      Method = "talkoot.room"      // params TalkootRoomParams, result TalkootRoomPage; read-only
	MethodTalkootInbox     Method = "talkoot.inbox"     // params TalkootRef, result TalkootInboxResult; read-only
	MethodTalkootTrace     Method = "talkoot.trace"     // params TalkootTraceParams, result TalkootTraceResult; read-only
	MethodTalkootProposals Method = "talkoot.proposals" // params TalkootProposalsParams, result TalkootProposalsResult; read-only
	MethodTalkootTemplates Method = "talkoot.templates" // result TalkootTemplatesResult; read-only
	MethodTalkootPreview   Method = "talkoot.preview"   // params TalkootPreviewParams, result TalkootPreview; read-only
	// talkoot.save_template writes a running team's roster to the user tier.
	MethodTalkootSaveTemplate Method = "talkoot.save_template" // params TalkootSaveTemplateParams, result TalkootTemplate
	MethodTalkootRef          Method = "talkoot.ref"           // params TalkootOpenRefParams, result TalkootRefText
	MethodTalkootNotes        Method = "talkoot.notes"         // params TalkootRef, result TalkootNotesResult; read-only
	MethodTalkootWorker       Method = "talkoot.worker"        // params TalkootWorkerParams, result TaskInfo
	MethodTalkootPropose      Method = "talkoot.propose"       // params TalkootProposeParams, result TalkootProposal
	MethodTalkootDecide       Method = "talkoot.decide"        // params TalkootDecideParams, result TalkootProposal
	MethodTalkootCreate       Method = "talkoot.create"        // params TalkootCreateParams, result TalkootView
	MethodTalkootUpdate       Method = "talkoot.update"        // params TalkootUpdateParams, result TalkootView
	MethodTalkootPost         Method = "talkoot.post"          // params TalkootPostParams, result TalkootEnvelope
	MethodTalkootPause        Method = "talkoot.pause"         // params TalkootPauseParams
	MethodTalkootRecruit      Method = "talkoot.recruit"       // params TalkootRecruitParams, result SessionResult
	MethodTalkootManager      Method = "talkoot.manager"       // no params, result SessionResult
	MethodTalkootDrafts       Method = "talkoot.drafts"        // no params, result TalkootDraftsResult; read-only
	MethodTalkootDiscard      Method = "talkoot.discard_draft" // params TalkootRef
	MethodTalkootResume       Method = "talkoot.resume"        // params TalkootResumeParams
	MethodTalkootKickoff      Method = "talkoot.kickoff"       // params TalkootKickoffParams, result TalkootKickoff
	// talkoot.wake_cancel cancels a wake that a member set for itself.
	MethodTalkootWakeCancel Method = "talkoot.wake_cancel" // params TalkootWakeCancelParams
	// talkoot.routine_set pauses, resumes, or deletes a routine.
	MethodTalkootRoutineSet Method = "talkoot.routine_set" // params TalkootRoutineSetParams, result TalkootRoutines

	// --- tenants group (served ONLY by the `terva serve` supervisor; see
	// [GroupTenants] and tenants.go — deliberately absent from the dispatch
	// table, so no WorkspaceService carrier can serve them) ---

	MethodTenantsList    Method = "tenants.list"    // result TenantsListResult
	MethodTenantsSuspend Method = "tenants.suspend" // params TenantRef; stops the environment and refuses to start it
	MethodTenantsResume  Method = "tenants.resume"  // params TenantRef; lets it start again
)

// Group returns the method group m belongs to, or "" if unknown.
func (m Method) Group() Group {
	switch m {
	case MethodPrompt, MethodQueue, MethodQueueSet, MethodQueueSend, MethodCancel, MethodCompact,
		MethodClear, MethodMessageEdit, MethodMessageDelete, MethodTurnSwipe, MethodTurnRetry, MethodTurnContinue, MethodTurnResume, MethodApprove, MethodAnswer,
		MethodPostLine, MethodDirectTurn, MethodTurnAdvance, MethodVariantsPrune, MethodVariantsDrop, MethodSubscribe, MethodUnsubscribe,
		MethodShellResult:
		return GroupConversation
	case MethodSessionsList, MethodSessionCreate, MethodSessionResume, MethodSessionFork,
		MethodSessionRename, MethodSessionGenerateTitle, MethodSessionDelete, MethodSessionDiscardDraft,
		MethodSessionState, MethodSessionSetComposer,
		MethodSessionArchive, MethodSessionsArchived, MethodSessionRestore, MethodUsageGet, MethodStatusGet, MethodUsageSnapshot, MethodResetsList, MethodContextGet,
		MethodContextNode, MethodSurfacesList, MethodSurfaceGet, MethodSurfaceAction, MethodToolsDisplay, MethodI18nCatalog,
		MethodFilesList, MethodAuthProviders, MethodConversationReveal, MethodConversationHistory,
		MethodSideChatOpen, MethodSideChatAsk, MethodSideChatClose, MethodSuggestReply, MethodSuggestNextStep, MethodSessionsDoctor,
		MethodSessionsNextScene, MethodSessionsRealize, MethodSessionsExport,
		MethodWorkflowsList, MethodWorkflowsGet,
		MethodTimersList,
		MethodGoalStart, MethodGoalStop, MethodGoalResume, MethodGoalGet,
		MethodSharedList, MethodSharedFetch:
		return GroupSession
	case MethodModelsList, MethodModelSwitch, MethodModelFavorite, MethodModelHide, MethodModelSetDefault, MethodSessionReasoning,
		MethodModelParams, MethodModelParamsSet, MethodModelParamsReset, MethodModelAdd, MethodModelsRefresh,
		MethodModelTiers, MethodModelTiersSet, MethodModelTiersReset,
		MethodTrust, MethodUntrust, MethodSandboxJail, MethodSandboxUnjail, MethodRestart, MethodResetsConsume,
		MethodSkillsList, MethodSkillsReload, MethodSkillsReloadPrompt,
		MethodLogsTail, MethodExtensionsInvoke, MethodExtensionsReload,
		MethodCardsList, MethodCardsGet, MethodCardsImport, MethodCardsEdit, MethodCardsDelete, MethodCardsExport, MethodCardsLint, MethodCardsFavorite, MethodCardsDoctor,
		MethodCardsHistory, MethodCardsRestore, MethodCardsRevision, MethodCardsDuplicate,
		MethodPersonasList, MethodPersonasGet, MethodPersonasCreate, MethodPersonasEdit, MethodPersonasDelete,
		MethodBackgroundsList, MethodBackgroundsImport, MethodBackgroundsDelete, MethodBackgroundBind, MethodBackgroundGenerate,
		MethodNoteSet, MethodUserBind, MethodCastAdd, MethodCastRemove, MethodCastSpeak,
		MethodWorldLorePut, MethodWorldLoreDelete, MethodWorldSet,
		MethodWorldsList, MethodWorldsSave, MethodWorldsDelete, MethodWorldsUpdate, MethodWorldsSetCharacterModel, MethodWorldsSetModel, MethodWorldsExport, MethodWorldsImport, MethodWorldsDoctor,
		MethodWorldsLorePut, MethodWorldsLoreDelete, MethodWorldsSet, MethodWorldsAddCharacter, MethodWorldsRemoveCharacter, MethodWorldsEditCharacter, MethodWorldsCreateCharacter,
		MethodCardGroupsList, MethodCardGroupSave, MethodCardGroupDelete, MethodCardGroupSetMembers,
		MethodSessionGroupsList, MethodSessionGroupSave, MethodSessionGroupDelete, MethodSessionGroupSetMembers,
		MethodModelDefaultFor, MethodCardModelSet, MethodCardMaxTokensSet, MethodCardUserPersonaSet,
		MethodCardSuggestModelSet, MethodSuggestDefaultSet,
		MethodUserPersonasList, MethodUserPersonaSave, MethodUserPersonaDelete, MethodUserPersonaSetDefault, MethodUserLineLengthSet:
		return GroupControl
	case MethodReplayControl, MethodReplayState:
		return GroupReplay
	case MethodAuthLoginStart, MethodAuthLoginSubmit, MethodAuthLoginCancel, MethodAuthLogout,
		MethodAuthEndpointRemove:
		return GroupAuth
	case MethodSecretsStatus, MethodSecretsList, MethodSecretsGrant, MethodSecretsRevoke,
		MethodSecretsForget:
		return GroupSecrets
	case MethodTalkootList, MethodTalkootGet, MethodTalkootRoom, MethodTalkootInbox, MethodTalkootTrace, MethodTalkootCreate,
		MethodTalkootProposals, MethodTalkootPropose, MethodTalkootDecide,
		MethodTalkootUpdate, MethodTalkootPost, MethodTalkootPause, MethodTalkootResume,
		MethodTalkootRecruit, MethodTalkootManager, MethodTalkootDrafts, MethodTalkootDiscard, MethodTalkootKickoff, MethodTalkootTemplates, MethodTalkootPreview, MethodTalkootRef,
		MethodTalkootNotes, MethodTalkootWorker, MethodTalkootSaveTemplate, MethodTalkootWakeCancel, MethodTalkootRoutineSet:
		return GroupTalkoot
	case MethodTenantsList, MethodTenantsSuspend, MethodTenantsResume:
		return GroupTenants
	}
	return ""
}

// --- command params ---

// PromptParams is the payload of [MethodPrompt].
type PromptParams struct {
	Text   string  `json:"text"`
	Images []Image `json:"images,omitempty"`
	// Attachments name files the client already staged with the carrier (see
	// [FeatureAttachments]). Unlike Images, no bytes ride this frame: the daemon
	// resolves each id to a path and tells the model where to read it.
	Attachments []AttachmentRef `json:"attachments,omitempty"`
}

// AttachmentRef names one staged file by the id its upload returned.
//
// The id is all a client sends. Name, type, and size are resolved daemon-side
// from what is actually on disk, so a client cannot misdescribe a file to the
// model — and cannot name a path at all, which is what keeps the reference from
// being a way to point the agent at an arbitrary file.
//
// A struct rather than a bare id string so the reference can gain fields later
// without a wire break.
type AttachmentRef struct {
	ID string `json:"id"`
}

// QueueParams is the payload of [MethodQueue].
type QueueParams struct {
	Text string `json:"text"`
	// Source names the writer of a text that no person typed, in the
	// "area:kind" form of [QueueSourceSwarmRecap]. A client that sends what a
	// person typed leaves it empty. The message that the text becomes carries
	// the value (core.WireMessage.Source), and every client then shows the
	// text as a note from that writer and not as the person's own message.
	//
	// 🚨 It is a label. The session's user-message guard judges the text
	// whatever the source says. A value that [ValidQueueSource] refuses fails
	// the call.
	Source string `json:"source,omitempty"`
}

// The sources that terva itself gives a queued text. A client shows a value
// that it does not know the same way, with the value as the label.
const (
	// QueueSourceSwarmRecap is the report on a batch of sub-agents that the
	// session started.
	QueueSourceSwarmRecap = "swarm:recap"
	// QueueSourceTalkootDelivery is a message that a team's room delivered to
	// a member's session.
	QueueSourceTalkootDelivery = "talkoot:delivery"
	// QueueSourceGoalNudge is the goal driver's message after a turn that
	// did not meet the session's goal (docs/proposals/goal-driver.md).
	QueueSourceGoalNudge = "goal:nudge"
)

// maxQueueSourceLen bounds a source. The value is a label that every client
// prints beside the message.
const maxQueueSourceLen = 64

// ValidQueueSource reports whether s can be the source of a queued text:
// empty, or at most 64 bytes of lower-case letters, digits, and the marks
// ":", ".", "_" and "-". The value reaches the transcript and every client's
// screen, so it stays one short word.
//
// 🚨 The two Stage markers are refused. They share the message key with a
// queue source (core.MetaSource) and mean an authored line there, so a
// queued text must never carry one.
func ValidQueueSource(s string) bool {
	if len(s) > maxQueueSourceLen || s == core.MetaDirected || s == core.MetaRouted {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'a' && c <= 'z', c >= '0' && c <= '9':
		case c == ':' || c == '.' || c == '_' || c == '-':
		default:
			return false
		}
	}
	return true
}

// QueueSetParams is the payload of [MethodQueueSet]: the complete new pending
// queue, replacing whatever is currently queued. Used to edit or cancel queued
// messages before they are injected. An empty slice clears the queue.
type QueueSetParams struct {
	Texts []string `json:"texts"`
	// Sources says which entries the client keeps: the source of each text
	// by position, as queue_updated gave it, and "" for a text that a person
	// typed or changed. With it, two queued entries that have the same text
	// and different sources stay two entries, and the removal of one never
	// moves its source to the other. It has the length of Texts, and a value
	// that [ValidQueueSource] refuses fails the call.
	//
	// 🚨 A client confirms a source here and cannot give one. A text keeps a
	// source only when the queue holds an entry with that text and that
	// source. Any other text becomes the person's.
	//
	// A client that sends no list is an older one. The session then matches
	// by text alone, and the first of two equal texts keeps the first source.
	Sources []string `json:"sources,omitempty"`
}

// Entries is the queue that p asks for, and known says whether the client
// named the sources. It fails when the two lists do not line up or a source
// is not a valid name.
func (p QueueSetParams) Entries() (entries []core.QueuedMessage, known bool, err error) {
	known = len(p.Sources) > 0
	if known && len(p.Sources) != len(p.Texts) {
		return nil, false, Errorf(CodeBadRequest, "queue.set: %d sources for %d texts", len(p.Sources), len(p.Texts))
	}
	entries = make([]core.QueuedMessage, len(p.Texts))
	for i, t := range p.Texts {
		entries[i].Text = t
		if !known {
			continue
		}
		if !ValidQueueSource(p.Sources[i]) {
			return nil, false, Errorf(CodeBadRequest, "queue.set: source %d is not a valid name", i)
		}
		entries[i].Source = p.Sources[i]
	}
	return entries, known, nil
}

// QueueSendParams is the payload of [MethodQueueSend]: which entries of the
// pending queue go now, ahead of the running turn. The session stops that
// turn and starts the next one on them.
type QueueSendParams struct {
	// Index names one entry, counted from zero. The entries that it leaves
	// stay queued for the next safe boundary after the new turn's first
	// model call.
	Index int `json:"index"`
	// Text is the text that the client saw at Index. The queue can change
	// between a queue_updated event and this call, so a session that holds
	// another text there refuses with [CodeConflict] and changes nothing.
	Text string `json:"text,omitempty"`
	// All sends the whole queue, in order. Index and Text are then unused.
	All bool `json:"all,omitempty"`
}

// ApproveParams is the payload of [MethodApprove].
type ApproveParams struct {
	CallID   string   `json:"call_id"`
	Decision Decision `json:"decision"`
}

// AnswerParams is the payload of [MethodAnswer].
//
// Answers carries one entry per question in the [AskRequest], in the same
// order. Answer is the single-question form an older client sends; when
// Answers is empty it stands in as the only answer, so the ask a client
// built before question sets still resolves.
type AnswerParams struct {
	AskID   string   `json:"ask_id"`
	Answer  Answer   `json:"answer,omitempty"`
	Answers []Answer `json:"answers,omitempty"`
}

// Core returns the answer set, folding a single-question client's Answer
// in when it sent no Answers.
func (p AnswerParams) Core() []core.UserAnswer {
	if len(p.Answers) == 0 {
		return []core.UserAnswer{p.Answer.Core()}
	}
	out := make([]core.UserAnswer, 0, len(p.Answers))
	for _, a := range p.Answers {
		out = append(out, a.Core())
	}
	return out
}

// RenameParams is the payload of [MethodSessionRename].
type RenameParams struct {
	Title string `json:"title"`
}

// GenerateTitleResult is the result of [MethodSessionGenerateTitle]: the
// generated (and already-persisted) title. The requesting client updates its
// row from it; a live session's other clients converge via session_updated.
type GenerateTitleResult struct {
	Title string `json:"title"`
}

// ModelSwitchParams is the payload of [MethodModelSwitch]. Provider qualifies
// Model (ids are not globally unique across providers); empty resolves across
// all providers, preserving the old wire behavior.
type ModelSwitchParams struct {
	Provider string `json:"provider,omitempty"`
	Model    string `json:"model"`
}

// ReasoningSetParams is the payload of [MethodSessionReasoning]. Level is a
// ladder rung as the user types it ("off", "minimum", "low", "medium", "high",
// "maximum", "max"), or "inherit" (equivalently "") to drop the override and
// follow the global setting again.
//
// Raw rather than normalized, because "off" and "no override" are different
// states that normalization collapses into the same empty string — and the
// difference is exactly what decides whether a later change to the global
// setting moves this session.
type ReasoningSetParams struct {
	Level string `json:"level"`
}

// SurfaceGetParams is the payload of [MethodSurfaceGet].
type SurfaceGetParams struct {
	ID string `json:"id"`
}

// SurfaceActionParams is the payload of [MethodSurfaceAction]: an action on a
// surface, e.g. forwarding a keypress to an extension panel. Args carries
// action-specific fields (e.g. "key"/"text" for a panel key).
type SurfaceActionParams struct {
	ID     string            `json:"id"`
	Action string            `json:"action"`
	Args   map[string]string `json:"args,omitempty"`
}

// FavoriteParams is the payload of [MethodModelFavorite].
type FavoriteParams struct {
	Provider string `json:"provider"`
	Model    string `json:"model"`
	On       bool   `json:"on"`
}

// HideParams is the payload of [MethodModelHide]. On=true hides the model,
// On=false brings it back.
//
// It names ONE model rather than carrying a rule, deliberately. The stored form
// is an ordered pattern list (config.HiddenModels), but a client that could
// send patterns would be able to hide hundreds of models in a call that reads
// like it hides one. The daemon owns the translation from "hide this" to the
// rules that achieve it, which is also what lets un-hiding rescue a model from
// a pattern the client never knew about.
type HideParams struct {
	Provider string `json:"provider"`
	Model    string `json:"model"`
	On       bool   `json:"on"`
}

// DefaultScope is where a model default is written — the two scopes the TUI's
// model picker offers under ctrl+d.
type DefaultScope string

const (
	// ScopeGlobal writes provider+model to the user's config: the default
	// everywhere, for every workspace.
	ScopeGlobal DefaultScope = "global"
	// ScopeProject writes them to the workspace's project config, which only
	// takes effect while that workspace is trusted.
	ScopeProject DefaultScope = "project"
)

// SetDefaultParams is the payload of [MethodModelSetDefault].
type SetDefaultParams struct {
	Provider string       `json:"provider"`
	Model    string       `json:"model"`
	Scope    DefaultScope `json:"scope"`
}

// ReasoningSource names which layer of the reasoning chain decided a level, so
// a client can SAY which one without re-deriving the answer.
//
// It is the wire vocabulary for provider.ReasoningSource, spelled here because
// ctrlproto does not import provider — deliberately, so the wire shapes stay
// free of the catalog. The mapping between the two lives at the one place that
// sees both (workspace.Models), and a census there fails if a provider layer
// ever has no wire name.
//
// It exists because five surfaces re-derived the chain from raw inputs and all
// five made the same mistake: with no way to tell an OPERATOR's per-model
// models.json level from a model's CATALOG default — the same field, told apart
// only by a set-signal — they collapsed the two into one rung and put it BELOW
// the global. An operator who set a per-model level was told the session would
// "follow the global setting", naming a value that was not deciding anything,
// while the turn ran at theirs.
type ReasoningSource string

const (
	// ReasoningFromSession is the session's own override.
	ReasoningFromSession ReasoningSource = "session"
	// ReasoningFromModelOperator is an operator's per-model models.json level.
	// It sits ABOVE the global: a choice made about this model specifically.
	ReasoningFromModelOperator ReasoningSource = "model_operator"
	// ReasoningFromGlobal is the workspace's global thinking setting.
	ReasoningFromGlobal ReasoningSource = "global"
	// ReasoningFromModelCatalog is the model's shipped default. It sits BELOW
	// the global: a fallback meant to yield to anything the user chose.
	ReasoningFromModelCatalog ReasoningSource = "model_catalog"
	// ReasoningFromNothing is nothing set anywhere. Empty on the wire, so a
	// client that renders no sentence for it needs no special case.
	ReasoningFromNothing ReasoningSource = ""
)

// TrustParams is the payload of [MethodTrust]: Parent also trusts descendant
// directories (marking "trust everything under this parent"), matching the
// interactive /trust parent form.
type TrustParams struct {
	Parent bool `json:"parent,omitempty"`
}

// I18nCatalogParams is the payload of [MethodI18nCatalog]: an optional BCP-47
// tag, empty for the daemon's active language.
type I18nCatalogParams struct {
	Lang string `json:"lang,omitempty"`
}

// FilesListParams is the payload of [MethodFilesList]: list workspace files
// for a client's @-file picker, walked daemon-side under the workspace's
// working directory with the picker's usual semantics (gitignore filtering,
// .git pruning, entry/depth caps). Dir selects a subdirectory in flat mode
// ("" = the cwd itself; ".." escapes are rejected) and is ignored when
// Recursive is set — a recursive listing always covers the whole tree.
type FilesListParams struct {
	Dir              string `json:"dir,omitempty"`
	Recursive        bool   `json:"recursive,omitempty"`
	RespectGitignore bool   `json:"respect_gitignore,omitempty"`
}

// --- command results ---

// SessionsResult is the payload of a [MethodSessionsList] response.
type SessionsResult struct {
	Sessions []SessionInfo `json:"sessions"`
}

// SessionResult is the payload of a [MethodSessionCreate] / [MethodSessionResume]
// / [MethodSessionFork] response.
type SessionResult struct {
	Session SessionInfo `json:"session"`
}

// SessionForkParams is the payload of [MethodSessionFork]: branch the session in
// the frame at FromIndex into a NEW parent-linked session. The child keeps the
// parent's messages 0..FromIndex (inclusive) and diverges after; the parent is
// untouched. FromIndex is a message index in the transcript the client sees —
// branch at a user-turn boundary (a mid-response index still works, but the
// child's load-time tool-pair repair may drop a dangling call). Returns the
// child's descriptor.
type SessionForkParams struct {
	FromIndex int `json:"from_index"`
}

// UsageResult is the payload of a [MethodUsageGet] response.
type UsageResult struct {
	Usage core.WireUsage `json:"usage"`
}

// ModelsResult is the payload of a [MethodModelsList] response.
type ModelsResult struct {
	Models []ModelInfo `json:"models"`
	// ReasoningLadders is the deduplicated set of ladders the listed models
	// point at through ModelInfo.Ladder. Absent when no listed model reasons.
	//
	// This is on the wire because a rung's NAME is not its meaning and only the
	// daemon knows the difference: the same "medium" is 8192 thinking tokens on
	// one model, effort "medium" on another, and effort "HIGH" — indistinguishable
	// from three other rungs — on Gemini 3. A client that hardcodes the ladder
	// gets it wrong for most models and cannot tell that it has.
	ReasoningLadders map[string][]ReasoningRungInfo `json:"reasoning_ladders,omitempty"`
	// Providers is every provider this machine can REACH, in picker order:
	// those with a resolvable credential, plus the keyless ones (ollama, the
	// shared openai-compatible slot once it has a base URL, each named endpoint
	// with one). It is the set models.add will accept.
	//
	// It is a superset of the providers named by Models, and that gap is the
	// only reason it is on the wire. A provider the user is logged into that has
	// no models yet contributes no row above, so a client deriving this list from
	// Models would silently drop exactly the provider an add form is most needed
	// for. Deriving it from auth.providers is also wrong: that view is built from
	// the credential store, so it omits every keyless backend.
	Providers []string `json:"providers,omitempty"`
}

// ReasoningRungInfo is one rung of a model's reasoning ladder: what picking it
// actually sends.
//
// It carries STRUCTURE, not prose. The rendered sentence ("~8k tokens of
// thinking", "effort: HIGH — same as high on this model") is assembled by the
// client from these fields through its own i18n, because the two frontends
// translate independently and a pre-rendered English string would arrive
// untranslatable in both.
type ReasoningRungInfo struct {
	// Level is the rung as a user types it: "off", "minimum", … "max".
	Level string `json:"level"`
	// Budget is the thinking-token budget actually sent, already clamped by
	// this model's own ceiling — so it is what the request carries, not the
	// ladder constant. 0 when this backend takes no budget.
	Budget int `json:"budget,omitempty"`
	// Effort is the effort/level enum actually sent ("low", "HIGH", "xhigh"),
	// or "" when this backend takes no effort knob. Case is the wire's, not a
	// display choice: Gemini sends "HIGH" and Codex sends "high".
	Effort string `json:"effort,omitempty"`
	// SameAs names the rung this one collapses onto, empty when this rung is
	// the canonical one for its wire value. A picker shows it so four rungs
	// that are one choice do not read as four.
	SameAs string `json:"same_as,omitempty"`
}

// UsageSnapshotParams is the payload of [MethodUsageSnapshot]. Refresh=true
// pulls from the provider's usage endpoint and blocks on the fetch.
type UsageSnapshotParams struct {
	Refresh bool `json:"refresh,omitempty"`
}

// UsageSnapshotResult is the payload of a [MethodUsageSnapshot] response.
type UsageSnapshotResult struct {
	Usage UsageInfo `json:"usage"`
}

// --- side chat ---

// SideChatTurn is one completed question/answer exchange inside a side chat.
// Carried on every [MethodSideChatAsk] so the daemon holds no per-turn state:
// the frozen base is the daemon's, the conversation on top of it is the
// client's, and a failed or cancelled ask simply never becomes a turn.
type SideChatTurn struct {
	User      string `json:"user"`
	Assistant string `json:"assistant"`
}

// SideChatOpenResult is the payload of a [MethodSideChatOpen] response. ID
// names the frozen snapshot for the asks that follow.
type SideChatOpenResult struct {
	ID string `json:"id"`
}

// SideChatAskParams is the payload of [MethodSideChatAsk]. The daemon builds
// the request as: the frozen system prompt, the frozen transcript, then Prior
// (oldest first), then Question. No tools — a side chat is conversational.
type SideChatAskParams struct {
	ID       string         `json:"id"`
	Prior    []SideChatTurn `json:"prior,omitempty"`
	Question string         `json:"question"`
}

// SideChatAskResult is the payload of a [MethodSideChatAsk] response.
type SideChatAskResult struct {
	Text string `json:"text"`
}

// SideChatCloseParams is the payload of [MethodSideChatClose]: release the
// frozen snapshot. Closing an unknown id is not an error — a client that
// crashed and reconnected must not have to reason about what it leaked.
type SideChatCloseParams struct {
	ID string `json:"id"`
}

// ContextResult is the payload of a [MethodContextGet] response.
type ContextResult struct {
	Breakdown ContextBreakdown `json:"breakdown"`
}

// ContextNodeParams is the payload of [MethodContextNode]: resolve one context
// node by its opaque id (minted by context.get). Op selects the operation —
// empty (or "expand") returns the node with its content/children populated one
// level deep; a non-empty op is a node-named reveal (e.g. "compaction", stage 3).
type ContextNodeParams struct {
	ID string `json:"id"`
	Op string `json:"op,omitempty"`
}

// MessageEditParams is the payload of [MethodMessageEdit]: replace the message at
// Index with a text message of the same role. Epoch is the client's transcript
// epoch (from the last snapshot); a stale one means the transcript shifted under
// the client — the index no longer means what it thought — and the edit is
// refused with [CodeConflict] rather than applied to the wrong message.
type MessageEditParams struct {
	Epoch uint64 `json:"epoch"`
	Index int    `json:"index"`
	Text  string `json:"text"`
}

// MessageDeleteParams is the payload of [MethodMessageDelete]: remove the message
// at Index (later messages shift down). Epoch is checked as in [MessageEditParams].
type MessageDeleteParams struct {
	Epoch uint64 `json:"epoch"`
	Index int    `json:"index"`
}

// TurnSwipeParams is the payload of [MethodTurnSwipe]: make take Variant of the
// current tail span active (swipe-back among a regenerated turn's alternatives or
// pre-seeded greetings). Variant is an ABSOLUTE index into the tail's takes — the
// client resolves next/prev arrows against [TailInfo] and sends the destination.
// Epoch is checked as in [MessageEditParams]; a swipe to the current variant is a
// no-op.
type TurnSwipeParams struct {
	Epoch   uint64 `json:"epoch"`
	Variant int    `json:"variant"`
	// Index selects WHICH switchable position to swipe (from the snapshot's
	// VariantMarks). Absent (nil) means the tail span — the original behavior, so a
	// client that only swipes the tail need not send it. Present means the
	// message-scoped variant at that effective index (Option C); index 0 is a real
	// position, which is why this is a pointer rather than a 0-default.
	Index *int `json:"index,omitempty"`
}

// TurnRetryParams is the payload of [MethodTurnRetry]: regenerate the last
// response, keeping the current one as a swipeable take. Epoch is checked as in
// [MessageEditParams] — a stale one means the transcript shifted under the client.
// Like a prompt it starts a turn (returns once accepted; the regeneration
// streams), and [CodeBusy] when a turn is already running.
type TurnRetryParams struct {
	Epoch uint64 `json:"epoch"`

	// Guidance is an OPTIONAL note about what should be different this time —
	// "shorter", "have her refuse instead", "less purple". Empty (the zero value,
	// and what every pre-guidance client sends) is the plain regenerate: an
	// independent sample from the same prefix, unchanged in every respect.
	//
	// It steers exactly one generation and is never persisted. A regenerate's
	// takes all share the transcript prefix they were generated from, so writing
	// the guidance into that prefix would put it in front of takes that never saw
	// it. See [core.Agent.ContinueWithCue].
	Guidance string `json:"guidance,omitempty"`

	// IgnorePrior asks for a BLIND guided regenerate: follow the guidance, but do
	// not show the model the take being replaced. Ignored when Guidance is empty
	// (a plain regenerate never sees the prior take — it is meant to be an
	// independent sample).
	//
	// The default is deliberately the other way round, which is why this is phrased
	// as an opt-OUT: guidance is usually relative ("shorter", "less of that"), and
	// a model that cannot see what it is being asked to change is guessing. Set
	// this when the previous attempt went somewhere the user wants no trace of.
	IgnorePrior bool `json:"ignore_prior,omitempty"`
}

// TurnResumeParams is the payload of [MethodTurnResume]: run the agent loop
// against the transcript as it stands, because the last turn died without
// producing a reply. No message is appended, which is what separates it from a
// prompt, and nothing is thrown away, which separates it from
// [TurnRetryParams].
//
// Epoch is checked as in [MessageEditParams], with the [HistoryParams]
// relaxation: 0 means no check, for a client that does not track transcript
// revisions. The TUI is such a client.
//
// Resume can afford that where edit and delete cannot, because it carries no
// index. A stale epoch there points a write at the wrong message; here there is
// nothing to point at, since the daemon re-reads the transcript and classifies
// it itself. The busy gate and the not-stuck refusal still hold either way, and a
// client that DOES track epochs (the web panel) still gets the full check.
type TurnResumeParams struct {
	Epoch uint64 `json:"epoch,omitempty"` // 0 → no check (a client that does not track it)
}

// HistoryParams is the payload of [MethodConversationHistory]: give me the Limit
// messages ENDING just before index Before, in the transcript at Epoch.
//
// Before is the client's current Base — the index of the oldest message it holds —
// so paging up is "ask for what is above what I have". Epoch is what it thinks it is
// holding; sending it back is what lets the daemon refuse rather than quietly index
// into a transcript that has since been replaced.
type HistoryParams struct {
	Before int    `json:"before"`
	Limit  int    `json:"limit,omitempty"` // 0 → HistoryWindow
	Epoch  uint64 `json:"epoch,omitempty"` // 0 → no check (a client that does not track it)
}

// HistoryResult is the payload of a [MethodConversationHistory] response: the slice
// [Base, Base+len(Messages)) of the transcript at Epoch. Base is 0 when the client
// has now reached the start of the live transcript — beyond which lies whatever a
// compaction folded away, reachable with conversation.reveal, not this.
type HistoryResult struct {
	Epoch    uint64             `json:"epoch"`
	Base     int                `json:"base"`
	Total    int                `json:"total"`
	Messages []core.WireMessage `json:"messages"`
}

// RevealParams is the payload of [MethodConversationReveal]: which compaction
// checkpoint to look behind. Ordinal is 0-based among the session's checkpoints;
// a NEGATIVE ordinal means the latest, which is what a client walking up from the
// live transcript asks for first. Not omitempty — 0 is the first checkpoint, a
// perfectly ordinary thing to ask for.
type RevealParams struct {
	Ordinal int `json:"ordinal"`
}

// RevealResult is the payload of a [MethodConversationReveal] response.
//
// Messages is the span the checkpoint folded into its summary, in transcript
// order, MINUS the tail it kept verbatim — so it abuts the client's existing
// scrollback without overlapping it.
//
// PrevOrdinal chains further back: a session compacted more than once has a
// checkpoint behind the checkpoint, and revealing one exposes the next divider
// above it. It is -1 when this is the first, which is how a client knows it has
// reached the beginning of the conversation.
//
// PrevClear says the checkpoint behind this one is a /clear, and it is the one
// place the walk is expected to STOP on its own. A clear is a deliberate act —
// "done with that, start fresh" — nearer a session boundary than a compaction,
// which only condenses a conversation you are still having. So a client does not
// chain across one; it offers the crossing as a separate, explicit choice, and
// passes the clear's own ordinal when the user takes it. Clear says the target
// WAS that crossing. Deliberate to make, deliberate to undo.
//
// None of this is redaction. The rows are still in the session file in plaintext,
// and --replay raw, export, and session_inspect all read them.
type RevealResult struct {
	Ordinal     int                `json:"ordinal"`
	PrevOrdinal int                `json:"prev_ordinal"`
	Total       int                `json:"total"`
	Messages    []core.WireMessage `json:"messages"`
	Clear       bool               `json:"clear,omitempty"`
	PrevClear   bool               `json:"prev_clear,omitempty"`
}

// ContextNodeResult is the payload of a [MethodContextNode] response: the
// requested node with its lazily-fetched content/children filled in.
type ContextNodeResult struct {
	Node ContextNode `json:"node"`
}

// SurfacesResult is the payload of a [MethodSurfacesList] response: the panes
// available for the session, for the client's surface switcher.
type SurfacesResult struct {
	Surfaces []SurfaceMeta `json:"surfaces"`
}

// ToolsDisplayResult is the payload of a [MethodToolsDisplay] response: the
// rendering hints the session's extensions declared, keyed by tool name. Only
// tools that declared one appear, so an empty map is the common answer and
// means every card falls back to the client's own rendering.
type ToolsDisplayResult struct {
	Tools map[string]ToolDisplay `json:"tools"`
}

// SurfaceResult is the payload of a [MethodSurfaceGet] response.
type SurfaceResult struct {
	Surface Surface `json:"surface"`
}

// I18nCatalogResult is the payload of a [MethodI18nCatalog] response: the
// effective (embedded ⊕ operator overlay) web string catalog for a language,
// English-as-key. The client resolves its own strings against this, falling
// back to the English key. See [CatalogView].
type I18nCatalogResult struct {
	Catalog CatalogView `json:"catalog"`
}

// FileEntry is one listed file or directory in a [FilesListResult]. Path is
// relative to the workspace's working directory, "/"-separated on the wire.
type FileEntry struct {
	Path string `json:"path"`
	Dir  bool   `json:"dir,omitempty"`
}

// FilesListResult is the payload of a [MethodFilesList] response. Truncated
// reports a recursive walk stopped at the entry/depth caps — the list is
// still usable, just not exhaustive.
type FilesListResult struct {
	Files     []FileEntry `json:"files"`
	Truncated bool        `json:"truncated,omitempty"`
}

// --- decision / answer wire forms ---

// Decision is the wire form of [permission.ConfirmDecision] carried in
// [ApproveParams].
type Decision struct {
	Allow        bool   `json:"allow"`
	Reason       string `json:"reason,omitempty"`
	RememberTool bool   `json:"remember_tool,omitempty"`
	RememberAll  bool   `json:"remember_all,omitempty"`
	PersistTool  bool   `json:"persist_tool,omitempty"`
	// PersistScopes narrows a persist_tool grant to these args patterns
	// (the Pattern fields of the offered PermissionRequest.Scopes, echoed
	// back) — one saved rule per pattern instead of a blanket tool rule.
	PersistScopes []string `json:"persist_scopes,omitempty"`
}

// Core converts a wire Decision to the core type.
func (d Decision) Core() permission.ConfirmDecision {
	return permission.ConfirmDecision{
		Allow:         d.Allow,
		Reason:        d.Reason,
		RememberTool:  d.RememberTool,
		RememberAll:   d.RememberAll,
		PersistTool:   d.PersistTool,
		PersistScopes: d.PersistScopes,
	}
}

// DecisionFromCore converts a core decision to its wire form.
func DecisionFromCore(c permission.ConfirmDecision) Decision {
	return Decision{
		Allow:         c.Allow,
		Reason:        c.Reason,
		RememberTool:  c.RememberTool,
		RememberAll:   c.RememberAll,
		PersistTool:   c.PersistTool,
		PersistScopes: c.PersistScopes,
	}
}

// GrantScopesFromCore converts derived core grant scopes to their wire form.
func GrantScopesFromCore(scopes []permission.GrantScope) []GrantScope {
	if len(scopes) == 0 {
		return nil
	}
	out := make([]GrantScope, len(scopes))
	for i, s := range scopes {
		out[i] = GrantScope{Display: s.Display, Pattern: s.Pattern}
	}
	return out
}

// CoreGrantScopes converts wire grant scopes back to the core type.
func CoreGrantScopes(scopes []GrantScope) []permission.GrantScope {
	if len(scopes) == 0 {
		return nil
	}
	out := make([]permission.GrantScope, len(scopes))
	for i, s := range scopes {
		out[i] = permission.GrantScope{Display: s.Display, Pattern: s.Pattern}
	}
	return out
}

// Answer is the wire form of [core.UserAnswer] carried in [AnswerParams].
//
// Answers holds every choice for a multi-select question; Answer mirrors it as
// a joined list, the same singular-mirrors-plural shape [AskRequest] uses for
// questions. The mirror is what a peer built before multi-select reads, and it
// is filled on both conversions rather than at the call sites, so a client that
// sends only Answers and one that sends only Answer are indistinguishable
// downstream.
type Answer struct {
	Answer  string   `json:"answer,omitempty"`
	Answers []string `json:"answers,omitempty"`
	// Note is an addendum to a chosen option (see core.UserAnswer). Its
	// own field, not text folded into Answer, so a reader can still tell
	// which option was picked.
	Note     string `json:"note,omitempty"`
	Declined bool   `json:"declined,omitempty"`
}

// Core converts a wire Answer to the core type, filling the singular mirror
// when a multi-select client sent only the list.
func (a Answer) Core() core.UserAnswer {
	single := a.Answer
	if single == "" && len(a.Answers) > 0 {
		single = strings.Join(a.Answers, ", ")
	}
	return core.UserAnswer{Answer: single, Answers: a.Answers, Note: a.Note, Declined: a.Declined}
}

// AnswerFromCore converts a core answer to its wire form.
func AnswerFromCore(a core.UserAnswer) Answer {
	single := a.Answer
	if single == "" && len(a.Answers) > 0 {
		single = strings.Join(a.Answers, ", ")
	}
	return Answer{Answer: single, Answers: a.Answers, Note: a.Note, Declined: a.Declined}
}
