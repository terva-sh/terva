package ctrlproto

import "context"

// ModelsRefreshController is served by a daemon that can re-list a provider's
// models while it runs.
//
// A proxy behind a provider changes what it serves, and discovery otherwise
// runs at launch behind a six-hour cache. Optional, like ModelParamsController:
// a carrier with no discovery to run does not implement it, and the method
// answers "unsupported".
type ModelsRefreshController interface {
	// ModelsRefresh asks the provider for its model list now, ignores the cache
	// freshness gate, and replaces the provider's discovered models in the
	// catalog and the on-disk cache. It returns when every discovery finishes.
	ModelsRefresh(ctx context.Context, p ModelsRefreshParams) (ModelsRefreshResult, error)
}

// ModelsRefreshParams names the provider to re-list.
type ModelsRefreshParams struct {
	// Provider is a provider id. Empty re-lists every provider that terva can
	// reach and that has a model list.
	Provider string `json:"provider,omitempty"`
}

// ModelsRefreshResult holds one row for each provider the refresh asked.
type ModelsRefreshResult struct {
	Providers []ModelsRefreshRow `json:"providers"`
	// CacheError is set when the catalog took the new lists but
	// models-cache.json could not be written. The running daemon serves the
	// new lists, and the next launch starts from the old file.
	CacheError string `json:"cache_error,omitempty"`
}

// ModelsRefreshRow is the outcome for one provider.
//
// Added and Removed compare the provider's models in the catalog before and
// after, so a model that the baked-in catalog or models.json still holds is
// not in Removed.
type ModelsRefreshRow struct {
	Provider string `json:"provider"`
	// Models is the provider's model count in the catalog after the refresh.
	Models  int      `json:"models"`
	Added   []string `json:"added,omitempty"`
	Removed []string `json:"removed,omitempty"`
	// Error is set when discovery failed. The provider then keeps the models
	// it had, and Added and Removed are empty.
	Error string `json:"error,omitempty"`
}
