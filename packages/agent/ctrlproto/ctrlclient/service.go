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

// Optional *Controller interfaces are forwarded in controllers_gen.go
// (generated by `go run ./cmd/terva-ctrlproto-gen`).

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
