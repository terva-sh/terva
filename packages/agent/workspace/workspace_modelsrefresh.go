package workspace

import (
	"context"

	"terva.sh/terva/packages/agent/ctrlproto"
	"terva.sh/terva/packages/i18n"
)

var _ ctrlproto.ModelsRefreshController = (*Workspace)(nil)

// RefreshModelsFunc re-lists one provider's models, or every reachable one
// for an empty id, and replaces them in the catalog.
type RefreshModelsFunc func(ctx context.Context, providerID string) (ctrlproto.ModelsRefreshResult, error)

// EnableModelsRefresh turns on models.refresh.
//
// The discovery lives above this package (agent.RefreshProviderModels),
// because it reads credentials, config.json and the cache file, which the
// workspace does not own. The same reason puts the login hook in AuthOptions.
func (w *Workspace) EnableModelsRefresh(fn RefreshModelsFunc) {
	if fn == nil {
		w.refreshModels.Store(nil)
		return
	}
	w.refreshModels.Store(&fn)
}

// ModelsRefresh re-lists the named provider's models now, then tells every
// client to re-read the model list.
func (w *Workspace) ModelsRefresh(ctx context.Context, p ctrlproto.ModelsRefreshParams) (ctrlproto.ModelsRefreshResult, error) {
	fn := w.refreshModels.Load()
	if fn == nil {
		return ctrlproto.ModelsRefreshResult{}, ctrlproto.Errorf(ctrlproto.CodeUnsupported, "%s", i18n.T("refreshing model lists is not supported here"))
	}
	res, err := (*fn)(ctx, p.Provider)
	if err != nil {
		return res, err
	}
	// The same signal a models.json edit sends. A client that shows a picker
	// re-runs models.list, and the TUI picker reads the catalog revision.
	w.BroadcastAll(ctrlproto.SurfaceUpdatedEvent("models"))
	return res, nil
}
