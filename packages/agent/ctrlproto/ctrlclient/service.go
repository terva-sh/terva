package ctrlclient

import (
	"context"

	"terva.sh/terva/packages/agent/ctrlproto"
	"terva.sh/terva/packages/core"
	"terva.sh/terva/packages/core/permission"
)

// Service is a [ctrlproto.WorkspaceService] view over a [Client]: the same
// interface the in-process carrier satisfies, marshalled over the wire. It is
// the seam that lets a frontend written against WorkspaceService (the TUI)
// drive a remote daemon without knowing it — the inverse of ServeConn's
// dispatch switch, method for method.
//
// Every method inherits the client's reliability contract: fail-fast
// [ErrNotConnected] when down, [ErrDisconnected] for calls in flight across a
// drop, and server failures as *[ctrlproto.Error] with wire codes preserved.
type Service struct {
	c *Client
}

// Service returns the client's WorkspaceService view.
func (c *Client) Service() *Service { return &Service{c: c} }

var _ ctrlproto.WorkspaceService = (*Service)(nil)

// --- conversation group ---

func (s *Service) Prompt(ctx context.Context, sess string, p ctrlproto.PromptParams) error {
	return s.c.Call(ctx, sess, ctrlproto.MethodPrompt, p, nil)
}

func (s *Service) Queue(ctx context.Context, sess string, p ctrlproto.QueueParams) error {
	return s.c.Call(ctx, sess, ctrlproto.MethodQueue, p, nil)
}

func (s *Service) SetQueue(ctx context.Context, sess string, p ctrlproto.QueueSetParams) error {
	return s.c.Call(ctx, sess, ctrlproto.MethodQueueSet, p, nil)
}

func (s *Service) SendQueued(ctx context.Context, sess string, p ctrlproto.QueueSendParams) error {
	return s.c.Call(ctx, sess, ctrlproto.MethodQueueSend, p, nil)
}

func (s *Service) Cancel(ctx context.Context, sess string) error {
	return s.c.Call(ctx, sess, ctrlproto.MethodCancel, nil, nil)
}

func (s *Service) Compact(ctx context.Context, sess string) error {
	return s.c.Call(ctx, sess, ctrlproto.MethodCompact, nil, nil)
}

func (s *Service) Clear(ctx context.Context, sess string) error {
	return s.c.Call(ctx, sess, ctrlproto.MethodClear, nil, nil)
}

func (s *Service) EditMessage(ctx context.Context, sess string, epoch uint64, index int, text string) error {
	return s.c.Call(ctx, sess, ctrlproto.MethodMessageEdit, ctrlproto.MessageEditParams{Epoch: epoch, Index: index, Text: text}, nil)
}

func (s *Service) DeleteMessage(ctx context.Context, sess string, epoch uint64, index int) error {
	return s.c.Call(ctx, sess, ctrlproto.MethodMessageDelete, ctrlproto.MessageDeleteParams{Epoch: epoch, Index: index}, nil)
}

func (s *Service) SwipeTurn(ctx context.Context, sess string, epoch uint64, variant int) error {
	return s.c.Call(ctx, sess, ctrlproto.MethodTurnSwipe, ctrlproto.TurnSwipeParams{Epoch: epoch, Variant: variant}, nil)
}

func (s *Service) SwipeMessage(ctx context.Context, sess string, epoch uint64, index, variant int) error {
	return s.c.Call(ctx, sess, ctrlproto.MethodTurnSwipe, ctrlproto.TurnSwipeParams{Epoch: epoch, Variant: variant, Index: &index}, nil)
}

func (s *Service) RetryTurn(ctx context.Context, sess string, p ctrlproto.TurnRetryParams) error {
	return s.c.Call(ctx, sess, ctrlproto.MethodTurnRetry, p, nil)
}

func (s *Service) ResumeTurn(ctx context.Context, sess string, p ctrlproto.TurnResumeParams) error {
	return s.c.Call(ctx, sess, ctrlproto.MethodTurnResume, p, nil)
}

func (s *Service) ForkSession(ctx context.Context, sess string, fromIndex int) (ctrlproto.SessionInfo, error) {
	var r ctrlproto.SessionResult
	err := s.c.Call(ctx, sess, ctrlproto.MethodSessionFork, ctrlproto.SessionForkParams{FromIndex: fromIndex}, &r)
	return r.Session, err
}

func (s *Service) Approve(ctx context.Context, sess, callID string, d permission.ConfirmDecision) error {
	return s.c.Call(ctx, sess, ctrlproto.MethodApprove, ctrlproto.ApproveParams{
		CallID: callID, Decision: ctrlproto.DecisionFromCore(d),
	}, nil)
}

func (s *Service) Answer(ctx context.Context, sess, askID string, answers []core.UserAnswer) error {
	p := ctrlproto.AnswerParams{AskID: askID}
	for _, a := range answers {
		p.Answers = append(p.Answers, ctrlproto.AnswerFromCore(a))
	}
	// Mirror the first answer into the singular field too, so a daemon
	// built before question sets still resolves a one-question ask
	// instead of reading an empty Answer and delivering a blank reply.
	if len(answers) > 0 {
		p.Answer = ctrlproto.AnswerFromCore(answers[0])
	}
	return s.c.Call(ctx, sess, ctrlproto.MethodAnswer, p, nil)
}

func (s *Service) Subscribe(ctx context.Context, sess string) (<-chan ctrlproto.Event, error) {
	return s.c.Subscribe(ctx, sess)
}

// --- session group ---

func (s *Service) Sessions(ctx context.Context) ([]ctrlproto.SessionInfo, error) {
	var r ctrlproto.SessionsResult
	err := s.c.Call(ctx, "", ctrlproto.MethodSessionsList, nil, &r)
	return r.Sessions, err
}

func (s *Service) CreateSession(ctx context.Context, opts ctrlproto.CreateOpts) (ctrlproto.SessionInfo, error) {
	var r ctrlproto.SessionResult
	err := s.c.Call(ctx, "", ctrlproto.MethodSessionCreate, opts, &r)
	return r.Session, err
}

func (s *Service) ResumeSession(ctx context.Context, sess string) (ctrlproto.SessionInfo, error) {
	var r ctrlproto.SessionResult
	err := s.c.Call(ctx, sess, ctrlproto.MethodSessionResume, nil, &r)
	return r.Session, err
}

func (s *Service) RenameSession(ctx context.Context, sess, title string) error {
	return s.c.Call(ctx, sess, ctrlproto.MethodSessionRename, ctrlproto.RenameParams{Title: title}, nil)
}

func (s *Service) GenerateSessionTitle(ctx context.Context, sess string) (string, error) {
	var r ctrlproto.GenerateTitleResult
	err := s.c.Call(ctx, sess, ctrlproto.MethodSessionGenerateTitle, nil, &r)
	return r.Title, err
}

func (s *Service) DeleteSession(ctx context.Context, sess string) error {
	return s.c.Call(ctx, sess, ctrlproto.MethodSessionDelete, nil, nil)
}

var _ ctrlproto.SessionArchiveController = (*Service)(nil)

// The archive group. An attached TUI drives these over the wire; the in-process
// TUI reaches the identical methods on the Workspace with no serialization.

func (s *Service) ArchiveSession(ctx context.Context, sess string) (ctrlproto.ArchivedSessionInfo, error) {
	var r ctrlproto.ArchivedSessionInfo
	err := s.c.Call(ctx, sess, ctrlproto.MethodSessionArchive, nil, &r)
	return r, err
}

func (s *Service) ArchivedSessions(ctx context.Context) ([]ctrlproto.ArchivedSessionInfo, error) {
	var r ctrlproto.ArchivedSessionsResult
	err := s.c.Call(ctx, "", ctrlproto.MethodSessionsArchived, nil, &r)
	return r.Sessions, err
}

func (s *Service) RestoreSession(ctx context.Context, p ctrlproto.RestoreSessionParams) (ctrlproto.SessionInfo, error) {
	var r ctrlproto.SessionInfo
	err := s.c.Call(ctx, "", ctrlproto.MethodSessionRestore, p, &r)
	return r, err
}

var _ ctrlproto.SessionStateController = (*Service)(nil)

// The session state sidecar (the composer draft). FORWARDED rather than
// exempted, unlike the other optional controllers on the not-forwarded list:
// those are Stage surfaces a terminal has no UI for, whereas the draft belongs
// to the composer the TUI already has. An attached TUI that could not reach
// these two verbs would keep a private draft the daemon never sees, which is
// the exact split the sidecar exists to close.

func (s *Service) SessionState(ctx context.Context, sess string) (ctrlproto.SessionStateResult, error) {
	var r ctrlproto.SessionStateResult
	err := s.c.Call(ctx, sess, ctrlproto.MethodSessionState, nil, &r)
	return r, err
}

func (s *Service) SetComposerDraft(ctx context.Context, sess string, p ctrlproto.ComposerDraft) error {
	return s.c.Call(ctx, sess, ctrlproto.MethodSessionSetComposer, p, nil)
}

var _ ctrlproto.WorkflowsController = (*Service)(nil)

// The workflow dashboard, read-only. Session-independent: a run belongs to the
// workspace, not to whichever session happens to be open, so both calls pass an
// empty sess like the archive listing above does.

func (s *Service) WorkflowRuns(ctx context.Context) ([]ctrlproto.WorkflowRunInfo, error) {
	var r ctrlproto.WorkflowRunsResult
	err := s.c.Call(ctx, "", ctrlproto.MethodWorkflowsList, nil, &r)
	return r.Runs, err
}

func (s *Service) WorkflowRun(ctx context.Context, p ctrlproto.WorkflowGetParams) (ctrlproto.WorkflowRunView, error) {
	var r ctrlproto.WorkflowRunView
	err := s.c.Call(ctx, "", ctrlproto.MethodWorkflowsGet, p, &r)
	return r, err
}

var _ ctrlproto.TimersController = (*Service)(nil)

// TimerList reads the remote daemon's timers. It passes an empty sess, because
// a timer belongs to the daemon and to no session.
func (s *Service) TimerList(ctx context.Context) (ctrlproto.TimersResult, error) {
	var r ctrlproto.TimersResult
	err := s.c.Call(ctx, "", ctrlproto.MethodTimersList, nil, &r)
	return r, err
}

var _ ctrlproto.GoalController = (*Service)(nil)

// The goal verbs act on the session they name.

func (s *Service) GoalStart(ctx context.Context, sess string, p ctrlproto.GoalStartParams) (ctrlproto.GoalResult, error) {
	var r ctrlproto.GoalResult
	err := s.c.Call(ctx, sess, ctrlproto.MethodGoalStart, p, &r)
	return r, err
}

func (s *Service) GoalStop(ctx context.Context, sess string) (ctrlproto.GoalResult, error) {
	var r ctrlproto.GoalResult
	err := s.c.Call(ctx, sess, ctrlproto.MethodGoalStop, nil, &r)
	return r, err
}

func (s *Service) GoalResume(ctx context.Context, sess string) (ctrlproto.GoalResult, error) {
	var r ctrlproto.GoalResult
	err := s.c.Call(ctx, sess, ctrlproto.MethodGoalResume, nil, &r)
	return r, err
}

func (s *Service) GoalGet(ctx context.Context, sess string) (ctrlproto.GoalResult, error) {
	var r ctrlproto.GoalResult
	err := s.c.Call(ctx, sess, ctrlproto.MethodGoalGet, nil, &r)
	return r, err
}

var _ ctrlproto.TalkootController = (*Service)(nil)

// Talkoots, when the daemon advertised GroupTalkoot. A talkoot is not a
// session, so every call passes an empty sess and the id rides params.

func (s *Service) Talkoots(ctx context.Context) ([]ctrlproto.TalkootSummary, error) {
	var r ctrlproto.TalkootListResult
	err := s.c.Call(ctx, "", ctrlproto.MethodTalkootList, nil, &r)
	return r.Talkoots, err
}

func (s *Service) Talkoot(ctx context.Context, p ctrlproto.TalkootRef) (ctrlproto.TalkootView, error) {
	var r ctrlproto.TalkootView
	err := s.c.Call(ctx, "", ctrlproto.MethodTalkootGet, p, &r)
	return r, err
}

func (s *Service) TalkootRoom(ctx context.Context, p ctrlproto.TalkootRoomParams) (ctrlproto.TalkootRoomPage, error) {
	var r ctrlproto.TalkootRoomPage
	err := s.c.Call(ctx, "", ctrlproto.MethodTalkootRoom, p, &r)
	return r, err
}

func (s *Service) TalkootInbox(ctx context.Context, p ctrlproto.TalkootRef) (ctrlproto.TalkootInboxResult, error) {
	var r ctrlproto.TalkootInboxResult
	err := s.c.Call(ctx, "", ctrlproto.MethodTalkootInbox, p, &r)
	return r, err
}

func (s *Service) SaveTalkootTemplate(ctx context.Context, p ctrlproto.TalkootSaveTemplateParams) (ctrlproto.TalkootTemplate, error) {
	var r ctrlproto.TalkootTemplate
	err := s.c.Call(ctx, "", ctrlproto.MethodTalkootSaveTemplate, p, &r)
	return r, err
}

func (s *Service) TalkootNotes(ctx context.Context, p ctrlproto.TalkootRef) (ctrlproto.TalkootNotesResult, error) {
	var r ctrlproto.TalkootNotesResult
	err := s.c.Call(ctx, "", ctrlproto.MethodTalkootNotes, p, &r)
	return r, err
}

func (s *Service) TalkootTrace(ctx context.Context, p ctrlproto.TalkootTraceParams) (ctrlproto.TalkootTraceResult, error) {
	var r ctrlproto.TalkootTraceResult
	err := s.c.Call(ctx, "", ctrlproto.MethodTalkootTrace, p, &r)
	return r, err
}

func (s *Service) ProposeTalkoot(ctx context.Context, p ctrlproto.TalkootProposeParams) (ctrlproto.TalkootProposal, error) {
	var r ctrlproto.TalkootProposal
	err := s.c.Call(ctx, "", ctrlproto.MethodTalkootPropose, p, &r)
	return r, err
}

func (s *Service) TalkootProposals(ctx context.Context, p ctrlproto.TalkootProposalsParams) (ctrlproto.TalkootProposalsResult, error) {
	var r ctrlproto.TalkootProposalsResult
	err := s.c.Call(ctx, "", ctrlproto.MethodTalkootProposals, p, &r)
	return r, err
}

func (s *Service) DecideTalkoot(ctx context.Context, p ctrlproto.TalkootDecideParams) (ctrlproto.TalkootProposal, error) {
	var r ctrlproto.TalkootProposal
	err := s.c.Call(ctx, "", ctrlproto.MethodTalkootDecide, p, &r)
	return r, err
}

func (s *Service) KickoffTalkoot(ctx context.Context, p ctrlproto.TalkootKickoffParams) (ctrlproto.TalkootKickoff, error) {
	var r ctrlproto.TalkootKickoff
	err := s.c.Call(ctx, "", ctrlproto.MethodTalkootKickoff, p, &r)
	return r, err
}

func (s *Service) TalkootTemplates(ctx context.Context) (ctrlproto.TalkootTemplatesResult, error) {
	var r ctrlproto.TalkootTemplatesResult
	err := s.c.Call(ctx, "", ctrlproto.MethodTalkootTemplates, nil, &r)
	return r, err
}

func (s *Service) PreviewTalkoot(ctx context.Context, p ctrlproto.TalkootPreviewParams) (ctrlproto.TalkootPreview, error) {
	var r ctrlproto.TalkootPreview
	err := s.c.Call(ctx, "", ctrlproto.MethodTalkootPreview, p, &r)
	return r, err
}

func (s *Service) OpenTalkootRef(ctx context.Context, p ctrlproto.TalkootOpenRefParams) (ctrlproto.TalkootRefText, error) {
	var r ctrlproto.TalkootRefText
	err := s.c.Call(ctx, "", ctrlproto.MethodTalkootRef, p, &r)
	return r, err
}

func (s *Service) TalkootWorker(ctx context.Context, p ctrlproto.TalkootWorkerParams) (ctrlproto.TaskInfo, error) {
	var r ctrlproto.TaskInfo
	err := s.c.Call(ctx, "", ctrlproto.MethodTalkootWorker, p, &r)
	return r, err
}

func (s *Service) CreateTalkoot(ctx context.Context, p ctrlproto.TalkootCreateParams) (ctrlproto.TalkootView, error) {
	var r ctrlproto.TalkootView
	err := s.c.Call(ctx, "", ctrlproto.MethodTalkootCreate, p, &r)
	return r, err
}

func (s *Service) UpdateTalkoot(ctx context.Context, p ctrlproto.TalkootUpdateParams) (ctrlproto.TalkootView, error) {
	var r ctrlproto.TalkootView
	err := s.c.Call(ctx, "", ctrlproto.MethodTalkootUpdate, p, &r)
	return r, err
}

func (s *Service) PostTalkoot(ctx context.Context, p ctrlproto.TalkootPostParams) (ctrlproto.TalkootEnvelope, error) {
	var r ctrlproto.TalkootEnvelope
	err := s.c.Call(ctx, "", ctrlproto.MethodTalkootPost, p, &r)
	return r, err
}

func (s *Service) RecruitTalkoot(ctx context.Context, p ctrlproto.TalkootRecruitParams) (ctrlproto.SessionInfo, error) {
	var r ctrlproto.SessionResult
	err := s.c.Call(ctx, "", ctrlproto.MethodTalkootRecruit, p, &r)
	return r.Session, err
}

func (s *Service) ManagerTalkoot(ctx context.Context) (ctrlproto.SessionInfo, error) {
	var r ctrlproto.SessionResult
	err := s.c.Call(ctx, "", ctrlproto.MethodTalkootManager, nil, &r)
	return r.Session, err
}

func (s *Service) TalkootDrafts(ctx context.Context) (ctrlproto.TalkootDraftsResult, error) {
	var r ctrlproto.TalkootDraftsResult
	err := s.c.Call(ctx, "", ctrlproto.MethodTalkootDrafts, nil, &r)
	return r, err
}

func (s *Service) DiscardTalkootDraft(ctx context.Context, p ctrlproto.TalkootRef) error {
	return s.c.Call(ctx, "", ctrlproto.MethodTalkootDiscard, p, nil)
}

func (s *Service) PauseTalkoot(ctx context.Context, p ctrlproto.TalkootPauseParams) error {
	return s.c.Call(ctx, "", ctrlproto.MethodTalkootPause, p, nil)
}

func (s *Service) ResumeTalkoot(ctx context.Context, p ctrlproto.TalkootResumeParams) error {
	return s.c.Call(ctx, "", ctrlproto.MethodTalkootResume, p, nil)
}

func (s *Service) CancelTalkootWake(ctx context.Context, p ctrlproto.TalkootWakeCancelParams) error {
	return s.c.Call(ctx, "", ctrlproto.MethodTalkootWakeCancel, p, nil)
}

func (s *Service) SetTalkootRoutine(ctx context.Context, p ctrlproto.TalkootRoutineSetParams) (ctrlproto.TalkootRoutines, error) {
	var out ctrlproto.TalkootRoutines
	err := s.c.Call(ctx, "", ctrlproto.MethodTalkootRoutineSet, p, &out)
	return out, err
}

var _ ctrlproto.SharedFilesController = (*Service)(nil)

// The files an agent handed to the user, read-only. SESSION-scoped, unlike the
// workflow pair above: a share belongs to the conversation that produced it,
// and the daemon resolves an id only within the session the frame names.
//
// This forwarder is what makes the TUI's shared-file surface work over `terva
// attach` rather than only in-process. It also makes the remote case the honest
// one: a listing's Path names the DAEMON's disk, so a remote client ignores it
// and calls SharedFileFetch, which is the only route to the bytes from another
// machine.

func (s *Service) SharedFiles(ctx context.Context, sess string) ([]ctrlproto.SharedFileEntry, error) {
	var r ctrlproto.SharedFilesResult
	err := s.c.Call(ctx, sess, ctrlproto.MethodSharedList, nil, &r)
	return r.Files, err
}

func (s *Service) SharedFileFetch(ctx context.Context, sess string, p ctrlproto.SharedFileRef) (ctrlproto.SharedFileContent, error) {
	var r ctrlproto.SharedFileContent
	err := s.c.Call(ctx, sess, ctrlproto.MethodSharedFetch, p, &r)
	return r, err
}

func (s *Service) Usage(ctx context.Context, sess string) (core.WireUsage, error) {
	var r ctrlproto.UsageResult
	err := s.c.Call(ctx, sess, ctrlproto.MethodUsageGet, nil, &r)
	return r.Usage, err
}

func (s *Service) UsageSnapshot(ctx context.Context, sess string, refresh bool) (ctrlproto.UsageInfo, error) {
	var r ctrlproto.UsageSnapshotResult
	err := s.c.Call(ctx, sess, ctrlproto.MethodUsageSnapshot, ctrlproto.UsageSnapshotParams{Refresh: refresh}, &r)
	return r.Usage, err
}

func (s *Service) ListResets(ctx context.Context, sess string) (ctrlproto.ResetsListResult, error) {
	var r ctrlproto.ResetsListResult
	err := s.c.Call(ctx, sess, ctrlproto.MethodResetsList, nil, &r)
	return r, err
}

func (s *Service) ConsumeReset(ctx context.Context, sess, id string) (ctrlproto.ResetConsumeResult, error) {
	var r ctrlproto.ResetConsumeResult
	err := s.c.Call(ctx, sess, ctrlproto.MethodResetsConsume, ctrlproto.ResetConsumeParams{ID: id}, &r)
	return r, err
}

func (s *Service) SideChatOpen(ctx context.Context, sess string) (string, error) {
	var r ctrlproto.SideChatOpenResult
	err := s.c.Call(ctx, sess, ctrlproto.MethodSideChatOpen, nil, &r)
	return r.ID, err
}

func (s *Service) SideChatAsk(ctx context.Context, sess, id string, prior []ctrlproto.SideChatTurn, question string) (string, error) {
	var r ctrlproto.SideChatAskResult
	err := s.c.Call(ctx, sess, ctrlproto.MethodSideChatAsk, ctrlproto.SideChatAskParams{
		ID: id, Prior: prior, Question: question,
	}, &r)
	return r.Text, err
}

func (s *Service) SideChatClose(ctx context.Context, sess, id string) error {
	return s.c.Call(ctx, sess, ctrlproto.MethodSideChatClose, ctrlproto.SideChatCloseParams{ID: id}, nil)
}

func (s *Service) Context(ctx context.Context, sess string) (ctrlproto.ContextBreakdown, error) {
	var r ctrlproto.ContextResult
	err := s.c.Call(ctx, sess, ctrlproto.MethodContextGet, nil, &r)
	return r.Breakdown, err
}

func (s *Service) Node(ctx context.Context, sess, id, op string) (ctrlproto.ContextNode, error) {
	var r ctrlproto.ContextNodeResult
	err := s.c.Call(ctx, sess, ctrlproto.MethodContextNode, ctrlproto.ContextNodeParams{ID: id, Op: op}, &r)
	return r.Node, err
}

func (s *Service) History(ctx context.Context, sess string, before, limit int, epoch uint64) (ctrlproto.HistoryResult, error) {
	var r ctrlproto.HistoryResult
	err := s.c.Call(ctx, sess, ctrlproto.MethodConversationHistory,
		ctrlproto.HistoryParams{Before: before, Limit: limit, Epoch: epoch}, &r)
	return r, err
}

func (s *Service) Reveal(ctx context.Context, sess string, ordinal int) (ctrlproto.RevealResult, error) {
	var r ctrlproto.RevealResult
	err := s.c.Call(ctx, sess, ctrlproto.MethodConversationReveal, ctrlproto.RevealParams{Ordinal: ordinal}, &r)
	return r, err
}

func (s *Service) Surfaces(ctx context.Context, sess string) ([]ctrlproto.SurfaceMeta, error) {
	var r ctrlproto.SurfacesResult
	err := s.c.Call(ctx, sess, ctrlproto.MethodSurfacesList, nil, &r)
	return r.Surfaces, err
}

func (s *Service) ToolDisplays(ctx context.Context, sess string) (map[string]ctrlproto.ToolDisplay, error) {
	var r ctrlproto.ToolsDisplayResult
	err := s.c.Call(ctx, sess, ctrlproto.MethodToolsDisplay, nil, &r)
	return r.Tools, err
}

func (s *Service) Surface(ctx context.Context, sess, id string) (ctrlproto.Surface, error) {
	var r ctrlproto.SurfaceResult
	err := s.c.Call(ctx, sess, ctrlproto.MethodSurfaceGet, ctrlproto.SurfaceGetParams{ID: id}, &r)
	return r.Surface, err
}

func (s *Service) SurfaceAction(ctx context.Context, sess, id, action string, args map[string]string) error {
	return s.c.Call(ctx, sess, ctrlproto.MethodSurfaceAction, ctrlproto.SurfaceActionParams{
		ID: id, Action: action, Args: args,
	}, nil)
}

func (s *Service) Catalog(ctx context.Context, lang string) (ctrlproto.CatalogView, error) {
	var r ctrlproto.I18nCatalogResult
	err := s.c.Call(ctx, "", ctrlproto.MethodI18nCatalog, ctrlproto.I18nCatalogParams{Lang: lang}, &r)
	return r.Catalog, err
}

func (s *Service) ListFiles(ctx context.Context, opts ctrlproto.FilesListParams) (ctrlproto.FilesListResult, error) {
	var r ctrlproto.FilesListResult
	err := s.c.Call(ctx, "", ctrlproto.MethodFilesList, opts, &r)
	return r, err
}

// AuthProviders asks the DAEMON which providers it holds credentials for. An
// attached client has none of its own: credentials live on the host that runs
// the agent, which is the whole reason the panel needs to be told about them.
func (s *Service) AuthProviders(ctx context.Context) (ctrlproto.ProvidersView, error) {
	var r ctrlproto.ProvidersView
	err := s.c.Call(ctx, "", ctrlproto.MethodAuthProviders, nil, &r)
	return r, err
}

// The attached carrier serves the auth group too — over the wire, to the DAEMON's
// credential store, which is the only one that matters. `terva attach`'s /login
// therefore works, and works on the right machine.
var _ ctrlproto.AuthController = (*Service)(nil)

// --- auth group (optional; served only when the daemon advertised GroupAuth) ---
//
// These drive a login on the DAEMON. The secret the user types travels one way,
// in: nothing on this wire ever hands a credential back.

func (s *Service) AuthLoginStart(ctx context.Context, p ctrlproto.AuthLoginStartParams) (ctrlproto.AuthFlowStep, error) {
	var r ctrlproto.AuthFlowStep
	err := s.c.Call(ctx, "", ctrlproto.MethodAuthLoginStart, p, &r)
	return r, err
}

func (s *Service) AuthLoginSubmit(ctx context.Context, p ctrlproto.AuthLoginSubmitParams) error {
	return s.c.Call(ctx, "", ctrlproto.MethodAuthLoginSubmit, p, nil)
}

func (s *Service) AuthLoginCancel(ctx context.Context, p ctrlproto.AuthFlowRef) error {
	return s.c.Call(ctx, "", ctrlproto.MethodAuthLoginCancel, p, nil)
}

func (s *Service) AuthLogout(ctx context.Context, p ctrlproto.AuthLogoutParams) error {
	return s.c.Call(ctx, "", ctrlproto.MethodAuthLogout, p, nil)
}

func (s *Service) AuthEndpointRemove(ctx context.Context, p ctrlproto.AuthEndpointRemoveParams) error {
	return s.c.Call(ctx, "", ctrlproto.MethodAuthEndpointRemove, p, nil)
}

// --- secrets group (optional; served only when the daemon advertised
// GroupSecrets) ---
//
// Forwarded rather than answered locally, which is the whole point: `terva
// attach` runs on a machine that is not the daemon's, and a posture report
// assembled from THIS host's credential home would describe the wrong home
// confidently. The daemon owns the answer, exactly as it owns the login.
//
// Nothing here returns a secret value, and there is no rotate verb to forward.

var _ ctrlproto.SecretsController = (*Service)(nil)

func (s *Service) SecretsStatus(ctx context.Context) (ctrlproto.SecretsStatus, error) {
	var r ctrlproto.SecretsStatus
	err := s.c.Call(ctx, "", ctrlproto.MethodSecretsStatus, nil, &r)
	return r, err
}

func (s *Service) SecretsList(ctx context.Context) (ctrlproto.SecretsListResult, error) {
	var r ctrlproto.SecretsListResult
	err := s.c.Call(ctx, "", ctrlproto.MethodSecretsList, nil, &r)
	return r, err
}

func (s *Service) SecretsGrant(ctx context.Context, p ctrlproto.SecretsGrantParams) error {
	return s.c.Call(ctx, "", ctrlproto.MethodSecretsGrant, p, nil)
}

func (s *Service) SecretsRevoke(ctx context.Context, p ctrlproto.SecretsRevokeParams) error {
	return s.c.Call(ctx, "", ctrlproto.MethodSecretsRevoke, p, nil)
}

func (s *Service) SecretsForget(ctx context.Context, p ctrlproto.SecretsForgetParams) (ctrlproto.SecretsForgetResult, error) {
	var r ctrlproto.SecretsForgetResult
	err := s.c.Call(ctx, "", ctrlproto.MethodSecretsForget, p, &r)
	return r, err
}

// --- model params (models.json overrides) ---

var _ ctrlproto.ModelParamsController = (*Service)(nil)

func (s *Service) ModelParams(ctx context.Context, p ctrlproto.ModelParamsParams) (ctrlproto.ModelParamsView, error) {
	var r ctrlproto.ModelParamsView
	err := s.c.Call(ctx, "", ctrlproto.MethodModelParams, p, &r)
	return r, err
}

func (s *Service) ModelParamsSet(ctx context.Context, p ctrlproto.ModelParamsSetParams) error {
	return s.c.Call(ctx, "", ctrlproto.MethodModelParamsSet, p, nil)
}

func (s *Service) ModelParamsReset(ctx context.Context, p ctrlproto.ModelParamsParams) error {
	return s.c.Call(ctx, "", ctrlproto.MethodModelParamsReset, p, nil)
}

func (s *Service) ModelAdd(ctx context.Context, p ctrlproto.ModelAddParams) error {
	return s.c.Call(ctx, "", ctrlproto.MethodModelAdd, p, nil)
}

// --- swarm tier ladder (config.json swarm_tiers) ---

var _ ctrlproto.ModelTiersController = (*Service)(nil)

func (s *Service) ModelTiers(ctx context.Context, p ctrlproto.ModelTiersParams) (ctrlproto.ModelTiersView, error) {
	var r ctrlproto.ModelTiersView
	err := s.c.Call(ctx, "", ctrlproto.MethodModelTiers, p, &r)
	return r, err
}

func (s *Service) ModelTiersSet(ctx context.Context, p ctrlproto.ModelTiersSetParams) error {
	return s.c.Call(ctx, "", ctrlproto.MethodModelTiersSet, p, nil)
}

func (s *Service) ModelTiersReset(ctx context.Context, p ctrlproto.ModelTiersResetParams) error {
	return s.c.Call(ctx, "", ctrlproto.MethodModelTiersReset, p, nil)
}

// --- card library ---

var _ ctrlproto.CardsController = (*Service)(nil)

func (s *Service) CardsList(ctx context.Context) (ctrlproto.CardsListResult, error) {
	var r ctrlproto.CardsListResult
	err := s.c.Call(ctx, "", ctrlproto.MethodCardsList, nil, &r)
	return r, err
}

func (s *Service) CardsGet(ctx context.Context, p ctrlproto.CardGetParams) (ctrlproto.CardView, error) {
	var r ctrlproto.CardView
	err := s.c.Call(ctx, "", ctrlproto.MethodCardsGet, p, &r)
	return r, err
}

func (s *Service) CardsImport(ctx context.Context, p ctrlproto.CardImportParams) (ctrlproto.CardView, error) {
	var r ctrlproto.CardView
	err := s.c.Call(ctx, "", ctrlproto.MethodCardsImport, p, &r)
	return r, err
}

func (s *Service) CardsEdit(ctx context.Context, p ctrlproto.CardEditParams) (ctrlproto.CardView, error) {
	var r ctrlproto.CardView
	err := s.c.Call(ctx, "", ctrlproto.MethodCardsEdit, p, &r)
	return r, err
}

func (s *Service) CardsDelete(ctx context.Context, p ctrlproto.CardDeleteParams) error {
	return s.c.Call(ctx, "", ctrlproto.MethodCardsDelete, p, nil)
}

func (s *Service) CardsExport(ctx context.Context, p ctrlproto.CardExportParams) (ctrlproto.CardExport, error) {
	var r ctrlproto.CardExport
	err := s.c.Call(ctx, "", ctrlproto.MethodCardsExport, p, &r)
	return r, err
}

// Session export is forwarded rather than exempted as web-only: rendering the
// story server-side was chosen precisely so every client gets the same one, and
// a TUI that can already write a .tervasession has every reason to write a
// readable transcript too.
var _ ctrlproto.ExportController = (*Service)(nil)

func (s *Service) SessionsExport(ctx context.Context, sess string, p ctrlproto.SessionExportParams) (ctrlproto.SessionExport, error) {
	var r ctrlproto.SessionExport
	err := s.c.Call(ctx, sess, ctrlproto.MethodSessionsExport, p, &r)
	return r, err
}

func (s *Service) CardsLint(ctx context.Context, p ctrlproto.CardLintParams) (ctrlproto.CardLintResult, error) {
	var r ctrlproto.CardLintResult
	err := s.c.Call(ctx, "", ctrlproto.MethodCardsLint, p, &r)
	return r, err
}

func (s *Service) CardFavorite(ctx context.Context, p ctrlproto.CardFavoriteParams) error {
	return s.c.Call(ctx, "", ctrlproto.MethodCardsFavorite, p, nil)
}

func (s *Service) CardsHistory(ctx context.Context, p ctrlproto.CardHistoryParams) (ctrlproto.CardHistoryResult, error) {
	var r ctrlproto.CardHistoryResult
	err := s.c.Call(ctx, "", ctrlproto.MethodCardsHistory, p, &r)
	return r, err
}

func (s *Service) CardsRestore(ctx context.Context, p ctrlproto.CardRestoreParams) (ctrlproto.CardView, error) {
	var r ctrlproto.CardView
	err := s.c.Call(ctx, "", ctrlproto.MethodCardsRestore, p, &r)
	return r, err
}

func (s *Service) CardsRevision(ctx context.Context, p ctrlproto.CardRevisionParams) (ctrlproto.CardRevisionView, error) {
	var r ctrlproto.CardRevisionView
	err := s.c.Call(ctx, "", ctrlproto.MethodCardsRevision, p, &r)
	return r, err
}

func (s *Service) CardsDuplicate(ctx context.Context, p ctrlproto.CardDuplicateParams) (ctrlproto.CardView, error) {
	var r ctrlproto.CardView
	err := s.c.Call(ctx, "", ctrlproto.MethodCardsDuplicate, p, &r)
	return r, err
}

// --- persona library ---

var _ ctrlproto.PersonasController = (*Service)(nil)

func (s *Service) PersonasList(ctx context.Context) (ctrlproto.PersonasListResult, error) {
	var r ctrlproto.PersonasListResult
	err := s.c.Call(ctx, "", ctrlproto.MethodPersonasList, nil, &r)
	return r, err
}

func (s *Service) PersonasGet(ctx context.Context, p ctrlproto.PersonaGetParams) (ctrlproto.PersonaView, error) {
	var r ctrlproto.PersonaView
	err := s.c.Call(ctx, "", ctrlproto.MethodPersonasGet, p, &r)
	return r, err
}

func (s *Service) PersonasCreate(ctx context.Context, p ctrlproto.PersonaWriteParams) (ctrlproto.PersonaView, error) {
	var r ctrlproto.PersonaView
	err := s.c.Call(ctx, "", ctrlproto.MethodPersonasCreate, p, &r)
	return r, err
}

func (s *Service) PersonasEdit(ctx context.Context, p ctrlproto.PersonaEditParams) (ctrlproto.PersonaView, error) {
	var r ctrlproto.PersonaView
	err := s.c.Call(ctx, "", ctrlproto.MethodPersonasEdit, p, &r)
	return r, err
}

func (s *Service) PersonasDelete(ctx context.Context, p ctrlproto.PersonaDeleteParams) error {
	return s.c.Call(ctx, "", ctrlproto.MethodPersonasDelete, p, nil)
}

// --- shell results ---

var _ ctrlproto.NextStepController = (*Service)(nil)

// SuggestNextStep asks the daemon for a line the user might type next. The TUI
// is the primary caller: it notices the idle composer, the daemon holds the
// model.
func (s *Service) SuggestNextStep(ctx context.Context, sess string, p ctrlproto.NextStepParams) (ctrlproto.NextStepResult, error) {
	var out ctrlproto.NextStepResult
	err := s.c.Call(ctx, sess, ctrlproto.MethodSuggestNextStep, p, &out)
	return out, err
}

var _ ctrlproto.ShellResultController = (*Service)(nil)

// Forwarded rather than allow-listed, unlike the other session-scoped optional
// controllers above: the "!" shell escape is the TUI's own affordance, so the
// Go client is the PRIMARY caller here and not a hypothetical one.
func (s *Service) ShellResult(ctx context.Context, sess string, p ctrlproto.ShellResultParams) error {
	return s.c.Call(ctx, sess, ctrlproto.MethodShellResult, p, nil)
}

// --- backgrounds ---

var _ ctrlproto.BackgroundsController = (*Service)(nil)

func (s *Service) BackgroundsList(ctx context.Context) (ctrlproto.BackgroundsListResult, error) {
	var r ctrlproto.BackgroundsListResult
	err := s.c.Call(ctx, "", ctrlproto.MethodBackgroundsList, nil, &r)
	return r, err
}

func (s *Service) BackgroundsImport(ctx context.Context, p ctrlproto.BackgroundImportParams) (ctrlproto.BackgroundView, error) {
	var r ctrlproto.BackgroundView
	err := s.c.Call(ctx, "", ctrlproto.MethodBackgroundsImport, p, &r)
	return r, err
}

func (s *Service) BackgroundsDelete(ctx context.Context, p ctrlproto.BackgroundDeleteParams) error {
	return s.c.Call(ctx, "", ctrlproto.MethodBackgroundsDelete, p, nil)
}

func (s *Service) BackgroundBind(ctx context.Context, sess string, p ctrlproto.BackgroundBindParams) error {
	return s.c.Call(ctx, sess, ctrlproto.MethodBackgroundBind, p, nil)
}

func (s *Service) BackgroundsGenerate(ctx context.Context, sess string, p ctrlproto.BackgroundGenerateParams) (ctrlproto.BackgroundView, error) {
	var r ctrlproto.BackgroundView
	err := s.c.Call(ctx, sess, ctrlproto.MethodBackgroundGenerate, p, &r)
	return r, err
}

// --- control group ---

func (s *Service) Models(ctx context.Context, sess string) (ctrlproto.ModelsResult, error) {
	var r ctrlproto.ModelsResult
	err := s.c.Call(ctx, sess, ctrlproto.MethodModelsList, nil, &r)
	return r, err
}

func (s *Service) SwitchModel(ctx context.Context, sess, providerName, modelID string) error {
	return s.c.Call(ctx, sess, ctrlproto.MethodModelSwitch, ctrlproto.ModelSwitchParams{
		Provider: providerName, Model: modelID,
	}, nil)
}

func (s *Service) SetSessionReasoning(ctx context.Context, sess, level string) error {
	return s.c.Call(ctx, sess, ctrlproto.MethodSessionReasoning, ctrlproto.ReasoningSetParams{
		Level: level,
	}, nil)
}

func (s *Service) SetFavoriteModel(ctx context.Context, provider, model string, on bool) error {
	return s.c.Call(ctx, "", ctrlproto.MethodModelFavorite, ctrlproto.FavoriteParams{
		Provider: provider, Model: model, On: on,
	}, nil)
}

func (s *Service) SetModelHidden(ctx context.Context, provider, model string, on bool) error {
	return s.c.Call(ctx, "", ctrlproto.MethodModelHide, ctrlproto.HideParams{
		Provider: provider, Model: model, On: on,
	}, nil)
}

func (s *Service) SetDefaultModel(ctx context.Context, provider, model string, scope ctrlproto.DefaultScope) error {
	return s.c.Call(ctx, "", ctrlproto.MethodModelSetDefault, ctrlproto.SetDefaultParams{
		Provider: provider, Model: model, Scope: scope,
	}, nil)
}

func (s *Service) Trust(ctx context.Context, parent bool) error {
	return s.c.Call(ctx, "", ctrlproto.MethodTrust, ctrlproto.TrustParams{Parent: parent}, nil)
}

func (s *Service) Untrust(ctx context.Context) error {
	return s.c.Call(ctx, "", ctrlproto.MethodUntrust, nil, nil)
}

func (s *Service) Restart(ctx context.Context) error {
	return s.c.Call(ctx, "", ctrlproto.MethodRestart, nil, nil)
}
