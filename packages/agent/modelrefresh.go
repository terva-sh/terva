package agent

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"terva.sh/terva/packages/agent/build"
	"terva.sh/terva/packages/agent/config"
	"terva.sh/terva/packages/agent/ctrlproto"
	"terva.sh/terva/packages/agent/modelfiles"
	"terva.sh/terva/packages/agent/modelreg"
	"terva.sh/terva/packages/i18n"
	"terva.sh/terva/packages/provider"
)

// modelRefreshTimeout bounds one explicit refresh, every provider together.
// It matches the background refresh's deadline.
const modelRefreshTimeout = 20 * time.Second

// catalogWriteLock serializes the two writers of the discovered catalog and
// models-cache.json: the background refresh and RefreshProviderModels. Each
// one reads the cache, changes it, and writes it back whole. Two at once lose
// one write.
//
// A channel and not a sync.Mutex, so that a waiting explicit refresh still
// honors its caller's deadline.
var catalogWriteLock = make(chan struct{}, 1)

// lockCatalogWrite takes the lock, or gives up when ctx ends first.
//
// ⚠️ It tries once without waiting before it watches ctx. A select with
// both cases ready picks one at random, so a done ctx could otherwise lose a
// free lock, and with it every result the caller already holds.
func lockCatalogWrite(ctx context.Context) error {
	select {
	case catalogWriteLock <- struct{}{}:
		return nil
	default:
	}
	select {
	case catalogWriteLock <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// discoveredAt holds, for each provider, when the discovery behind the rows
// the catalog now holds began. A writer whose own discovery began earlier
// holds the older answer, so it leaves that provider alone. That covers an
// explicit refresh against a background sweep, and two explicit refreshes
// against each other. Read and written only under catalogWriteLock.
//
// 🔑 The start of the discovery, not the time of the write: the later write
// can carry the older answer, which is the whole race.
var discoveredAt = map[string]time.Time{}

// discoveredRows holds the live-layer rows of that discovery, for each
// provider an explicit refresh wrote. Kept in memory rather than read back
// from models-cache.json, so a cache that could not be written leaves the
// order intact. Under catalogWriteLock.
var discoveredRows = map[string][]provider.Model{}

// recordDiscovery stamps a provider's live-layer rows with the start of the
// discovery that produced them. The caller holds catalogWriteLock.
func recordDiscovery(id string, start time.Time, rows []provider.Model) {
	discoveredAt[id] = start
	discoveredRows[id] = append([]provider.Model(nil), rows...)
}

// keepNewerExplicit replaces, in a background sweep's result, the rows of each
// provider whose recorded discovery should stand over the sweep's:
//
//   - one that began after the sweep did;
//   - one whose rows the sweep served from the cache file rather than asking.
//     The recorded rows are never older than the file, and a cache write that
//     failed leaves the file the older of the two;
//   - one the sweep asked and whose discovery failed. A failure is no
//     evidence that the models went away.
//
// ⚠️ A provider the sweep neither served nor asked is left out. It is no
// longer configured, and a recorded list must not bring back the models of an
// endpoint that was removed. The caller holds catalogWriteLock.
func keepNewerExplicit(all []provider.Model, sweepStart time.Time, answered, failed []string) []provider.Model {
	served := map[string]bool{}
	for _, m := range all {
		served[m.Provider] = true
	}
	newer := map[string]bool{}
	for id, at := range discoveredAt {
		if _, held := discoveredRows[id]; !held {
			continue
		}
		fromCache := served[id] && !slices.Contains(answered, id)
		if at.After(sweepStart) || fromCache || slices.Contains(failed, id) {
			newer[id] = true
		}
	}
	if len(newer) == 0 {
		return all
	}
	out := make([]provider.Model, 0, len(all))
	for _, m := range all {
		if !newer[m.Provider] {
			out = append(out, m)
		}
	}
	for _, id := range slices.Sorted(maps.Keys(newer)) {
		out = append(out, discoveredRows[id]...)
	}
	return out
}

func unlockCatalogWrite() { <-catalogWriteLock }

// RefreshProviderModels asks providers for their model lists now, and replaces
// what the catalog and models-cache.json hold for each one.
//
// providerID names one provider. Empty asks every provider that terva can reach
// and that has a model list. An explicit id that has no list, or no credential
// that reaches it, is an error. A discovery that fails is a row with Error set,
// and that provider keeps the models it had.
//
// It ignores the six-hour cache gate. This is the verb behind models.refresh,
// for a proxy whose model set changed while terva runs.
func RefreshProviderModels(ctx context.Context, providerID string) (ctrlproto.ModelsRefreshResult, error) {
	return refreshProviderModels(ctx, ModelCachePath(), providerID, refreshDiscoverers{
		deepseek: provider.DiscoverDeepSeek,
		bedrock:  provider.DiscoverBedrock,
	})
}

// refreshDiscoverers holds the network calls a test replaces.
type refreshDiscoverers struct {
	deepseek deepseekDiscoverFunc
	bedrock  bedrockDiscoverFunc
}

// refreshTarget is one provider that a refresh asks.
type refreshTarget struct {
	id       string
	discover providerDiscovery
	// toExtra puts the models in the extra layer. The shared compatible slots
	// live there, because the background refresh writes the live layer whole
	// and does not ask them.
	toExtra bool
	// cached is false for a provider whose list the cache file does not hold.
	cached bool
}

func refreshProviderModels(ctx context.Context, cachePath, providerID string, d refreshDiscoverers) (ctrlproto.ModelsRefreshResult, error) {
	providerID = strings.TrimSpace(providerID)
	var targets []refreshTarget
	if providerID != "" {
		t, ok := refreshTargetFor(providerID, d)
		if !ok {
			return ctrlproto.ModelsRefreshResult{}, ctrlproto.Errorf(ctrlproto.CodeBadRequest, "%s",
				i18n.T("provider %q has no model list to refresh, or terva holds no credential for it", providerID))
		}
		targets = []refreshTarget{t}
	} else {
		for _, id := range refreshCandidateIDs() {
			if t, ok := refreshTargetFor(id, d); ok {
				targets = append(targets, t)
			}
		}
	}

	// The lock waits on the caller's ctx, not on the discovery deadline. A
	// provider that ran out that deadline must not void the ones that answered.
	parent := ctx
	start := time.Now()
	ctx, cancel := context.WithTimeout(ctx, modelRefreshTimeout)
	defer cancel()

	// Ask every provider at once. The network is the slow half, and the
	// providers do not depend on each other.
	type outcome struct {
		models []provider.Model
		err    error
	}
	outcomes := make([]outcome, len(targets))
	var wg sync.WaitGroup
	for i, t := range targets {
		wg.Add(1)
		go func() {
			defer wg.Done()
			live, err := t.discover(ctx)
			outcomes[i] = outcome{live, err}
		}()
	}
	wg.Wait()

	if err := lockCatalogWrite(parent); err != nil {
		return ctrlproto.ModelsRefreshResult{}, ctrlproto.Errorf(ctrlproto.CodeInternal, "%s", i18n.T("model refresh timed out: %v", err))
	}
	defer unlockCatalogWrite()

	res := ctrlproto.ModelsRefreshResult{Providers: make([]ctrlproto.ModelsRefreshRow, 0, len(targets))}
	replaced := map[string][]provider.Model{}
	for i, t := range targets {
		row := ctrlproto.ModelsRefreshRow{Provider: t.id}
		before := modelIDs(modelreg.ModelsForProvider(t.id))
		switch {
		case outcomes[i].err != nil:
			row.Error = outcomes[i].err.Error()
		case discoveredAt[t.id].After(start):
			// Another writer asked this provider after this refresh did, and
			// already wrote. Its answer is the newer one, so it stays, and this
			// row reports the list as it stands with no change.
		default:
			modelreg.ReplaceDiscovered(t.id, outcomes[i].models, t.toExtra)
			if t.toExtra {
				keepCompatDefault(t.id)
				discoveredAt[t.id] = start
			}
			if t.cached {
				replaced[t.id] = outcomes[i].models
				// Stamped whether or not the cache write below succeeds: the
				// catalog holds these rows either way, and an older sweep must
				// not write over them.
				recordDiscovery(t.id, start, outcomes[i].models)
			}
			after := modelIDs(modelreg.ModelsForProvider(t.id))
			row.Added, row.Removed = idDiff(before, after)
		}
		row.Models = len(modelreg.ModelsForProvider(t.id))
		res.Providers = append(res.Providers, row)
	}
	if len(replaced) > 0 {
		// Only the providers the cache took: keepNewerExplicit reads their rows
		// back from it.
		if err := saveRefreshedCache(cachePath, replaced); err != nil {
			res.CacheError = err.Error()
		}
	}
	return res, nil
}

// refreshCandidateIDs is every provider an unscoped refresh considers, in
// picker-stable order. refreshTargetFor then drops the ones terva cannot reach.
func refreshCandidateIDs() []string {
	ids := liveDiscoveryIDs()
	ids = append(ids, compatSlots...)
	return append(ids, "amazon-bedrock")
}

// refreshTargetFor returns how to refresh one provider, or false when it has
// no model list or terva holds no credential that reaches it.
func refreshTargetFor(id string, d refreshDiscoverers) (refreshTarget, bool) {
	if slices.Contains(compatSlots, id) {
		ep := config.AuthStoreFor().CompatEndpointFor(id)
		if !ep.Configured() {
			return refreshTarget{}, false
		}
		anthropic := id == provider.AnthropicCompatProvider
		return refreshTarget{id: id, toExtra: true, discover: func(ctx context.Context) ([]provider.Model, error) {
			key, _, _ := build.ResolveCredential(id, "")
			return discoverCompatModels(ctx, id, ep.BaseURL, key, compatDefaultContext(id), anthropic, ep.AnthropicOptions(), "")
		}}, true
	}
	if id == "amazon-bedrock" {
		cfg := build.BedrockDiscoveryConfig()
		if !cfg.HasSigningCredentials() {
			return refreshTarget{}, false
		}
		return refreshTarget{id: id, cached: true, discover: func(ctx context.Context) ([]provider.Model, error) {
			return d.bedrock(ctx, cfg, "", provider.Builtin())
		}}, true
	}
	discover, ok := liveDiscovery(id, d.deepseek)
	if !ok {
		return refreshTarget{}, false
	}
	return refreshTarget{id: id, cached: true, discover: discover}, true
}

// saveRefreshedCache writes each refreshed provider's models into the cache
// file in place of the ones it held, and keeps everything else. It keeps the
// file's timestamps, so the background refresh still runs on its own
// schedule. It returns an error when the file could not be written, or when
// it had to leave a provider out.
func saveRefreshedCache(cachePath string, replaced map[string][]provider.Model) error {
	var skipped error
	cached, _ := modelfiles.LoadCache(cachePath)
	if cached.Version == 0 && cached.FetchedAt.IsZero() && len(cached.Models) == 0 {
		// No cache yet. Its zero timestamp still sends the next launch through
		// the full sweep, and the version lets that launch read these rows.
		cached.Version = provider.ModelCacheVersion
	}
	if _, ok := replaced["amazon-bedrock"]; ok {
		cfg := build.BedrockDiscoveryConfig()
		scope := build.BedrockDiscoveryScope()
		switch {
		case cached.BedrockRegion == "":
			// Unlabelled rows are dropped at load, so label them with the scope
			// they were discovered under. BedrockFetchedAt stays zero, so the
			// background sweep still runs Bedrock on its own schedule.
			cached.BedrockRegion, cached.BedrockScope = cfg.Region, scope
			cached.BedrockSigning = cfg.HasSigningCredentials()
		case cached.BedrockRegion != cfg.Region || cached.BedrockScope != scope:
			// The cache holds another region's or profile's Bedrock list.
			// Writing these rows under that label would serve them there later.
			delete(replaced, "amazon-bedrock")
			skipped = fmt.Errorf("amazon-bedrock was not saved: the cache holds the list for region %q", cached.BedrockRegion)
		}
	}
	models := make([]provider.Model, 0, len(cached.Models))
	for _, m := range cached.Models {
		if _, ok := replaced[m.Provider]; !ok {
			models = append(models, m)
		}
	}
	for _, id := range slices.Sorted(maps.Keys(replaced)) {
		models = append(models, replaced[id]...)
	}
	cached.Models = models
	if err := modelfiles.SaveCache(cachePath, cached); err != nil {
		return fmt.Errorf("could not write %s: %w", cachePath, err)
	}
	return skipped
}

// ReloadAttachedCatalog refreshes an attached TUI's own catalog after the
// daemon ran models.refresh for providerID ("" for every provider).
//
// The attached process keeps its own registry. The cache file carries the
// live-layer providers across from a daemon on this machine. The compatible
// slots live in the extra layer and never reach the file, so this process
// lists them itself: on the same machine it reads the same configuration.
func ReloadAttachedCatalog(providerID string) {
	LoadCachedModels()
	ctx, cancel := context.WithTimeout(context.Background(), modelRefreshTimeout)
	defer cancel()
	for _, id := range compatSlots {
		if providerID != "" && providerID != id {
			continue
		}
		// The compatible-slot path uses none of the discoverers.
		t, ok := refreshTargetFor(id, refreshDiscoverers{})
		if !ok {
			continue
		}
		if live, err := t.discover(ctx); err == nil {
			modelreg.ReplaceDiscovered(id, live, true)
			keepCompatDefault(id)
		}
	}
}

func modelIDs(models []provider.Model) map[string]bool {
	out := make(map[string]bool, len(models))
	for _, m := range models {
		out[m.ID] = true
	}
	return out
}

// idDiff returns the ids only in after, and the ids only in before, sorted.
func idDiff(before, after map[string]bool) (added, removed []string) {
	for id := range after {
		if !before[id] {
			added = append(added, id)
		}
	}
	for id := range before {
		if !after[id] {
			removed = append(removed, id)
		}
	}
	sort.Strings(added)
	sort.Strings(removed)
	return added, removed
}
