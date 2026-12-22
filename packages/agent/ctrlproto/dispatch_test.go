package ctrlproto

import (
	"context"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"reflect"
	"sort"
	"strconv"
	"testing"
)

// Dispatch is hand-written: serve.go binds a params struct per verb and calls a
// controller method. Nothing had ever checked that the two agree. 96 of 101
// verbs were never dispatched in any test and 67 of 70 param structs were never
// bound, so a verb wired to the wrong struct — CardEditParams where
// CardExportParams belongs — compiled, passed, and would have failed only in
// front of a user. The eight `default:`-is-the-last-verb traps were exactly this
// bug, shipped seven times over.
//
// TestEveryMethodIsDispatchedExplicitly (methods_complete_test.go) proves each
// verb has an arm of its own. It reads the SOURCE, so it cannot see what the arm
// does. This runs the arm: one frame per verb through the real handle(), into a
// recorder that captures which controller method fired and with what, then
// asserts both.
//
// Scope is EVERY verb. This file carries the optional controllers — the grouped
// arms, where every trap lived, where the destructive verbs live (cards.delete,
// worlds.delete, world.set, backgrounds.bind, userpersona.set_default,
// cast.remove, post_line), and where the three positional call sites live.
// dispatch_mandatory_test.go carries the mandatory WorkspaceService surface and
// explains why its singleton arms need the same assertions.
//
// notCovered below now holds only the two verbs that are not a service call at
// all. Covered + notCovered must still equal every Method constant, so a NEW verb
// cannot join neither set unnoticed — the same shape as
// forwarder_complete_test.go.
//
// Worth knowing what this buys, concretely: transposing the last two arguments
// of vc.DropVariant(ctx, sess, p.Epoch, p.Index, p.Variant) — both int, so the
// compiler is silent — still COMPILES and still passes both of the
// methods_complete_test.go checks. Only this table fails, naming variants.drop.

// recorder implements every optional controller and records the call. It embeds
// fakeSvc for the mandatory WorkspaceService surface, which it does not assert.
type recorder struct {
	*fakeSvc
	called string // controller method name
	sess   string
	args   any // the bound params struct, or a positional-args struct
}

func (r *recorder) note(method, sess string, args any) {
	r.called, r.sess, r.args = method, sess, args
}

// --- AuthController ---
func (r *recorder) AuthLoginStart(_ context.Context, p AuthLoginStartParams) (AuthFlowStep, error) {
	r.note("AuthLoginStart", "", p)
	return AuthFlowStep{}, nil
}
func (r *recorder) AuthLoginSubmit(_ context.Context, p AuthLoginSubmitParams) error {
	r.note("AuthLoginSubmit", "", p)
	return nil
}
func (r *recorder) AuthLoginCancel(_ context.Context, p AuthFlowRef) error {
	r.note("AuthLoginCancel", "", p)
	return nil
}
func (r *recorder) AuthLogout(_ context.Context, p AuthLogoutParams) error {
	r.note("AuthLogout", "", p)
	return nil
}
func (r *recorder) AuthEndpointRemove(_ context.Context, p AuthEndpointRemoveParams) error {
	r.note("AuthEndpointRemove", "", p)
	return nil
}

// --- SecretsController ---
func (r *recorder) SecretsStatus(context.Context) (SecretsStatus, error) {
	r.note("SecretsStatus", "", nil)
	return SecretsStatus{}, nil
}
func (r *recorder) SecretsList(context.Context) (SecretsListResult, error) {
	r.note("SecretsList", "", nil)
	return SecretsListResult{}, nil
}
func (r *recorder) SecretsGrant(_ context.Context, p SecretsGrantParams) error {
	r.note("SecretsGrant", "", p)
	return nil
}
func (r *recorder) SecretsRevoke(_ context.Context, p SecretsRevokeParams) error {
	r.note("SecretsRevoke", "", p)
	return nil
}
func (r *recorder) SecretsForget(_ context.Context, p SecretsForgetParams) (SecretsForgetResult, error) {
	r.note("SecretsForget", "", p)
	return SecretsForgetResult{}, nil
}

// --- BackgroundsController ---
func (r *recorder) BackgroundsList(context.Context) (BackgroundsListResult, error) {
	r.note("BackgroundsList", "", nil)
	return BackgroundsListResult{}, nil
}
func (r *recorder) BackgroundsImport(_ context.Context, p BackgroundImportParams) (BackgroundView, error) {
	r.note("BackgroundsImport", "", p)
	return BackgroundView{}, nil
}
func (r *recorder) BackgroundsDelete(_ context.Context, p BackgroundDeleteParams) error {
	r.note("BackgroundsDelete", "", p)
	return nil
}
func (r *recorder) BackgroundBind(_ context.Context, sess string, p BackgroundBindParams) error {
	r.note("BackgroundBind", sess, p)
	return nil
}
func (r *recorder) BackgroundsGenerate(_ context.Context, sess string, p BackgroundGenerateParams) (BackgroundView, error) {
	r.note("BackgroundsGenerate", sess, p)
	return BackgroundView{}, nil
}

// --- CardsController ---
func (r *recorder) CardsList(context.Context) (CardsListResult, error) {
	r.note("CardsList", "", nil)
	return CardsListResult{}, nil
}
func (r *recorder) CardsGet(_ context.Context, p CardGetParams) (CardView, error) {
	r.note("CardsGet", "", p)
	return CardView{}, nil
}
func (r *recorder) CardsImport(_ context.Context, p CardImportParams) (CardView, error) {
	r.note("CardsImport", "", p)
	return CardView{}, nil
}
func (r *recorder) CardsEdit(_ context.Context, p CardEditParams) (CardView, error) {
	r.note("CardsEdit", "", p)
	return CardView{}, nil
}
func (r *recorder) CardsDuplicate(_ context.Context, p CardDuplicateParams) (CardView, error) {
	r.note("CardsDuplicate", "", p)
	return CardView{}, nil
}
func (r *recorder) CardsDelete(_ context.Context, p CardDeleteParams) error {
	r.note("CardsDelete", "", p)
	return nil
}
func (r *recorder) CardsExport(_ context.Context, p CardExportParams) (CardExport, error) {
	r.note("CardsExport", "", p)
	return CardExport{}, nil
}
func (r *recorder) CardsLint(_ context.Context, p CardLintParams) (CardLintResult, error) {
	r.note("CardsLint", "", p)
	return CardLintResult{}, nil
}
func (r *recorder) CardFavorite(_ context.Context, p CardFavoriteParams) error {
	r.note("CardFavorite", "", p)
	return nil
}
func (r *recorder) CardsHistory(_ context.Context, p CardHistoryParams) (CardHistoryResult, error) {
	r.note("CardsHistory", "", p)
	return CardHistoryResult{}, nil
}
func (r *recorder) CardsRestore(_ context.Context, p CardRestoreParams) (CardView, error) {
	r.note("CardsRestore", "", p)
	return CardView{}, nil
}
func (r *recorder) CardsRevision(_ context.Context, p CardRevisionParams) (CardRevisionView, error) {
	r.note("CardsRevision", "", p)
	return CardRevisionView{}, nil
}

// --- CastController ---
func (r *recorder) CastAdd(_ context.Context, sess string, p CastMemberParams) error {
	r.note("CastAdd", sess, p)
	return nil
}
func (r *recorder) CastRemove(_ context.Context, sess string, p CastMemberParams) error {
	r.note("CastRemove", sess, p)
	return nil
}
func (r *recorder) CastSpeak(_ context.Context, sess string, p CastSpeakParams) error {
	r.note("CastSpeak", sess, p)
	return nil
}

// --- ContinueController / DraftController / NoteController / SuggestController / UserController ---
func (r *recorder) ContinueTurn(_ context.Context, sess string, epoch uint64) error {
	r.note("ContinueTurn", sess, continueArgs{Epoch: epoch})
	return nil
}
func (r *recorder) DiscardDraft(_ context.Context, sess string) error {
	r.note("DiscardDraft", sess, nil)
	return nil
}

// --- SessionStateController ---
func (r *recorder) SessionState(_ context.Context, sess string) (SessionStateResult, error) {
	r.note("SessionState", sess, nil)
	return SessionStateResult{}, nil
}

// --- StatusController ---
func (r *recorder) SessionStatus(_ context.Context, sess string) (StatusResult, error) {
	r.note("SessionStatus", sess, nil)
	return StatusResult{}, nil
}
func (r *recorder) SetComposerDraft(_ context.Context, sess string, p ComposerDraft) error {
	r.note("SetComposerDraft", sess, p)
	return nil
}
func (r *recorder) NoteSet(_ context.Context, sess string, p NoteSetParams) error {
	r.note("NoteSet", sess, p)
	return nil
}
func (r *recorder) ShellResult(_ context.Context, sess string, p ShellResultParams) error {
	r.note("ShellResult", sess, p)
	return nil
}
func (r *recorder) SuggestReply(_ context.Context, sess string, p SuggestParams) (SuggestResult, error) {
	r.note("SuggestReply", sess, p)
	return SuggestResult{}, nil
}
func (r *recorder) SuggestNextStep(_ context.Context, sess string, p NextStepParams) (NextStepResult, error) {
	r.note("SuggestNextStep", sess, p)
	return NextStepResult{}, nil
}
func (r *recorder) UserBind(_ context.Context, sess string, p UserBindParams) error {
	r.note("UserBind", sess, p)
	return nil
}

// --- DirectController ---
func (r *recorder) PostLine(_ context.Context, sess string, p PostLineParams) error {
	r.note("PostLine", sess, p)
	return nil
}
func (r *recorder) DirectTurn(_ context.Context, sess string, p DirectTurnParams) error {
	r.note("DirectTurn", sess, p)
	return nil
}
func (r *recorder) AdvanceTurn(_ context.Context, sess string) error {
	r.note("AdvanceTurn", sess, nil)
	return nil
}

// --- ExportController ---
func (r *recorder) SessionsExport(_ context.Context, sess string, p SessionExportParams) (SessionExport, error) {
	r.note("SessionsExport", sess, p)
	return SessionExport{}, nil
}

// --- SessionArchiveController ---
func (r *recorder) ArchiveSession(_ context.Context, sess string) (ArchivedSessionInfo, error) {
	r.note("ArchiveSession", sess, nil)
	return ArchivedSessionInfo{}, nil
}
func (r *recorder) ArchivedSessions(_ context.Context) ([]ArchivedSessionInfo, error) {
	r.note("ArchivedSessions", "", nil)
	return nil, nil
}
func (r *recorder) RestoreSession(_ context.Context, p RestoreSessionParams) (SessionInfo, error) {
	r.note("RestoreSession", "", p)
	return SessionInfo{}, nil
}

// --- TimersController ---
func (r *recorder) TimerList(_ context.Context) (TimersResult, error) {
	r.note("TimerList", "", nil)
	return TimersResult{}, nil
}

// --- GoalController ---
func (r *recorder) GoalStart(_ context.Context, sess string, p GoalStartParams) (GoalResult, error) {
	r.note("GoalStart", sess, p)
	return GoalResult{}, nil
}
func (r *recorder) GoalStop(_ context.Context, sess string) (GoalResult, error) {
	r.note("GoalStop", sess, nil)
	return GoalResult{}, nil
}
func (r *recorder) GoalResume(_ context.Context, sess string) (GoalResult, error) {
	r.note("GoalResume", sess, nil)
	return GoalResult{}, nil
}
func (r *recorder) GoalGet(_ context.Context, sess string) (GoalResult, error) {
	r.note("GoalGet", sess, nil)
	return GoalResult{}, nil
}

// --- WorkflowsController ---
func (r *recorder) WorkflowRuns(_ context.Context) ([]WorkflowRunInfo, error) {
	r.note("WorkflowRuns", "", nil)
	return nil, nil
}
func (r *recorder) WorkflowRun(_ context.Context, p WorkflowGetParams) (WorkflowRunView, error) {
	r.note("WorkflowRun", "", p)
	return WorkflowRunView{}, nil
}

// --- TalkootController ---
func (r *recorder) Talkoots(_ context.Context) ([]TalkootSummary, error) {
	r.note("Talkoots", "", nil)
	return nil, nil
}
func (r *recorder) Talkoot(_ context.Context, p TalkootRef) (TalkootView, error) {
	r.note("Talkoot", "", p)
	return TalkootView{}, nil
}
func (r *recorder) ProposeTalkoot(_ context.Context, p TalkootProposeParams) (TalkootProposal, error) {
	r.note("ProposeTalkoot", "", p)
	return TalkootProposal{}, nil
}

func (r *recorder) TalkootProposals(_ context.Context, p TalkootProposalsParams) (TalkootProposalsResult, error) {
	r.note("TalkootProposals", "", p)
	return TalkootProposalsResult{}, nil
}

func (r *recorder) DecideTalkoot(_ context.Context, p TalkootDecideParams) (TalkootProposal, error) {
	r.note("DecideTalkoot", "", p)
	return TalkootProposal{}, nil
}

func (r *recorder) TalkootTemplates(_ context.Context) (TalkootTemplatesResult, error) {
	r.note("TalkootTemplates", "", nil)
	return TalkootTemplatesResult{}, nil
}

func (r *recorder) PreviewTalkoot(_ context.Context, p TalkootPreviewParams) (TalkootPreview, error) {
	r.note("PreviewTalkoot", "", p)
	return TalkootPreview{}, nil
}

func (r *recorder) OpenTalkootRef(_ context.Context, p TalkootOpenRefParams) (TalkootRefText, error) {
	r.note("OpenTalkootRef", "", p)
	return TalkootRefText{}, nil
}

func (r *recorder) SaveTalkootTemplate(_ context.Context, p TalkootSaveTemplateParams) (TalkootTemplate, error) {
	r.note("SaveTalkootTemplate", "", p)
	return TalkootTemplate{}, nil
}

func (r *recorder) TalkootNotes(_ context.Context, p TalkootRef) (TalkootNotesResult, error) {
	r.note("TalkootNotes", "", p)
	return TalkootNotesResult{}, nil
}

func (r *recorder) TalkootWorker(_ context.Context, p TalkootWorkerParams) (TaskInfo, error) {
	r.note("TalkootWorker", "", p)
	return TaskInfo{}, nil
}

func (r *recorder) KickoffTalkoot(_ context.Context, p TalkootKickoffParams) (TalkootKickoff, error) {
	r.note("KickoffTalkoot", "", p)
	return TalkootKickoff{}, nil
}

func (r *recorder) TalkootInbox(_ context.Context, p TalkootRef) (TalkootInboxResult, error) {
	r.note("TalkootInbox", "", p)
	return TalkootInboxResult{}, nil
}

func (r *recorder) TalkootTrace(_ context.Context, p TalkootTraceParams) (TalkootTraceResult, error) {
	r.note("TalkootTrace", "", p)
	return TalkootTraceResult{}, nil
}

func (r *recorder) TalkootRoom(_ context.Context, p TalkootRoomParams) (TalkootRoomPage, error) {
	r.note("TalkootRoom", "", p)
	return TalkootRoomPage{}, nil
}
func (r *recorder) CreateTalkoot(_ context.Context, p TalkootCreateParams) (TalkootView, error) {
	r.note("CreateTalkoot", "", p)
	return TalkootView{}, nil
}
func (r *recorder) UpdateTalkoot(_ context.Context, p TalkootUpdateParams) (TalkootView, error) {
	r.note("UpdateTalkoot", "", p)
	return TalkootView{}, nil
}
func (r *recorder) PostTalkoot(_ context.Context, p TalkootPostParams) (TalkootEnvelope, error) {
	r.note("PostTalkoot", "", p)
	return TalkootEnvelope{}, nil
}
func (r *recorder) PauseTalkoot(_ context.Context, p TalkootPauseParams) error {
	r.note("PauseTalkoot", "", p)
	return nil
}
func (r *recorder) RecruitTalkoot(_ context.Context, p TalkootRecruitParams) (SessionInfo, error) {
	r.note("RecruitTalkoot", "", p)
	return SessionInfo{}, nil
}
func (r *recorder) ManagerTalkoot(_ context.Context) (SessionInfo, error) {
	r.note("ManagerTalkoot", "", nil)
	return SessionInfo{}, nil
}
func (r *recorder) TalkootDrafts(_ context.Context) (TalkootDraftsResult, error) {
	r.note("TalkootDrafts", "", nil)
	return TalkootDraftsResult{}, nil
}
func (r *recorder) DiscardTalkootDraft(_ context.Context, p TalkootRef) error {
	r.note("DiscardTalkootDraft", "", p)
	return nil
}
func (r *recorder) ResumeTalkoot(_ context.Context, p TalkootResumeParams) error {
	r.note("ResumeTalkoot", "", p)
	return nil
}
func (r *recorder) CancelTalkootWake(_ context.Context, p TalkootWakeCancelParams) error {
	r.note("CancelTalkootWake", "", p)
	return nil
}
func (r *recorder) SetTalkootRoutine(_ context.Context, p TalkootRoutineSetParams) (TalkootRoutines, error) {
	r.note("SetTalkootRoutine", "", p)
	return TalkootRoutines{}, nil
}

// --- SharedFilesController ---
func (r *recorder) SharedFiles(_ context.Context, sess string) ([]SharedFileEntry, error) {
	r.note("SharedFiles", sess, nil)
	return nil, nil
}
func (r *recorder) SharedFileFetch(_ context.Context, sess string, p SharedFileRef) (SharedFileContent, error) {
	r.note("SharedFileFetch", sess, p)
	return SharedFileContent{}, nil
}

// --- DoctorController ---
func (r *recorder) CardsDoctor(_ context.Context, p DoctorParams) (DoctorResult, error) {
	r.note("CardsDoctor", "", p)
	return DoctorResult{}, nil
}
func (r *recorder) SessionsDoctor(_ context.Context, sess string, p SessionDoctorParams) (SessionDoctorResult, error) {
	r.note("SessionsDoctor", sess, p)
	return SessionDoctorResult{}, nil
}
func (r *recorder) SessionsNextScene(_ context.Context, sess string, p NextSceneParams) (NextSceneResult, error) {
	r.note("SessionsNextScene", sess, p)
	return NextSceneResult{}, nil
}
func (r *recorder) SessionsRealize(_ context.Context, sess string, p RealizeParams) (RealizeResult, error) {
	r.note("SessionsRealize", sess, p)
	return RealizeResult{}, nil
}
func (r *recorder) WorldsDoctor(_ context.Context, p WorldDoctorParams) (WorldDoctorResult, error) {
	r.note("WorldsDoctor", "", p)
	return WorldDoctorResult{}, nil
}

// --- ModelParamsController ---
func (r *recorder) ModelParams(_ context.Context, p ModelParamsParams) (ModelParamsView, error) {
	r.note("ModelParams", "", p)
	return ModelParamsView{}, nil
}
func (r *recorder) ModelParamsSet(_ context.Context, p ModelParamsSetParams) error {
	r.note("ModelParamsSet", "", p)
	return nil
}
func (r *recorder) ModelParamsReset(_ context.Context, p ModelParamsParams) error {
	r.note("ModelParamsReset", "", p)
	return nil
}
func (r *recorder) ModelAdd(_ context.Context, p ModelAddParams) error {
	r.note("ModelAdd", "", p)
	return nil
}

// --- ModelTiersController ---
func (r *recorder) ModelTiers(_ context.Context, p ModelTiersParams) (ModelTiersView, error) {
	r.note("ModelTiers", "", p)
	return ModelTiersView{}, nil
}
func (r *recorder) ModelTiersSet(_ context.Context, p ModelTiersSetParams) error {
	r.note("ModelTiersSet", "", p)
	return nil
}
func (r *recorder) ModelTiersReset(_ context.Context, p ModelTiersResetParams) error {
	r.note("ModelTiersReset", "", p)
	return nil
}

// --- ModelsRefreshController ---
func (r *recorder) ModelsRefresh(_ context.Context, p ModelsRefreshParams) (ModelsRefreshResult, error) {
	r.note("ModelsRefresh", "", p)
	return ModelsRefreshResult{}, nil
}

// --- PersonasController ---
func (r *recorder) PersonasList(context.Context) (PersonasListResult, error) {
	r.note("PersonasList", "", nil)
	return PersonasListResult{}, nil
}
func (r *recorder) PersonasGet(_ context.Context, p PersonaGetParams) (PersonaView, error) {
	r.note("PersonasGet", "", p)
	return PersonaView{}, nil
}
func (r *recorder) PersonasCreate(_ context.Context, p PersonaWriteParams) (PersonaView, error) {
	r.note("PersonasCreate", "", p)
	return PersonaView{}, nil
}
func (r *recorder) PersonasEdit(_ context.Context, p PersonaEditParams) (PersonaView, error) {
	r.note("PersonasEdit", "", p)
	return PersonaView{}, nil
}
func (r *recorder) PersonasDelete(_ context.Context, p PersonaDeleteParams) error {
	r.note("PersonasDelete", "", p)
	return nil
}

// --- ReplayController ---
func (r *recorder) ReplayControl(_ context.Context, sess string, p ReplayControlParams) (ReplayState, error) {
	r.note("ReplayControl", sess, p)
	return ReplayState{}, nil
}
func (r *recorder) ReplayState(_ context.Context, sess string) (ReplayState, error) {
	r.note("ReplayState", sess, nil)
	return ReplayState{}, nil
}

// --- UserPersonasController ---
func (r *recorder) UserPersonasList(context.Context) (UserPersonasListResult, error) {
	r.note("UserPersonasList", "", nil)
	return UserPersonasListResult{}, nil
}
func (r *recorder) UserPersonaSave(_ context.Context, p UserPersonaView) (UserPersonaView, error) {
	r.note("UserPersonaSave", "", p)
	return UserPersonaView{}, nil
}
func (r *recorder) UserPersonaDelete(_ context.Context, p UserPersonaRef) error {
	r.note("UserPersonaDelete", "", p)
	return nil
}
func (r *recorder) UserPersonaSetDefault(_ context.Context, p UserPersonaRef) error {
	r.note("UserPersonaSetDefault", "", p)
	return nil
}

func (r *recorder) UserLineLengthSet(_ context.Context, p UserLineLengthSetParams) error {
	r.note("UserLineLengthSet", "", p)
	return nil
}

// --- VariantsController (positional — the reason this test exists) ---
type variantArgs struct {
	Epoch   uint64
	Index   int
	Variant int
}
type continueArgs struct{ Epoch uint64 }

func (r *recorder) PruneVariants(_ context.Context, sess string, epoch uint64, index int) error {
	r.note("PruneVariants", sess, variantArgs{Epoch: epoch, Index: index})
	return nil
}
func (r *recorder) DropVariant(_ context.Context, sess string, epoch uint64, index, variant int) error {
	r.note("DropVariant", sess, variantArgs{Epoch: epoch, Index: index, Variant: variant})
	return nil
}

// --- WorldController ---
func (r *recorder) WorldLorePut(_ context.Context, sess string, p WorldLorePutParams) error {
	r.note("WorldLorePut", sess, p)
	return nil
}
func (r *recorder) WorldLoreDelete(_ context.Context, sess string, p WorldLoreDeleteParams) error {
	r.note("WorldLoreDelete", sess, p)
	return nil
}
func (r *recorder) WorldSet(_ context.Context, sess string, p WorldSetParams) error {
	r.note("WorldSet", sess, p)
	return nil
}
func (r *recorder) WorldsList(context.Context) (WorldsListResult, error) {
	r.note("WorldsList", "", nil)
	return WorldsListResult{}, nil
}
func (r *recorder) WorldSave(_ context.Context, sess string, p WorldSaveParams) (WorldView, error) {
	r.note("WorldSave", sess, p)
	return WorldView{}, nil
}
func (r *recorder) WorldDelete(_ context.Context, p WorldDeleteParams) error {
	r.note("WorldDelete", "", p)
	return nil
}
func (r *recorder) WorldUpdate(_ context.Context, p WorldUpdateParams) (WorldView, error) {
	r.note("WorldUpdate", "", p)
	return WorldView{}, nil
}
func (r *recorder) WorldSetCharacterModel(_ context.Context, p WorldSetCharacterModelParams) (WorldView, error) {
	r.note("WorldSetCharacterModel", "", p)
	return WorldView{}, nil
}

func (r *recorder) WorldSetModel(_ context.Context, p WorldSetModelParams) (WorldView, error) {
	r.note("WorldSetModel", "", p)
	return WorldView{}, nil
}
func (r *recorder) WorldsExport(_ context.Context, p WorldExportParams) (WorldExport, error) {
	r.note("WorldsExport", "", p)
	return WorldExport{}, nil
}
func (r *recorder) WorldsImport(_ context.Context, p WorldImportParams) (WorldView, error) {
	r.note("WorldsImport", "", p)
	return WorldView{}, nil
}
func (r *recorder) WorldsLorePut(_ context.Context, p WorldsLorePutParams) (WorldView, error) {
	r.note("WorldsLorePut", "", p)
	return WorldView{}, nil
}
func (r *recorder) WorldsLoreDelete(_ context.Context, p WorldsLoreDeleteParams) (WorldView, error) {
	r.note("WorldsLoreDelete", "", p)
	return WorldView{}, nil
}
func (r *recorder) WorldsSet(_ context.Context, p WorldsSetParams) (WorldView, error) {
	r.note("WorldsSet", "", p)
	return WorldView{}, nil
}
func (r *recorder) WorldsAddCharacter(_ context.Context, p WorldsAddCharacterParams) (WorldView, error) {
	r.note("WorldsAddCharacter", "", p)
	return WorldView{}, nil
}
func (r *recorder) WorldsRemoveCharacter(_ context.Context, p WorldsRemoveCharacterParams) (WorldView, error) {
	r.note("WorldsRemoveCharacter", "", p)
	return WorldView{}, nil
}
func (r *recorder) WorldsEditCharacter(_ context.Context, p WorldsEditCharacterParams) (WorldsEditCharacterResult, error) {
	r.note("WorldsEditCharacter", "", p)
	return WorldsEditCharacterResult{}, nil
}

func (r *recorder) WorldsCreateCharacter(_ context.Context, p WorldsCreateCharacterParams) (WorldsCreateCharacterResult, error) {
	r.note("WorldsCreateCharacter", "", p)
	return WorldsCreateCharacterResult{}, nil
}
func (r *recorder) Jail(_ context.Context, p SandboxJailParams) (SandboxJailResult, error) {
	r.note("Jail", "", p)
	return SandboxJailResult{}, nil
}
func (r *recorder) Unjail(_ context.Context, p SandboxUnjailParams) (SandboxUnjailResult, error) {
	r.note("Unjail", "", p)
	return SandboxUnjailResult{}, nil
}
func (r *recorder) ListSkills(_ context.Context, sess string) (SkillsListResult, error) {
	r.note("ListSkills", sess, nil)
	return SkillsListResult{}, nil
}
func (r *recorder) ReloadSkills(_ context.Context, sess string) (SkillsReloadResult, error) {
	r.note("ReloadSkills", sess, nil)
	return SkillsReloadResult{}, nil
}
func (r *recorder) ReloadSkillsPrompt(_ context.Context, sess string) (SkillsReloadPromptResult, error) {
	r.note("ReloadSkillsPrompt", sess, nil)
	return SkillsReloadPromptResult{}, nil
}
func (r *recorder) ReadLogTail(_ context.Context, p LogsTailParams) (LogsTailResult, error) {
	r.note("ReadLogTail", "", p)
	return LogsTailResult{}, nil
}
func (r *recorder) InvokeExtensionCommand(_ context.Context, sess string, p ExtInvokeParams) (ExtInvokeResult, error) {
	r.note("InvokeExtensionCommand", sess, p)
	return ExtInvokeResult{}, nil
}
func (r *recorder) ReloadExtensions(_ context.Context, sess string) (ExtReloadResult, error) {
	r.note("ReloadExtensions", sess, nil)
	return ExtReloadResult{}, nil
}
func (r *recorder) CardGroupsList(context.Context) (CardGroupsResult, error) {
	r.note("CardGroupsList", "", nil)
	return CardGroupsResult{}, nil
}
func (r *recorder) CardGroupSave(_ context.Context, p CardGroupSaveParams) (GroupView, error) {
	r.note("CardGroupSave", "", p)
	return GroupView{}, nil
}
func (r *recorder) CardGroupDelete(_ context.Context, p CardGroupDeleteParams) error {
	r.note("CardGroupDelete", "", p)
	return nil
}
func (r *recorder) CardGroupSetMembers(_ context.Context, p CardGroupSetMembersParams) (GroupView, error) {
	r.note("CardGroupSetMembers", "", p)
	return GroupView{}, nil
}
func (r *recorder) SessionGroupsList(context.Context) (SessionGroupsResult, error) {
	r.note("SessionGroupsList", "", nil)
	return SessionGroupsResult{}, nil
}
func (r *recorder) SessionGroupSave(_ context.Context, p SessionGroupSaveParams) (GroupView, error) {
	r.note("SessionGroupSave", "", p)
	return GroupView{}, nil
}
func (r *recorder) SessionGroupDelete(_ context.Context, p SessionGroupDeleteParams) error {
	r.note("SessionGroupDelete", "", p)
	return nil
}
func (r *recorder) SessionGroupSetMembers(_ context.Context, p SessionGroupSetMembersParams) (GroupView, error) {
	r.note("SessionGroupSetMembers", "", p)
	return GroupView{}, nil
}
func (r *recorder) ModelDefaultFor(_ context.Context, p DefaultForParams) (DefaultForResult, error) {
	r.note("ModelDefaultFor", "", p)
	return DefaultForResult{}, nil
}
func (r *recorder) CardMaxTokensSet(_ context.Context, p CardMaxTokensSetParams) error {
	r.note("CardMaxTokensSet", "", p)
	return nil
}
func (r *recorder) CardUserPersonaSet(_ context.Context, p CardUserPersonaSetParams) error {
	r.note("CardUserPersonaSet", "", p)
	return nil
}
func (r *recorder) CardSuggestModelSet(_ context.Context, p CardSuggestModelSetParams) error {
	r.note("CardSuggestModelSet", "", p)
	return nil
}
func (r *recorder) SuggestDefaultSet(_ context.Context, p SuggestDefaultSetParams) error {
	r.note("SuggestDefaultSet", "", p)
	return nil
}
func (r *recorder) CardModelSet(_ context.Context, p CardModelSetParams) error {
	r.note("CardModelSet", "", p)
	return nil
}

// dispatchCase is one verb, the params sent, and what must have happened.
type dispatchCase struct {
	method Method
	params any    // marshalled into the frame
	want   string // controller method that must fire
	args   any    // expected bound params (nil = don't assert)
}

const dispatchSess = "sess-42"

// Every case sends DISTINCT field values, so a struct bound from the wrong verb
// shows up as a mismatch rather than a coincidental zero-value match.
func dispatchCases() []dispatchCase {
	cases := []dispatchCase{
		// --- model params: default: used to fall through to Reset ---
		{MethodModelParams, ModelParamsParams{Provider: "anthropic", Model: "opus"}, "ModelParams", ModelParamsParams{Provider: "anthropic", Model: "opus"}},
		{MethodModelParamsSet, ModelParamsSetParams{Provider: "openai", Model: "gpt"}, "ModelParamsSet", nil},
		{MethodModelParamsReset, ModelParamsParams{Provider: "gemini", Model: "flash"}, "ModelParamsReset", ModelParamsParams{Provider: "gemini", Model: "flash"}},
		// models.add carries the SAME three wire fields as models.params.set, so this
		// case asserts the bound struct rather than passing nil. A table that bound
		// the sibling's type would deserialize identically from these bytes and still
		// record a call, and only the type in args tells the two apart.
		{MethodModelAdd, ModelAddParams{Provider: "workshop", Model: "invented-local", Values: map[string]string{"contextWindow": "262144"}}, "ModelAdd",
			ModelAddParams{Provider: "workshop", Model: "invented-local", Values: map[string]string{"contextWindow": "262144"}}},

		// --- tier ladder. The set case fills BOTH optional fields and the reset
		// case fills the optional rung: a params struct bound from the sibling
		// verb (all three lead with Provider) would otherwise match on the one
		// field they share.
		{MethodModelTiers, ModelTiersParams{Provider: "deepseek"}, "ModelTiers", ModelTiersParams{Provider: "deepseek"}},
		{MethodModelTiersSet, ModelTiersSetParams{Provider: "kimi", Rung: "strong", Model: "k3", Reasoning: "maximum"}, "ModelTiersSet",
			ModelTiersSetParams{Provider: "kimi", Rung: "strong", Model: "k3", Reasoning: "maximum"}},
		{MethodModelTiersReset, ModelTiersResetParams{Provider: "google", Rung: "medium"}, "ModelTiersReset",
			ModelTiersResetParams{Provider: "google", Rung: "medium"}},

		{MethodModelsRefresh, ModelsRefreshParams{Provider: "cpa"}, "ModelsRefresh", ModelsRefreshParams{Provider: "cpa"}},

		// The per-session thinking depth. "max" rather than a middle rung on
		// purpose: it is the one value that differs between the ladder's top two
		// spellings, so a params struct bound from the wrong verb cannot match
		// it by coincidence.
		{MethodSessionReasoning, ReasoningSetParams{Level: "max"}, "SetSessionReasoning", reasoningArgs{Level: "max"}},

		// --- cards: default: used to fall through to Delete ---
		{MethodCardsList, nil, "CardsList", nil},
		{MethodCardsGet, CardGetParams{ID: "kobeni"}, "CardsGet", CardGetParams{ID: "kobeni"}},
		{MethodCardsImport, CardImportParams{Path: "/imported.png"}, "CardsImport", nil},
		// Card carries a raw body: an empty RawMessage marshals to `null` and
		// returns as the four bytes "null", so send a real one and round-trip it.
		{
			MethodCardsEdit,
			CardEditParams{ID: "edited", Card: json.RawMessage(`{"name":"k"}`)},
			"CardsEdit",
			CardEditParams{ID: "edited", Card: json.RawMessage(`{"name":"k"}`)},
		},
		{
			MethodCardsDuplicate,
			CardDuplicateParams{ID: "copied", Name: "Kobeni (copy)"},
			"CardsDuplicate",
			CardDuplicateParams{ID: "copied", Name: "Kobeni (copy)"},
		},
		{MethodCardsExport, CardExportParams{ID: "exported"}, "CardsExport", CardExportParams{ID: "exported"}},
		{MethodCardsLint, CardLintParams{ID: "linted"}, "CardsLint", CardLintParams{ID: "linted"}},
		{MethodCardsDelete, CardDeleteParams{ID: "deleted"}, "CardsDelete", CardDeleteParams{ID: "deleted"}},
		{MethodCardsFavorite, CardFavoriteParams{ID: "fav", Favorite: true}, "CardFavorite", CardFavoriteParams{ID: "fav", Favorite: true}},
		{MethodCardsHistory, CardHistoryParams{ID: "historied"}, "CardsHistory", CardHistoryParams{ID: "historied"}},
		{
			MethodCardsRestore,
			CardRestoreParams{ID: "restored", Ref: "1700000000000"},
			"CardsRestore",
			CardRestoreParams{ID: "restored", Ref: "1700000000000"},
		},
		{
			MethodCardsRevision,
			CardRevisionParams{ID: "revised", Ref: "1700000000001"},
			"CardsRevision",
			CardRevisionParams{ID: "revised", Ref: "1700000000001"},
		},

		// --- personas: the arm the original incident was found on ---
		{MethodPersonasList, nil, "PersonasList", nil},
		{MethodPersonasGet, PersonaGetParams{Name: "kertoja"}, "PersonasGet", PersonaGetParams{Name: "kertoja"}},
		{MethodPersonasCreate, PersonaWriteParams{Name: "made"}, "PersonasCreate", PersonaWriteParams{Name: "made"}},
		{MethodPersonasEdit, PersonaEditParams{Ref: "changed"}, "PersonasEdit", PersonaEditParams{Ref: "changed"}},
		// The incident itself: delete must NOT arrive as an empty-bodied edit.
		{MethodPersonasDelete, PersonaDeleteParams{Name: "removed"}, "PersonasDelete", PersonaDeleteParams{Name: "removed"}},

		// --- backgrounds: default: used to fall through to Bind ---
		{MethodBackgroundsList, nil, "BackgroundsList", nil},
		{MethodBackgroundsImport, BackgroundImportParams{Path: "/bg-in.png"}, "BackgroundsImport", nil},
		{MethodBackgroundsDelete, BackgroundDeleteParams{ID: "bg-gone"}, "BackgroundsDelete", BackgroundDeleteParams{ID: "bg-gone"}},
		{MethodBackgroundBind, BackgroundBindParams{Background: "bg-bound"}, "BackgroundBind", BackgroundBindParams{Background: "bg-bound"}},
		{MethodBackgroundGenerate, BackgroundGenerateParams{Prompt: "a lantern-lit alley"}, "BackgroundsGenerate", BackgroundGenerateParams{Prompt: "a lantern-lit alley"}},

		// --- user personas: default: used to fall through to SetDefault ---
		{MethodUserPersonasList, nil, "UserPersonasList", nil},
		{MethodUserPersonaSave, UserPersonaView{Ref: "saved"}, "UserPersonaSave", nil},
		{MethodUserPersonaDelete, UserPersonaRef{Ref: "dropped"}, "UserPersonaDelete", UserPersonaRef{Ref: "dropped"}},
		{MethodUserPersonaSetDefault, UserPersonaRef{Ref: "defaulted"}, "UserPersonaSetDefault", UserPersonaRef{Ref: "defaulted"}},
		{MethodUserLineLengthSet, UserLineLengthSetParams{MaxTokens: 3000}, "UserLineLengthSet", UserLineLengthSetParams{MaxTokens: 3000}},

		// --- cast: the else-arm used to mean Remove ---
		{MethodCastAdd, CastMemberParams{Name: "added"}, "CastAdd", CastMemberParams{Name: "added"}},
		{MethodCastRemove, CastMemberParams{Name: "removed"}, "CastRemove", CastMemberParams{Name: "removed"}},

		// --- world / worlds: two defaults, Set and Delete ---
		{MethodWorldLorePut, WorldLorePutParams{Replace: "lore-in"}, "WorldLorePut", WorldLorePutParams{Replace: "lore-in"}},
		{MethodWorldLoreDelete, WorldLoreDeleteParams{Name: "lore-out"}, "WorldLoreDelete", WorldLoreDeleteParams{Name: "lore-out"}},
		{MethodWorldSet, WorldSetParams{Coordination: "shared"}, "WorldSet", WorldSetParams{Coordination: "shared"}},
		{MethodWorldsList, nil, "WorldsList", nil},
		{MethodWorldsSave, WorldSaveParams{Name: "w-saved"}, "WorldSave", WorldSaveParams{Name: "w-saved"}},
		{MethodWorldsUpdate, WorldUpdateParams{ID: "w-upd", Name: "renamed"}, "WorldUpdate", WorldUpdateParams{ID: "w-upd", Name: "renamed"}},
		{MethodWorldsSetCharacterModel, WorldSetCharacterModelParams{ID: "w-cm", Character: "Elira", Model: "gpt-5"}, "WorldSetCharacterModel", WorldSetCharacterModelParams{ID: "w-cm", Character: "Elira", Model: "gpt-5"}},
		{MethodWorldsSetModel, WorldSetModelParams{ID: "w-dm", Provider: "openai", Model: "gpt-5"}, "WorldSetModel", WorldSetModelParams{ID: "w-dm", Provider: "openai", Model: "gpt-5"}},
		{MethodWorldsExport, WorldExportParams{ID: "w-exp"}, "WorldsExport", WorldExportParams{ID: "w-exp"}},
		{MethodWorldsImport, WorldImportParams{Path: "/w-imp"}, "WorldsImport", nil},
		{MethodWorldsDelete, WorldDeleteParams{ID: "w-del"}, "WorldDelete", WorldDeleteParams{ID: "w-del"}},
		{MethodWorldsLorePut, WorldsLorePutParams{ID: "w-lp", Replace: "saved-lore-in"}, "WorldsLorePut", WorldsLorePutParams{ID: "w-lp", Replace: "saved-lore-in"}},
		{MethodWorldsLoreDelete, WorldsLoreDeleteParams{ID: "w-ld", Name: "saved-lore-out"}, "WorldsLoreDelete", WorldsLoreDeleteParams{ID: "w-ld", Name: "saved-lore-out"}},
		{MethodWorldsSet, WorldsSetParams{ID: "w-set", Coordination: "focus:Elira"}, "WorldsSet", WorldsSetParams{ID: "w-set", Coordination: "focus:Elira"}},
		{MethodWorldsAddCharacter, WorldsAddCharacterParams{ID: "w-add", Name: "Rilla", Ref: "rilla-abc123"}, "WorldsAddCharacter", WorldsAddCharacterParams{ID: "w-add", Name: "Rilla", Ref: "rilla-abc123"}},
		{MethodWorldsRemoveCharacter, WorldsRemoveCharacterParams{ID: "w-rm", Name: "Rilla"}, "WorldsRemoveCharacter", WorldsRemoveCharacterParams{ID: "w-rm", Name: "Rilla"}},
		{MethodWorldsEditCharacter, WorldsEditCharacterParams{ID: "w-ec", Character: "Rilla", Card: json.RawMessage(`{"name":"Rilla"}`)}, "WorldsEditCharacter", WorldsEditCharacterParams{ID: "w-ec", Character: "Rilla", Card: json.RawMessage(`{"name":"Rilla"}`)}},
		{MethodWorldsCreateCharacter, WorldsCreateCharacterParams{ID: "w-cc", Name: "Kira", Card: json.RawMessage(`{"name":"Kira"}`)}, "WorldsCreateCharacter", WorldsCreateCharacterParams{ID: "w-cc", Name: "Kira", Card: json.RawMessage(`{"name":"Kira"}`)}},
		{MethodCardGroupsList, nil, "CardGroupsList", nil},
		{MethodCardGroupSave, CardGroupSaveParams{Name: "cg-new"}, "CardGroupSave", CardGroupSaveParams{Name: "cg-new"}},
		{MethodCardGroupSetMembers, CardGroupSetMembersParams{ID: "cg-mem", Members: []string{"card-a"}}, "CardGroupSetMembers", CardGroupSetMembersParams{ID: "cg-mem", Members: []string{"card-a"}}},
		{MethodCardGroupDelete, CardGroupDeleteParams{ID: "cg-del"}, "CardGroupDelete", CardGroupDeleteParams{ID: "cg-del"}},
		{MethodSessionGroupsList, nil, "SessionGroupsList", nil},
		{MethodSessionGroupSave, SessionGroupSaveParams{Name: "sg-new"}, "SessionGroupSave", SessionGroupSaveParams{Name: "sg-new"}},
		{MethodSessionGroupSetMembers, SessionGroupSetMembersParams{ID: "sg-mem", Members: []string{"sess-a"}}, "SessionGroupSetMembers", SessionGroupSetMembersParams{ID: "sg-mem", Members: []string{"sess-a"}}},
		{MethodModelDefaultFor, DefaultForParams{Card: "card-dm"}, "ModelDefaultFor", DefaultForParams{Card: "card-dm"}},
		{MethodCardModelSet, CardModelSetParams{Card: "card-cm", Provider: "openai", Model: "gpt-5.6"}, "CardModelSet", CardModelSetParams{Card: "card-cm", Provider: "openai", Model: "gpt-5.6"}},
		{MethodCardMaxTokensSet, CardMaxTokensSetParams{Card: "card-cm", MaxTokens: 600}, "CardMaxTokensSet", CardMaxTokensSetParams{Card: "card-cm", MaxTokens: 600}},
		{MethodCardUserPersonaSet, CardUserPersonaSetParams{Card: "card-cm", Ref: "kira"}, "CardUserPersonaSet", CardUserPersonaSetParams{Card: "card-cm", Ref: "kira"}},
		{MethodCardSuggestModelSet, CardSuggestModelSetParams{Card: "card-cm", Provider: "p", Model: "m"}, "CardSuggestModelSet", CardSuggestModelSetParams{Card: "card-cm", Provider: "p", Model: "m"}},
		{MethodSuggestDefaultSet, SuggestDefaultSetParams{Provider: "p", Model: "m"}, "SuggestDefaultSet", SuggestDefaultSetParams{Provider: "p", Model: "m"}},
		{MethodSessionGroupDelete, SessionGroupDeleteParams{ID: "sg-del"}, "SessionGroupDelete", SessionGroupDeleteParams{ID: "sg-del"}},

		// --- directed authorship: the if-chain's trailing arm was PostLine ---
		{MethodPostLine, PostLineParams{Actor: "narrator", Text: "a line"}, "PostLine", PostLineParams{Actor: "narrator", Text: "a line"}},
		{MethodDirectTurn, DirectTurnParams{Text: "directed"}, "DirectTurn", DirectTurnParams{Text: "directed"}},
		{MethodTurnAdvance, nil, "AdvanceTurn", nil},

		// --- positional call sites: epoch/index/variant are three ints in a row,
		// and swapping any two is invisible to the compiler. ---
		{MethodVariantsPrune, VariantsPruneParams{Epoch: 3, Index: 5}, "PruneVariants", variantArgs{Epoch: 3, Index: 5}},
		{MethodVariantsDrop, VariantsDropParams{Epoch: 7, Index: 11, Variant: 2}, "DropVariant", variantArgs{Epoch: 7, Index: 11, Variant: 2}},
		// A third positional site: turn.continue unpacks p.Epoch out of its params.
		{MethodTurnContinue, TurnContinueParams{Epoch: 13}, "ContinueTurn", continueArgs{Epoch: 13}},

		// --- archive: three verbs behind one outer case, and restore is the one
		// that binds params. A default arm here would decode an archive frame as
		// a restore. ---
		{MethodSessionArchive, nil, "ArchiveSession", nil},
		{MethodSessionsArchived, nil, "ArchivedSessions", nil},
		{MethodSessionRestore, RestoreSessionParams{ID: "20260101-120000-aaaaaaaa"}, "RestoreSession", RestoreSessionParams{ID: "20260101-120000-aaaaaaaa"}},

		// --- workflows: two verbs behind one outer case, and get is the one that
		// binds params. Same trap as archive above. ---
		{MethodWorkflowsList, nil, "WorkflowRuns", nil},
		{MethodWorkflowsGet, WorkflowGetParams{ID: "wf_abc123"}, "WorkflowRun", WorkflowGetParams{ID: "wf_abc123"}},

		{MethodTimersList, nil, "TimerList", nil},
		{MethodGoalStart, GoalStartParams{Objective: "ship it", Check: "@ci", MaxTime: "4h"}, "GoalStart", GoalStartParams{Objective: "ship it", Check: "@ci", MaxTime: "4h"}},
		{MethodGoalStop, nil, "GoalStop", nil},
		{MethodGoalResume, nil, "GoalResume", nil},
		{MethodGoalGet, nil, "GoalGet", nil},

		// --- talkoot: eight verbs on one controller, and the id rides params
		// rather than the frame's sess. The four pairs with the same shape are
		// where a swapped arm would hide. ---
		{MethodTalkootList, nil, "Talkoots", nil},
		{MethodTalkootGet, TalkootRef{ID: "crew"}, "Talkoot", TalkootRef{ID: "crew"}},
		{MethodTalkootRoom, TalkootRoomParams{ID: "crew", Before: 40, Limit: 10}, "TalkootRoom", TalkootRoomParams{ID: "crew", Before: 40, Limit: 10}},
		{MethodTalkootInbox, TalkootRef{ID: "crew"}, "TalkootInbox", TalkootRef{ID: "crew"}},
		{MethodTalkootTrace, TalkootTraceParams{ID: "crew", Member: "helm"}, "TalkootTrace", TalkootTraceParams{ID: "crew", Member: "helm"}},
		{MethodTalkootProposals, TalkootProposalsParams{ID: "crew", All: true}, "TalkootProposals", TalkootProposalsParams{ID: "crew", All: true}},
		{MethodTalkootPropose, TalkootProposeParams{ID: "crew", By: "sothr", Undo: "01M3E7YRGWZ42BPP2J4AKG62B7"}, "ProposeTalkoot", TalkootProposeParams{ID: "crew", By: "sothr", Undo: "01M3E7YRGWZ42BPP2J4AKG62B7"}},
		{MethodTalkootDecide, TalkootDecideParams{ID: "crew", By: "sothr", Proposal: "p", Decision: "decline"}, "DecideTalkoot", TalkootDecideParams{ID: "crew", By: "sothr", Proposal: "p", Decision: "decline"}},
		{MethodTalkootKickoff, TalkootKickoffParams{ID: "crew", By: "sothr", Skip: true}, "KickoffTalkoot", TalkootKickoffParams{ID: "crew", By: "sothr", Skip: true}},
		{MethodTalkootCreate, TalkootCreateParams{ID: "crew", Text: "---"}, "CreateTalkoot", TalkootCreateParams{ID: "crew", Text: "---"}},
		{MethodTalkootTemplates, nil, "TalkootTemplates", nil},
		{MethodTalkootPreview, TalkootPreviewParams{Template: "coding", ID: "crew", Drop: []string{"kirjuri"}}, "PreviewTalkoot", TalkootPreviewParams{Template: "coding", ID: "crew", Drop: []string{"kirjuri"}}},
		{MethodTalkootRef, TalkootOpenRefParams{ID: "crew", Ref: "path:docs/plan.md"}, "OpenTalkootRef", TalkootOpenRefParams{ID: "crew", Ref: "path:docs/plan.md"}},
		{MethodTalkootNotes, TalkootRef{ID: "crew"}, "TalkootNotes", TalkootRef{ID: "crew"}},
		{MethodTalkootSaveTemplate, TalkootSaveTemplateParams{ID: "crew", Name: "my-crew"}, "SaveTalkootTemplate", TalkootSaveTemplateParams{ID: "crew", Name: "my-crew"}},
		{MethodTalkootWorker, TalkootWorkerParams{ID: "crew", Member: "jev"}, "TalkootWorker", TalkootWorkerParams{ID: "crew", Member: "jev"}},
		{MethodTalkootUpdate, TalkootUpdateParams{ID: "crew", By: "drew", Text: "---"}, "UpdateTalkoot", TalkootUpdateParams{ID: "crew", By: "drew", Text: "---"}},
		{MethodTalkootPost, TalkootPostParams{ID: "crew", By: "drew", Body: "go"}, "PostTalkoot", TalkootPostParams{ID: "crew", By: "drew", Body: "go"}},
		{MethodTalkootPause, TalkootPauseParams{ID: "crew", By: "drew", Member: "lead"}, "PauseTalkoot", TalkootPauseParams{ID: "crew", By: "drew", Member: "lead"}},
		{MethodTalkootResume, TalkootResumeParams{ID: "crew", By: "drew", Chain: "c1"}, "ResumeTalkoot", TalkootResumeParams{ID: "crew", By: "drew", Chain: "c1"}},
		{MethodTalkootWakeCancel, TalkootWakeCancelParams{ID: "crew", By: "drew", Wake: "01W"}, "CancelTalkootWake", TalkootWakeCancelParams{ID: "crew", By: "drew", Wake: "01W"}},
		{MethodTalkootRoutineSet, TalkootRoutineSetParams{ID: "crew", By: "drew", Routine: "01R", Action: "pause", Reason: "too noisy"}, "SetTalkootRoutine", TalkootRoutineSetParams{ID: "crew", By: "drew", Routine: "01R", Action: "pause", Reason: "too noisy"}},
		{MethodTalkootRecruit, TalkootRecruitParams{ID: "crew", Persona: "hautoja"}, "RecruitTalkoot", TalkootRecruitParams{ID: "crew", Persona: "hautoja"}},
		{MethodTalkootManager, nil, "ManagerTalkoot", nil},
		{MethodTalkootDrafts, nil, "TalkootDrafts", nil},
		{MethodTalkootDiscard, TalkootRef{ID: "lake"}, "DiscardTalkootDraft", TalkootRef{ID: "lake"}},

		// --- shared files: the same two-verbs-one-controller shape, and both are
		// session-scoped — a share belongs to the conversation that produced it,
		// so a frame's sess reaching the wrong one would hand a user another
		// session's deliverables. The sessionScoped check below covers that. ---
		{MethodSharedList, nil, "SharedFiles", nil},
		{MethodSharedFetch, SharedFileRef{ID: "shr_abc123"}, "SharedFileFetch", SharedFileRef{ID: "shr_abc123"}},

		// --- draft (optional, takes no params — it must still reach the right arm) ---
		{MethodSessionDiscardDraft, nil, "DiscardDraft", nil},

		// --- session state: a whole-document read, a tenant-scoped write ---
		{MethodSessionState, nil, "SessionState", nil},
		{MethodStatusGet, nil, "SessionStatus", nil},
		{
			MethodSessionSetComposer,
			ComposerDraft{Text: "the half-typed line", Source: ComposerSourceSuggestion},
			"SetComposerDraft",
			ComposerDraft{Text: "the half-typed line", Source: ComposerSourceSuggestion},
		},

		// --- export (optional; session-scoped, so the frame's sess must reach it) ---
		{MethodSessionsExport, SessionExportParams{Format: "markdown"}, "SessionsExport", SessionExportParams{Format: "markdown"}},

		// --- remaining optional controllers ---
		{MethodCastSpeak, CastSpeakParams{Actor: "speaker"}, "CastSpeak", CastSpeakParams{Actor: "speaker"}},
		{MethodNoteSet, NoteSetParams{Text: "a note"}, "NoteSet", NoteSetParams{Text: "a note"}},
		{MethodShellResult, ShellResultParams{Command: "git status", Output: "3 files changed"}, "ShellResult", ShellResultParams{Command: "git status", Output: "3 files changed"}},
		{MethodUserBind, UserBindParams{Name: "bound"}, "UserBind", UserBindParams{Name: "bound"}},
		{MethodSuggestReply, SuggestParams{}, "SuggestReply", nil},
		// on_demand decides what the daemon tells the model about who asked, so a
		// dropped param would silently downgrade every explicit /nextstep into an
		// idle one — bound args asserted, not just the arm reached.
		{MethodSuggestNextStep, NextStepParams{OnDemand: true}, "SuggestNextStep", NextStepParams{OnDemand: true}},
		{MethodCardsDoctor, DoctorParams{ID: "checked"}, "CardsDoctor", DoctorParams{ID: "checked"}},
		{MethodSessionsDoctor, SessionDoctorParams{}, "SessionsDoctor", nil},
		{MethodWorldsDoctor, WorldDoctorParams{ID: "w-doc", Steer: "give her a rival"}, "WorldsDoctor", WorldDoctorParams{ID: "w-doc", Steer: "give her a rival"}},
		{MethodSessionsNextScene, NextSceneParams{Title: "scene 2"}, "SessionsNextScene", nil},
		{MethodSessionsRealize, RealizeParams{}, "SessionsRealize", nil},
		{MethodAuthLoginStart, AuthLoginStartParams{Provider: "anthropic"}, "AuthLoginStart", AuthLoginStartParams{Provider: "anthropic"}},
		{MethodAuthLoginSubmit, AuthLoginSubmitParams{}, "AuthLoginSubmit", nil},
		{MethodAuthLoginCancel, AuthFlowRef{}, "AuthLoginCancel", nil},
		{MethodAuthLogout, AuthLogoutParams{Provider: "openai"}, "AuthLogout", AuthLogoutParams{Provider: "openai"}},
		{MethodAuthEndpointRemove, AuthEndpointRemoveParams{}, "AuthEndpointRemove", nil},

		// --- secrets: grant and revoke both carry {principal, scope} and differ
		// only by a mode, so a swapped pair of entries binds cleanly and inverts
		// what the verb MEANS. Distinct values in every field is what makes that
		// legible here rather than in an audit log. ---
		{MethodSecretsStatus, nil, "SecretsStatus", nil},
		{MethodSecretsList, nil, "SecretsList", nil},
		{MethodSecretsGrant, SecretsGrantParams{Principal: "remote:builder-3", Scope: "core:provider.anthropic", Mode: "use", TTL: "720h"},
			"SecretsGrant", SecretsGrantParams{Principal: "remote:builder-3", Scope: "core:provider.anthropic", Mode: "use", TTL: "720h"}},
		{MethodSecretsRevoke, SecretsRevokeParams{Principal: "ext:memory", Scope: "conn:matrix"},
			"SecretsRevoke", SecretsRevokeParams{Principal: "ext:memory", Scope: "conn:matrix"}},
		{MethodSecretsForget, SecretsForgetParams{Scope: "conn:discord-ext", Purge: true},
			"SecretsForget", SecretsForgetParams{Scope: "conn:discord-ext", Purge: true}},

		{MethodReplayState, nil, "ReplayState", nil},

		// --- sandbox, skills, log tail, and extension host ---
		{MethodSandboxJail, SandboxJailParams{Always: true}, "Jail", SandboxJailParams{Always: true}},
		{MethodSandboxUnjail, SandboxUnjailParams{Always: true}, "Unjail", SandboxUnjailParams{Always: true}},
		{MethodSkillsList, nil, "ListSkills", nil},
		{MethodSkillsReload, nil, "ReloadSkills", nil},
		{MethodSkillsReloadPrompt, nil, "ReloadSkillsPrompt", nil},
		{MethodLogsTail, LogsTailParams{Kind: "ext", Name: "demo"}, "ReadLogTail", LogsTailParams{Kind: "ext", Name: "demo"}},
		{MethodExtensionsInvoke, ExtInvokeParams{Name: "todo", Args: "list"}, "InvokeExtensionCommand", ExtInvokeParams{Name: "todo", Args: "list"}},
		{MethodExtensionsReload, nil, "ReloadExtensions", nil},
	}
	// The mandatory WorkspaceService surface runs through the same assertions;
	// see dispatch_mandatory_test.go for why its singleton arms still need them.
	return append(cases, mandatoryDispatchCases()...)
}

// allGroups is every negotiable group, so group gating never masks a dispatch
// bug as an "unsupported" answer.
func allGroups() Contract {
	return Contract{
		Protocol: Protocol,
		Groups:   []Group{GroupConversation, GroupSession, GroupControl, GroupReplay, GroupAuth, GroupSecrets, GroupTalkoot},
	}
}

func TestDispatchBindsEachVerbsOwnParams(t *testing.T) {
	for _, tc := range dispatchCases() {
		t.Run(string(tc.method), func(t *testing.T) {
			rec := &recorder{fakeSvc: &fakeSvc{}}
			var replies []Frame
			s := &serveState{
				authority: capAll, // these exercise DISPATCH, not authority
				svc:       rec,
				contract:  allGroups(),
				write:     func(f Frame) error { replies = append(replies, f); return nil },
				subs:      map[string]context.CancelFunc{},
			}

			raw, err := json.Marshal(tc.params)
			if err != nil {
				t.Fatalf("marshal params: %v", err)
			}
			if tc.params == nil {
				raw = nil
			}
			s.handle(context.Background(), Frame{
				Kind: KindCmd, ID: 1, Sess: dispatchSess, Method: tc.method, Params: raw,
			})

			// An unsupported/bad-request answer means the arm never ran; say so
			// loudly rather than failing on an empty `called`.
			for _, f := range replies {
				if f.Error != nil {
					t.Fatalf("%s answered %s: %s", tc.method, f.Error.Code, f.Error.Message)
				}
			}
			if rec.called != tc.want {
				t.Fatalf("%s dispatched to %q, want %q", tc.method, rec.called, tc.want)
			}
			if tc.args != nil && !reflect.DeepEqual(rec.args, tc.args) {
				t.Fatalf("%s bound %#v, want %#v", tc.method, rec.args, tc.args)
			}
		})
	}
}

// A session-scoped verb must receive the frame's session. Passing "" (or another
// session) would apply a World rebind, a cast removal or a posted line to the
// wrong conversation — and every one of those is silent.
func TestDispatchForwardsTheFrameSession(t *testing.T) {
	sessionScoped := map[string]bool{
		"BackgroundBind": true, "CastAdd": true, "CastRemove": true, "CastSpeak": true,
		"PostLine": true, "DirectTurn": true, "AdvanceTurn": true, "NoteSet": true,
		"UserBind": true, "WorldLorePut": true, "WorldLoreDelete": true, "WorldSet": true,
		"WorldSave": true, "PruneVariants": true, "DropVariant": true, "SuggestReply": true,
		"SuggestNextStep": true,
		"SessionsDoctor":  true, "SessionsNextScene": true, "ReplayState": true,
		"SessionsExport": true,

		// The mandatory surface's session-scoped verbs. Everything that mutates or
		// reads ONE conversation belongs here; the four that are deliberately
		// workspace-wide (Catalog, ListFiles, AuthProviders, SetFavoriteModel,
		// SetDefaultModel, Trust, Untrust, Restart, Sessions, CreateSession) are
		// absent because serve.go passes them no session on purpose.
		"Prompt": true, "Queue": true, "SetQueue": true, "Cancel": true,
		"Compact": true, "Clear": true, "EditMessage": true, "DeleteMessage": true,
		"SwipeTurn": true, "SwipeMessage": true, "RetryTurn": true, "Approve": true,
		"Answer": true, "ResumeSession": true, "ForkSession": true,
		"RenameSession": true, "GenerateSessionTitle": true, "DeleteSession": true,
		"Usage": true, "UsageSnapshot": true, "ListResets": true, "ConsumeReset": true,
		"SideChatOpen": true, "SideChatAsk": true, "SideChatClose": true,
		"Context": true, "Node": true, "History": true, "Reveal": true,
		"Surfaces": true, "Surface": true, "SurfaceAction": true,
		"Models": true, "SwitchModel": true, "ReplayControl": true,
		"SharedFiles": true, "SharedFileFetch": true,
		"ListSkills": true, "ReloadSkills": true, "ReloadSkillsPrompt": true,
		"InvokeExtensionCommand": true, "ReloadExtensions": true,
	}
	for _, tc := range dispatchCases() {
		if !sessionScoped[tc.want] {
			continue
		}
		t.Run(string(tc.method), func(t *testing.T) {
			rec := &recorder{fakeSvc: &fakeSvc{}}
			s := &serveState{
				authority: capAll, // these exercise DISPATCH, not authority
				svc:       rec, contract: allGroups(),
				write: func(Frame) error { return nil },
				subs:  map[string]context.CancelFunc{},
			}
			raw, _ := json.Marshal(tc.params)
			if tc.params == nil {
				raw = nil
			}
			s.handle(context.Background(), Frame{
				Kind: KindCmd, ID: 1, Sess: dispatchSess, Method: tc.method, Params: raw,
			})
			if rec.sess != dispatchSess {
				t.Fatalf("%s forwarded session %q, want %q", tc.method, rec.sess, dispatchSess)
			}
		})
	}
}

// notCovered records the verbs this table deliberately does not drive, each with
// a reason — the shape forwarder_complete_test.go uses. Together with the table
// it must account for EVERY Method constant, so a new verb cannot quietly join
// neither set.
var notCovered = map[Method]string{
	// The two verbs that are not a service call at all. Both are answered by
	// serveState itself — subscribe spawns the session's event pump and registers
	// a cancel in s.subs; unsubscribe cancels it — so there is no controller
	// method for the recorder to observe and nothing this table could assert.
	// wire_test.go round-trips both against a live pump, which is the only place
	// their behaviour is visible.
	MethodSubscribe:   "not a service call — serveState owns the pump; wire_test round-trips it",
	MethodUnsubscribe: "not a service call — cancels the pump registered by subscribe",

	// One verb, two destinations, chosen from the payload: this table is keyed by
	// method and cannot hold both rows. TestTurnSwipeRoutesByIndexPresence drives
	// both branches (dispatch_mandatory_test.go).
	MethodTurnSwipe: "routes to two methods by payload — see TestTurnSwipeRoutesByIndexPresence",

	// The tenants group is not on this carrier AT ALL, and that is the security
	// property rather than an omission — a WorkspaceService that served it would
	// put the admin surface inside the thing being administered. The supervisor
	// answers these on its own connection (tenant.ServeAdmin), and
	// TestTenantsVerbsAreNotOnAWorkspaceCarrier asserts the absence from this
	// side. See ctrlproto/tenants.go and docs/proposals/daemon-access-auth.md D8.
	MethodTenantsList:    "served by tenant.ServeAdmin, never by a WorkspaceService",
	MethodTenantsSuspend: "served by tenant.ServeAdmin, never by a WorkspaceService",
	MethodTenantsResume:  "served by tenant.ServeAdmin, never by a WorkspaceService",
}

// methodValues parses methods.go for `MethodX Method = "verb"`, returning
// constant name → wire value. methodConstants (methods_complete_test.go) reads
// only the names; the completeness check below needs the values too.
func methodValues(t *testing.T) map[string]Method {
	t.Helper()
	f, err := parser.ParseFile(token.NewFileSet(), "methods.go", nil, 0)
	if err != nil {
		t.Fatalf("parse methods.go: %v", err)
	}
	out := map[string]Method{}
	for _, d := range f.Decls {
		gd, ok := d.(*ast.GenDecl)
		if !ok || gd.Tok != token.CONST {
			continue
		}
		for _, spec := range gd.Specs {
			vs, ok := spec.(*ast.ValueSpec)
			if !ok {
				continue
			}
			if id, ok := vs.Type.(*ast.Ident); !ok || id.Name != "Method" {
				continue
			}
			for i, n := range vs.Names {
				if i >= len(vs.Values) {
					continue
				}
				lit, ok := vs.Values[i].(*ast.BasicLit)
				if !ok || lit.Kind != token.STRING {
					continue
				}
				v, err := strconv.Unquote(lit.Value)
				if err != nil {
					continue
				}
				out[n.Name] = Method(v)
			}
		}
	}
	if len(out) < 10 {
		t.Fatalf("found only %d Method values; the parse is not seeing them", len(out))
	}
	return out
}

func TestDispatchTableAccountsForEveryMethod(t *testing.T) {
	covered := map[Method]bool{}
	for _, tc := range dispatchCases() {
		if covered[tc.method] {
			t.Fatalf("duplicate case for %s", tc.method)
		}
		covered[tc.method] = true
	}
	var missing []string
	for name, m := range methodValues(t) {
		if covered[m] || notCovered[m] != "" {
			continue
		}
		missing = append(missing, fmt.Sprintf("%s (%q)", name, m))
	}
	sort.Strings(missing)
	if len(missing) > 0 {
		t.Fatalf("verbs in neither the dispatch table nor notCovered — add a case, or an "+
			"entry saying why it needs none:\n  %v", missing)
	}
}
