package agent

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"terva.sh/terva/packages/agent/build"
	"terva.sh/terva/packages/agent/config"
	"terva.sh/terva/packages/agent/modelfiles"
	"terva.sh/terva/packages/agent/modelreg"
	"terva.sh/terva/packages/auth"
	"terva.sh/terva/packages/provider"
)

// ModelCachePath returns the on-disk location of the merged model cache.
func ModelCachePath() string {
	return filepath.Join(config.TervaHome(), "models-cache.json")
}

// UserModelsPath returns the path to the user's models.json override.
func UserModelsPath() string { return config.UserModelsPath() }

// LoadCachedModels loads the cache file and applies it to the provider
// package so FindModel / ModelsForProvider see live ids immediately.
// Safe to call before any credentials are known.
func LoadCachedModels() {
	c, err := modelfiles.LoadCache(ModelCachePath())
	if err != nil {
		return
	}
	if len(c.Models) > 0 {
		modelreg.SetLiveModels(modelsForBedrockRegion(c, build.BedrockRegion()))
	}
}

// LoadUserModels reads $TERVA_HOME/models.json and merges any user-defined
// models into the active catalog. User models take highest precedence.
// Any validation issues (bad provider id, empty model id, malformed
// JSON, negative widths) are surfaced as one warning per line on stderr;
// the well-formed entries from the rest of the file are still loaded.
func LoadUserModels() {
	overrides, warnings := modelfiles.LoadUserModelsWithWarnings(UserModelsPath())
	for _, w := range warnings {
		fmt.Fprintln(os.Stderr, "terva:", w)
	}
	if len(overrides) == 0 {
		return
	}
	modelreg.SetUserOverrides(overrides)
}

// compatSlots are the two shared compatible provider ids, in picker order.
// Everything that used to name "openai-compatible" once now ranges over this.
var compatSlots = []string{provider.OpenAICompatProvider, provider.AnthropicCompatProvider}

// LoadCompatModel registers each configured compatible slot's default model
// into the active catalog so it shows up in the /model picker (open-catalogue
// models have no baked-in entry). No-op for a slot that isn't configured.
func LoadCompatModel() {
	for _, id := range compatSlots {
		registerCompatDefault(id)
	}
}

// registerCompatDefault registers one compatible slot's configured default
// model into the extra layer. No-op for a slot with no endpoint or no model.
func registerCompatDefault(id string) {
	ep := config.AuthStoreFor().CompatEndpointFor(id)
	if !ep.Configured() || ep.Model == "" {
		return
	}
	ctxWin := ep.ContextWindow
	if ctxWin <= 0 {
		ctxWin = unknownModelContext
	}
	modelreg.RegisterExtraModel(provider.Model{
		Provider:      id,
		ID:            ep.Model,
		DisplayName:   ep.Model,
		ContextWindow: ctxWin,
		// Non-zero on purpose for the Anthropic slot: the Messages API
		// requires max_tokens, so a 0 here is a 400 on every turn rather
		// than a server-chosen default. See anthropicCompatMaxOutput.
		MaxOutput: 8192,
		BaseURL:   ep.BaseURL,
		Source:    id,
	})
}

// keepCompatDefault puts a compatible slot's configured default model back
// after a refresh replaced the slot's discovered set.
//
// 🔑 A discovered row with the default's id overwrites the configured row,
// and the next refresh prunes it as discovered. A server that stopped
// listing that id would then take the model the user chose at login with it,
// until a restart re-registers it.
func keepCompatDefault(id string) {
	ep := config.AuthStoreFor().CompatEndpointFor(id)
	if ep.Model == "" {
		return
	}
	if _, err := modelreg.FindModel(id, ep.Model); err != nil {
		registerCompatDefault(id)
	}
}

// discoverCompatModels lists an endpoint's models over whichever wire it speaks.
//
// The one place the two discoverers are chosen between. Every caller below —
// startup warm-up, the background refresh, the full catalog sweep, the
// post-login adoption — reaches an endpoint the operator defined, and each of
// them would otherwise have had to remember that half of them are Anthropic.
func discoverCompatModels(ctx context.Context, id, baseURL, key string, defCtx int, anthropic bool, wire provider.AnthropicCompatOptions, native string) ([]provider.Model, error) {
	var (
		live []provider.Model
		err  error
	)
	if anthropic {
		live, err = provider.DiscoverAnthropicCompatible(ctx, baseURL, key, defCtx, wire, modelreg.Active())
	} else if native != "" {
		live, err = provider.DiscoverLocalCompatible(ctx, baseURL, key, native, defCtx, modelreg.Active())
	} else {
		live, err = provider.DiscoverOpenAICompatible(ctx, baseURL, key, defCtx, modelreg.Active())
	}
	if err != nil {
		return nil, err
	}
	// Both discoverers stamp their own shared-slot id — they do not know which
	// endpoint asked. Re-stamp, or a named endpoint's models land under the
	// shared slot and its own picker row stays empty.
	for i := range live {
		live[i].Provider = id
		live[i].BaseURL = baseURL
		live[i].Source = "live"
	}
	return live, nil
}

// EnsureEndpointModels gives each configured endpoint a model list BEFORE the
// first Resolve, when the on-disk cache has none for it.
//
// An endpoint's models are DISCOVERED, never baked in, so on the first launch
// after one is created the catalog has never heard of it — and Resolve is then
// choosing between refusing to boot and asking the server to run the empty model
// id. The async refreshes are the right tool everywhere else and the wrong one
// here: they land after the session is already built.
//
// Short-deadlined and concurrent, because this sits on the startup path: a
// server that is switched off must cost a second or two, not twenty, and must
// never be the reason terva did not start. Endpoints the cache already covers
// are skipped entirely, so the common launch does no I/O at all.
func EnsureEndpointModels() {
	cfg, err := config.LoadConfig()
	if err != nil || len(cfg.Endpoints) == 0 {
		return
	}
	type pending struct {
		id string
		ep config.EndpointConfig
	}
	var todo []pending
	for id, ep := range cfg.Endpoints {
		if strings.TrimSpace(ep.BaseURL) == "" {
			continue
		}
		if len(modelreg.ModelsForProvider(id)) > 0 {
			continue // the cache already answered for this one
		}
		todo = append(todo, pending{id, ep})
	}
	if len(todo) == 0 {
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), endpointWarmupTimeout)
	defer cancel()
	var wg sync.WaitGroup
	var mu sync.Mutex
	for _, p := range todo {
		wg.Add(1)
		go func(p pending) {
			defer wg.Done()
			defCtx := p.ep.ContextWindow
			if defCtx <= 0 {
				defCtx = unknownModelContext
			}
			cred, _, _ := build.ResolveCredential(p.id, "")
			live, err := discoverCompatModels(ctx, p.id, p.ep.BaseURL, cred, defCtx,
				p.ep.IsAnthropic(), build.EndpointAnthropicOptions(p.ep), p.ep.ModelDiscovery)
			if err != nil {
				return
			}
			mu.Lock()
			defer mu.Unlock()
			for _, m := range live {
				modelreg.RegisterExtraModel(m)
			}
		}(p)
	}
	wg.Wait()
}

// endpointWarmupTimeout bounds the whole startup warm-up, not each endpoint:
// they run concurrently, so several unreachable servers cost the same as one.
const endpointWarmupTimeout = 3 * time.Second

// unknownModelContext is the window assumed for a model nobody can describe:
// the provider's /v1/models list names it, the baked catalog has never heard of
// it, and no hint came back with it. Deliberately conservative — under-guessing
// only makes terva compact earlier than it needs to, while over-guessing
// overflows the model's real window and the request fails outright.
//
// It is a floor for the genuinely unknown, not a default for the merely
// unlisted: a model in the baked catalog keeps its curated window (the provider's catalog merge
// preserves it), so this is only reached by models missing from the catalog.
// `just models-sync` reports exactly which those are.
const unknownModelContext = 32768

// compatDefaultContext returns the user's configured default context window for
// ONE shared compatible slot, falling back to unknownModelContext.
//
// It applies to that provider only. It used to be handed to the opencode and
// opencode-go discoveries as well, which meant a context window the user had
// configured for their own local server — an LM Studio box, say — silently
// became the assumed window for a completely unrelated hosted gateway's models.
// The same reasoning now separates the two slots from each other: they are two
// different servers, and neither one's window describes the other's models.
func compatDefaultContext(id string) int {
	if ep := config.AuthStoreFor().CompatEndpointFor(id); ep.ContextWindow > 0 {
		return ep.ContextWindow
	}
	return unknownModelContext
}

// RefreshCompatModelsAsync discovers each configured compatible slot's models
// in the background and registers them into the active catalog.
// Unlike RefreshModelsAsync it is NOT gated on the 6h model cache: a
// local server's loaded model set changes often and the /v1/models query
// is cheap, so we re-list on every launch (and after a fresh login).
// No-op for a slot that isn't configured.
func RefreshCompatModelsAsync() {
	store := config.AuthStoreFor()
	for _, id := range compatSlots {
		ep := store.CompatEndpointFor(id)
		if !ep.Configured() {
			continue
		}
		anthropic := id == provider.AnthropicCompatProvider
		go func(id string, ep auth.CompatEndpoint) {
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			// No re-apply dance needed here: discovery writes the "extra"
			// catalog layer, and the user's models.json lives in the
			// higher-precedence "user" layer, so hand-set overrides (e.g.
			// maxTokens on the default model) win over discovered values
			// by construction.
			key, _, _ := build.ResolveCredential(id, "")
			live, err := discoverCompatModels(ctx, id, ep.BaseURL, key,
				compatDefaultContext(id), anthropic, ep.AnthropicOptions(), "")
			if err != nil {
				return
			}
			for _, m := range live {
				modelreg.RegisterExtraModel(m)
			}
		}(id, ep)
	}
}

// ValidateAndRepairConfig checks the persisted config.json's
// (Provider, Model) pair against the active catalog and repairs any
// mismatch in-place (and on disk) before any UI renders. Three failure
// modes are handled:
//
//   - cfg.Provider is empty or unknown -> reset to "anthropic".
//   - cfg.Model is empty -> set to the provider's default.
//   - cfg.Model belongs to a different provider than cfg.Provider
//     (e.g. provider=anthropic + model=kimi-for-coding from a stale
//     half-applied switch) -> reset model to the provider's default.
//
// Silent on success; one stderr line per repair. Errors loading or
// saving the file are non-fatal — the caller continues with defaults.
func ValidateAndRepairConfig() {
	cfg, err := config.LoadConfig()
	if err != nil {
		fmt.Fprintf(os.Stderr, "terva: config.json: %v (using defaults)\n", err)
		return
	}
	changed := false

	// Endpoint ids are canonical (lower-case) so that Resolve, which runs every
	// provider name through canonicalProvider, can find them. A config written
	// before that holds whatever the operator typed. Migrate the config key, the
	// pinned provider and the stored credential TOGETHER — a rename that moved
	// two of the three would trade one broken state for another.
	//
	// Its own MutateConfig, not the persist block at the end of this function:
	// that one writes Provider and Model only, deliberately, so an Endpoints
	// rename made there would be silently dropped.
	var migrated [][2]string
	var collided []string
	if len(cfg.Endpoints) > 0 {
		if err := config.MutateConfig(func(c *config.Config) {
			migrated, collided = nil, nil
			for id, ep := range c.Endpoints {
				canon := build.CanonicalEndpointID(id)
				if canon == id {
					continue
				}
				if _, taken := c.Endpoints[canon]; taken {
					collided = append(collided, id)
					continue
				}
				c.Endpoints[canon] = ep
				delete(c.Endpoints, id)
				if c.Provider == id {
					c.Provider = canon
				}
				migrated = append(migrated, [2]string{id, canon})
			}
		}); err != nil {
			fmt.Fprintf(os.Stderr, "terva: config.json: could not normalise endpoint ids: %v\n", err)
		}
	}
	for _, m := range migrated {
		moveEndpointCredential(m[0], m[1])
		fmt.Fprintf(os.Stderr, "terva: config.json: endpoint %q renamed to %q (endpoint ids are lower-case)\n", m[0], m[1])
	}
	if len(migrated) > 0 {
		// Re-read rather than hand-patch the copy loaded above. Keeping an
		// in-memory mirror in step with the mutation is a second implementation
		// of the same rename, and the first version of this got it wrong in a way
		// that mattered: it deleted the old key without adding the new one, so
		// IsEndpointProvider said no, the open-catalogue exemption below did not
		// apply, and the repair "fixed" the operator's model id to the endpoint's
		// default — which is the empty string. The migration that exists to
		// preserve a selection wiped it.
		if reloaded, err := config.LoadConfig(); err == nil {
			cfg = reloaded
		}
	}
	for _, id := range collided {
		fmt.Fprintf(os.Stderr, "terva: config.json: endpoints %q and %q would collide once ids are lower-cased; left %q alone\n",
			id, build.CanonicalEndpointID(id), id)
	}

	// A pin naming an endpoint in the operator's original spelling still WORKS
	// at every use site, because those canonicalise first. This check does not —
	// it is a raw registry lookup — so without this it would "repair" a working
	// pin by resetting the provider and wiping the model.
	if cfg.Provider != "" && !build.IsKnownProvider(cfg.Provider) {
		if canon := build.CanonicalEndpointID(cfg.Provider); canon != cfg.Provider && build.IsKnownProvider(canon) {
			cfg.Provider = canon
			changed = true
		}
	}

	if cfg.Provider != "" && !build.IsKnownProvider(cfg.Provider) {
		fmt.Fprintf(os.Stderr, "terva: config.json: unknown provider %q reset to \"anthropic\"\n", cfg.Provider)
		cfg.Provider = "anthropic"
		cfg.Model = ""
		changed = true
	}

	// ollama, the shared compatible slots and the operator's own named endpoints
	// are open-catalogue: any model id the local/custom server understands is valid,
	// so never rewrite it here.
	//
	// Endpoints were missing from this list, and the omission was not cosmetic.
	// An endpoint's models are DISCOVERED, and discovery has not run yet on the
	// launch right after /login created it — so the id the operator just chose
	// was "not in the active catalog", got repaired to the endpoint's default
	// (which is "", since an endpoint has none), and terva then asked the server
	// to run the empty model.
	openCatalogue := cfg.Provider == "ollama" || provider.IsCompatProvider(cfg.Provider) ||
		build.IsEndpointProvider(cfg.Provider, cfg)
	if cfg.Provider != "" && cfg.Model != "" && !openCatalogue {
		if _, err := modelreg.FindModel(cfg.Provider, cfg.Model); err != nil {
			if m, err := modelreg.FindModel("", cfg.Model); err == nil {
				fix := build.DefaultModelForProvider(cfg.Provider)
				fmt.Fprintf(os.Stderr,
					"terva: config.json: model %q belongs to provider %q (config has provider=%q); switched model to %q\n",
					cfg.Model, m.Provider, cfg.Provider, fix)
				cfg.Model = fix
				changed = true
			} else if cfg.Provider != "ollama" {
				// Model id not in any catalog. Reset to provider's default.
				fix := build.DefaultModelForProvider(cfg.Provider)
				fmt.Fprintf(os.Stderr,
					"terva: config.json: model %q not found in the active catalog; switched to %q\n",
					cfg.Model, fix)
				cfg.Model = fix
				changed = true
			}
		}
	}

	if changed {
		// Persist only the two fields this repaired. Writing the whole struct
		// back would carry the copy loaded at the top of this function over any
		// change another instance has made since.
		provName, model := cfg.Provider, cfg.Model
		if err := config.MutateConfig(func(c *config.Config) {
			c.Provider, c.Model = provName, model
		}); err != nil {
			fmt.Fprintf(os.Stderr, "terva: config.json: failed to persist repair: %v\n", err)
		}
	}
}

// moveEndpointCredential carries a renamed endpoint's API key across with it.
// Leaving it behind would strand the secret under an id nothing resolves any
// more, and the operator would meet a keyless endpoint against a server that
// wants a key — a 401 whose cause is two renames away.
//
// Best-effort by design: an endpoint is defined by its address, not its
// credential, and most local servers want none. A store that cannot be written
// must not stop the rename that makes the backend reachable again.
func moveEndpointCredential(from, to string) {
	store := config.AuthStoreFor()
	if store == nil {
		return
	}
	var stranded bool
	if err := store.Mutate(func(c *auth.Credentials) {
		stranded = false
		if c.AdditionalAPIKeyCreds == nil {
			return
		}
		v, ok := c.AdditionalAPIKeyCreds[from]
		if !ok {
			return
		}
		if _, taken := c.AdditionalAPIKeyCreds[to]; taken {
			// Something already holds the canonical name — most likely an orphan
			// left by an endpoint that was removed without its key. Overwriting
			// it could destroy a credential in use; deleting this one destroys
			// the credential the rename exists to carry across. Do neither.
			//
			// 🪤 The first version of this copied conditionally and deleted
			// unconditionally, so exactly this case dropped the live key with no
			// message. A secret is the wrong thing to lose quietly.
			stranded = true
			return
		}
		c.AdditionalAPIKeyCreds[to] = v
		delete(c.AdditionalAPIKeyCreds, from)
	}); err != nil {
		fmt.Fprintf(os.Stderr, "terva: endpoint %q renamed, but its key was not moved: %v\n", from, err)
		return
	}
	if stranded {
		fmt.Fprintf(os.Stderr,
			"terva: endpoint %q renamed to %q, but a credential already existed under %q — both were left in place; re-enter the key with /login if the endpoint refuses to authenticate\n",
			from, to, to)
	}
}

// RefreshModelsAsync kicks a background discovery for every provider
// we have credentials for. Refreshed results are merged into the
// active catalog and persisted to the on-disk cache.
//
// Bedrock errors reach the host diagnostic sink. The catalog remains usable.
func RefreshModelsAsync() {
	launchModelRefresh(false)
}

// RefreshModelsForceAsync runs a discovery that ignores the on-disk cache
// freshness gate. It's the runtime counterpart to RefreshModelsAsync: when a
// credential is added mid-session (e.g. /login to opencode-go), the just-
// connected provider's /v1/models list must land without a restart — even
// when a still-fresh cache written for some OTHER provider would normally
// short-circuit discovery. Cache scopes track endpoints and Bedrock signing
// availability, but not provider login identities; forcing bypasses both.
func RefreshModelsForceAsync() {
	launchModelRefresh(true)
}

// modelRefreshWG tracks every in-flight background discovery so tests can
// join them; production callers never wait (discovery is fire-and-forget by
// design, bounded by refreshModels' internal 20s context).
var modelRefreshWG sync.WaitGroup

func launchModelRefresh(force bool) {
	// The cache path is resolved HERE, not inside the goroutine: the refresh
	// outlives its caller by up to 20s of HTTP, and $TERVA_HOME is mutable
	// while it runs (t.Setenv). A write-time resolve let a refresh leaked by
	// one test drop models-cache.json into a LATER test's scratch home in the
	// middle of its TempDir cleanup — the "directory not empty" flake. The
	// credential/config reads inside stay live on purpose; they only decide
	// WHAT is discovered, never where the write lands.
	cachePath := ModelCachePath()
	modelRefreshWG.Add(1)
	go func() {
		defer modelRefreshWG.Done()
		refreshModels(cachePath, force)
	}()
}

// waitModelRefresh blocks until every in-flight background discovery has
// finished. Test-only: a test whose call graph reaches RefreshModels*Async
// (e.g. via ApplyLoginSuccess) must register `t.Cleanup(waitModelRefresh)`
// after its TERVA_HOME setup, or the leaked goroutine outlives the test.
func waitModelRefresh() { modelRefreshWG.Wait() }

func refreshModels(cachePath string, force bool) {
	refreshModelsWithBedrock(cachePath, force, provider.DiscoverBedrock)
}

func refreshModelsWithBedrock(cachePath string, force bool, discover bedrockDiscoverFunc) {
	refreshModelsWithDiscovery(cachePath, force, discover, provider.DiscoverDeepSeek)
}

func refreshModelsWithDiscovery(cachePath string, force bool, discover bedrockDiscoverFunc, deepseek deepseekDiscoverFunc) {
	sweepStart := time.Now()
	cached, _ := modelfiles.LoadCache(cachePath)
	bedrockCfg := build.BedrockDiscoveryConfig()
	otherGated := otherRefreshGated(cached, force)
	bedrockGated := bedrockRefreshGated(cached, force, bedrockCfg)
	if otherGated && bedrockGated {
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	_, _, credentialErr := build.ResolveCredential("amazon-bedrock", "")
	bedrockConfigured := credentialErr == nil || bedrockCfg.HasSigningCredentials() || os.Getenv("AWS_SECRET_ACCESS_KEY") != ""
	type bedrockResult struct {
		models []provider.Model
		err    error
	}
	var bedrockResults chan bedrockResult
	if bedrockConfigured && !bedrockGated {
		// Bedrock must not consume the deadline other providers need.
		bedrockResults = make(chan bedrockResult, 1)
		go func() {
			bedrockCtx, stop := context.WithTimeout(ctx, 10*time.Second)
			defer stop()
			live, err := refreshBedrockDiscovery(bedrockCtx, cached, bedrockCfg, discover)
			bedrockResults <- bedrockResult{live, err}
		}()
	}

	all, answered, failed := discoverOtherModelsWithDeepSeek(ctx, cached, otherGated, deepseek)
	otherFetchedAt := cached.FetchedAt
	if !otherGated {
		otherFetchedAt = time.Time{}
		if len(answered) > 0 {
			otherFetchedAt = time.Now().UTC()
		}
	}
	if len(answered) == 0 {
		// Nobody answered, so keep the cache's rows. They are nobody's answer,
		// and nothing is stamped. A provider that answered with no models did
		// answer: its empty list stands, and it is stamped.
		all = cachedOtherModels(cached)
	}
	bedrockFetchedAt, bedrockRetryAt := cached.BedrockFetchedAt, cached.BedrockRetryAt
	bedrockDiagnostic := cached.BedrockDiagnostic
	if bedrockGated {
		for _, m := range modelsForBedrockRegion(cached, bedrockCfg.Region) {
			if m.Provider == "amazon-bedrock" {
				all = append(all, m)
			}
		}
	} else {
		bedrockFetchedAt, bedrockRetryAt = time.Now().UTC(), time.Time{}
		bedrockDiagnostic = ""
		if bedrockConfigured {
			result := <-bedrockResults
			all = append(all, result.models...)
			if result.err == nil {
				answered = append(answered, "amazon-bedrock")
			} else {
				failed = append(failed, "amazon-bedrock")
			}
			if result.err != nil {
				bedrockDiagnostic = result.err.Error()
				sameScope := cached.BedrockRegion == bedrockCfg.Region && cached.BedrockSigning == bedrockCfg.HasSigningCredentials() && cached.BedrockScope == build.BedrockDiscoveryScope()
				if force || !sameScope || cached.BedrockDiagnostic != bedrockDiagnostic {
					reportModelDiscoveryDiagnostic("Bedrock model discovery: " + bedrockDiagnostic)
				}
				if bedrockCfg.HasSigningCredentials() {
					bedrockFetchedAt = time.Time{}
					bedrockRetryAt = time.Now().UTC().Add(5 * time.Minute)
				}
			}
		}
	}
	if len(all) == 0 && len(answered) == 0 && !bedrockConfigured {
		return
	}
	// The write half only: holding the lock across discovery would make an
	// explicit refresh wait out this one's network calls.
	_ = lockCatalogWrite(context.Background())
	defer unlockCatalogWrite()
	// An explicit refresh that finished while this sweep was out asking has
	// the newer answer for its providers.
	all = keepNewerExplicit(all, sweepStart, answered, failed)
	// Stamp each provider that answered this sweep, so an explicit refresh
	// that began earlier and lands later does not write its older answer
	// over it. That includes an answer with no models in it. A fallback to
	// the cache is nobody's answer, and is not stamped.
	byProvider := map[string][]provider.Model{}
	for _, m := range all {
		byProvider[m.Provider] = append(byProvider[m.Provider], m)
	}
	for _, id := range answered {
		if !discoveredAt[id].After(sweepStart) {
			recordDiscovery(id, sweepStart, byProvider[id])
		}
	}
	modelreg.SetLiveModels(all)
	_ = modelfiles.SaveCache(cachePath, provider.ModelCache{
		FetchedAt:         otherFetchedAt,
		Version:           provider.ModelCacheVersion,
		Endpoints:         endpointsFingerprint(),
		BedrockRegion:     bedrockCfg.Region,
		BedrockSigning:    bedrockCfg.HasSigningCredentials(),
		BedrockScope:      build.BedrockDiscoveryScope(),
		BedrockFetchedAt:  bedrockFetchedAt,
		BedrockRetryAt:    bedrockRetryAt,
		BedrockDiagnostic: bedrockDiagnostic,
		Models:            all,
	})
}

func cachedOtherModels(cached provider.ModelCache) []provider.Model {
	var out []provider.Model
	for _, m := range cached.Models {
		if m.Provider != "amazon-bedrock" {
			out = append(out, m)
		}
	}
	return out
}

func discoverOtherModels(ctx context.Context, cached provider.ModelCache, gated bool) []provider.Model {
	all, _, _ := discoverOtherModelsWithDeepSeek(ctx, cached, gated, provider.DiscoverDeepSeek)
	return all
}

type deepseekDiscoverFunc func(context.Context, string, string) ([]provider.Model, error)

// discoverOtherModelsWithDeepSeek returns the models, the providers whose
// discovery succeeded, and the providers it asked whose discovery failed. A
// provider can answer with no models. DeepSeek's cached rows after a failure
// are in the models, and DeepSeek is in failed.
func discoverOtherModelsWithDeepSeek(ctx context.Context, cached provider.ModelCache, gated bool, deepseek deepseekDiscoverFunc) (all []provider.Model, answered, failed []string) {
	if gated {
		return cachedOtherModels(cached), nil, nil
	}
	for _, id := range liveDiscoveryIDs() {
		discover, ok := liveDiscovery(id, deepseek)
		if !ok {
			continue
		}
		live, err := discover(ctx)
		if err != nil {
			failed = append(failed, id)
			if id == "deepseek" {
				// Another provider's successful refresh must not erase this offline list.
				for _, m := range cached.Models {
					if m.Provider == "deepseek" {
						all = append(all, m)
					}
				}
			}
			continue
		}
		all = append(all, live...)
		answered = append(answered, id)
	}
	return all, answered, failed
}

// hostedDiscoveryIDs are the built-in providers with a live model list, in the
// order the background refresh asks them. Bedrock and the two shared
// compatible slots have their own paths and are not here.
var hostedDiscoveryIDs = []string{"deepseek", "anthropic", "openai", "kimi", "google", "openrouter", "opencode", "opencode-go"}

// liveDiscoveryIDs is hostedDiscoveryIDs followed by the user's named
// endpoints (config.json "endpoints"), sorted so two runs ask in one order.
func liveDiscoveryIDs() []string {
	ids := append([]string(nil), hostedDiscoveryIDs...)
	uc, err := config.LoadConfig()
	if err != nil {
		return ids
	}
	var eps []string
	for id := range uc.Endpoints {
		if !slices.Contains(hostedDiscoveryIDs, id) {
			eps = append(eps, id)
		}
	}
	sort.Strings(eps)
	return append(ids, eps...)
}

// providerDiscovery lists one provider's models over the network.
type providerDiscovery func(context.Context) ([]provider.Model, error)

// liveDiscovery returns the discovery for one provider that the live layer
// holds. It returns false when the provider has no list endpoint, or when terva
// holds no credential that reaches it. The credential resolves here, once.
func liveDiscovery(id string, deepseek deepseekDiscoverFunc) (providerDiscovery, bool) {
	apiKey := func() (string, bool) {
		cred, method, err := build.ResolveCredential(id, "")
		return cred, err == nil && method == "apikey"
	}
	switch id {
	case "deepseek":
		cred, ok := apiKey()
		if !ok {
			return nil, false
		}
		return func(ctx context.Context) ([]provider.Model, error) { return deepseek(ctx, cred, "") }, true
	case "anthropic":
		// /v1/models on Anthropic is API-key only; OAuth tokens can
		// also list models via the bearer header, but we skip OAuth
		// here to avoid surprise rate-limit hits on subscription keys.
		cred, ok := apiKey()
		if !ok {
			return nil, false
		}
		return func(ctx context.Context) ([]provider.Model, error) { return provider.DiscoverAnthropic(ctx, cred, "") }, true
	case "openai":
		cred, ok := apiKey()
		if !ok {
			return nil, false
		}
		return func(ctx context.Context) ([]provider.Model, error) { return provider.DiscoverOpenAI(ctx, cred, "") }, true
	case "kimi":
		cred, ok := apiKey()
		if !ok {
			return nil, false
		}
		return func(ctx context.Context) ([]provider.Model, error) {
			live, err := provider.DiscoverOpenAI(ctx, cred, "https://api.kimi.com/coding/v1")
			for i := range live {
				live[i].Provider = "kimi"
				live[i].Source = "live"
			}
			return live, err
		}, true
	case "google":
		cred, ok := apiKey()
		if !ok {
			return nil, false
		}
		return func(ctx context.Context) ([]provider.Model, error) { return provider.DiscoverGoogle(ctx, cred, "") }, true
	case "openrouter":
		// /models is public; gate on a credential so the picker only
		// fills with OpenRouter's hundreds of routes for users who use it.
		if _, _, err := build.ResolveCredential(id, ""); err != nil {
			return nil, false
		}
		return func(ctx context.Context) ([]provider.Model, error) { return provider.DiscoverOpenRouter(ctx, "") }, true
	case "opencode", "opencode-go":
		// opencode.ai Zen gateways are openai-compatible; their model lists are
		// upstream-controlled (opencode-go is a subscription tier with its own
		// set), so discover from /v1/models rather than trusting the baked
		// catalog. opencode's Anthropic-protocol Claude models live at a
		// different endpoint and aren't enumerated here — they stay baked.
		//
		// /models is public; gate only on the user having connected this
		// provider (any credential/method), like the openrouter block.
		cred, _, err := build.ResolveCredential(id, "")
		if err != nil {
			return nil, false
		}
		baseURL := "https://opencode.ai/zen/v1"
		if id == "opencode-go" {
			baseURL = "https://opencode.ai/zen/go/v1"
		}
		return func(ctx context.Context) ([]provider.Model, error) {
			// unknownModelContext, not compatDefaultContext: these are hosted
			// gateways, and the openai-compatible endpoint's configured window is
			// the user's own local server's, which has nothing to do with them.
			// Anything in the baked catalog keeps its curated window regardless —
			// the provider's catalog merge preserves it — so this only lands on models the catalog
			// is missing, which `just models-sync` reports.
			live, err := provider.DiscoverOpenAICompatible(ctx, baseURL, cred, unknownModelContext, modelreg.Active())
			for i := range live {
				live[i].Provider = id
				live[i].Source = "live"
				live[i].BaseURL = baseURL
			}
			return live, err
		}, true
	}
	// User-defined endpoints (config.json "endpoints"): each is its own
	// provider; discover its model list over whichever wire it speaks. The key
	// is optional (most local servers need none) and resolves via
	// APIKeyEnv/auth.json.
	uc, err := config.LoadConfig()
	if err != nil {
		return nil, false
	}
	ep, ok := uc.Endpoints[id]
	if !ok || strings.TrimSpace(ep.BaseURL) == "" {
		return nil, false
	}
	cred, _, _ := build.ResolveCredential(id, "")
	// This endpoint's own configured window, or the unknown floor —
	// never a shared slot's, which belongs to a different server
	// entirely.
	defCtx := unknownModelContext
	if ep.ContextWindow > 0 {
		defCtx = ep.ContextWindow
	}
	return func(ctx context.Context) ([]provider.Model, error) {
		return discoverCompatModels(ctx, id, ep.BaseURL, cred, defCtx,
			ep.IsAnthropic(), build.EndpointAnthropicOptions(ep), ep.ModelDiscovery)
	}, true
}

// refreshGated reports whether a discovery run should be skipped because the
// independent provider groups are current. Forced refreshes bypass both.
func refreshGated(cached provider.ModelCache, force bool) bool {
	return otherRefreshGated(cached, force) && bedrockRefreshGated(cached, force, build.BedrockDiscoveryConfig())
}

func otherRefreshGated(cached provider.ModelCache, force bool) bool {
	return !force && cached.IsCurrent() && cached.Endpoints == endpointsFingerprint()
}

func bedrockRefreshGated(cached provider.ModelCache, force bool, cfg provider.BedrockConfig) bool {
	if force || cached.Version != provider.ModelCacheVersion || cached.BedrockRegion != cfg.Region || cached.BedrockScope != build.BedrockDiscoveryScope() {
		return false
	}
	signing := cfg.HasSigningCredentials()
	if cached.BedrockSigning != signing {
		return false
	}
	return cached.BedrockRetryAt.After(time.Now()) || (provider.ModelCache{FetchedAt: cached.BedrockFetchedAt}).IsFresh()
}

var modelDiscoveryDiagnostic = struct {
	sync.Mutex
	sink func(string)
}{sink: func(msg string) { fmt.Fprintln(os.Stderr, "terva:", msg) }}

func setModelDiscoveryDiagnostic(sink func(string)) func(string) {
	modelDiscoveryDiagnostic.Lock()
	defer modelDiscoveryDiagnostic.Unlock()
	previous := modelDiscoveryDiagnostic.sink
	modelDiscoveryDiagnostic.sink = sink
	return previous
}

func reportModelDiscoveryDiagnostic(msg string) {
	// Delivery and sink changes share the lock, so the TUI can take ownership.
	modelDiscoveryDiagnostic.Lock()
	defer modelDiscoveryDiagnostic.Unlock()
	if modelDiscoveryDiagnostic.sink != nil {
		modelDiscoveryDiagnostic.sink(msg)
	}
}

func modelsForBedrockRegion(cached provider.ModelCache, region string) []provider.Model {
	var out []provider.Model
	scope := build.BedrockDiscoveryScope()
	for _, m := range cached.Models {
		if m.Provider != "amazon-bedrock" || cached.BedrockRegion == region && cached.Version == provider.ModelCacheVersion && cached.BedrockScope == scope {
			out = append(out, m)
		}
	}
	return out
}

type bedrockDiscoverFunc func(context.Context, provider.BedrockConfig, string, provider.ModelCatalog) ([]provider.Model, error)

func refreshBedrockDiscovery(ctx context.Context, cached provider.ModelCache, cfg provider.BedrockConfig, discover bedrockDiscoverFunc) ([]provider.Model, error) {
	var live []provider.Model
	var err error
	if !cfg.HasSigningCredentials() {
		err = fmt.Errorf("%s", cfg.Hint)
	} else {
		live, err = discover(ctx, cfg, "", provider.Builtin())
	}
	if err == nil {
		return live, nil
	}
	// A failed page is not evidence that previously discovered IDs vanished.
	seen := make(map[string]bool, len(live))
	for _, m := range live {
		seen[m.ID] = true
	}
	for _, m := range modelsForBedrockRegion(cached, cfg.Region) {
		if m.Provider == "amazon-bedrock" && !seen[m.ID] {
			live = append(live, m)
		}
	}
	return live, err
}

// endpointsFingerprint is a stable signature of the user's configured
// OpenAI-compatible endpoints (id + base URL). It rides the model cache so a
// change to the endpoint set forces a re-discovery on the next launch instead
// of waiting out the provider's six-hour cache TTL.
func endpointsFingerprint() string {
	cfg, err := config.LoadConfig()
	if err != nil || len(cfg.Endpoints) == 0 {
		return ""
	}
	ids := make([]string, 0, len(cfg.Endpoints))
	for id := range cfg.Endpoints {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	var sb strings.Builder
	for _, id := range ids {
		sb.WriteString(id)
		sb.WriteByte('=')
		sb.WriteString(cfg.Endpoints[id].BaseURL)
		if native := cfg.Endpoints[id].ModelDiscovery; native != "" {
			sb.WriteByte('|')
			sb.WriteString(native)
		}
		sb.WriteByte(';')
	}
	return sb.String()
}
