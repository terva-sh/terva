package agent

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"terva.sh/terva/packages/agent/config"
	"terva.sh/terva/packages/agent/ctrlproto"
	"terva.sh/terva/packages/agent/modelfiles"
	"terva.sh/terva/packages/agent/modelreg"
	"terva.sh/terva/packages/auth"
	"terva.sh/terva/packages/provider"
)

// proxyFixture serves /v1/models from a list the test can change, the way a
// proxy changes its upstream while terva runs.
type proxyFixture struct {
	ids  atomic.Pointer[[]string]
	fail atomic.Bool
	srv  *httptest.Server
}

func newProxyFixture(t *testing.T, ids ...string) *proxyFixture {
	t.Helper()
	p := &proxyFixture{}
	p.set(ids...)
	p.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if p.fail.Load() {
			http.Error(w, "upstream down", http.StatusBadGateway)
			return
		}
		body := `{"data":[`
		for i, id := range *p.ids.Load() {
			if i > 0 {
				body += ","
			}
			body += fmt.Sprintf(`{"id":%q}`, id)
		}
		fmt.Fprint(w, body+`]}`)
	}))
	t.Cleanup(p.srv.Close)
	return p
}

func (p *proxyFixture) set(ids ...string) { p.ids.Store(&ids) }

func refreshFixtureDiscoverers() refreshDiscoverers {
	return refreshDiscoverers{
		deepseek: func(context.Context, string, string) ([]provider.Model, error) { return nil, nil },
		bedrock: func(context.Context, provider.BedrockConfig, string, provider.ModelCatalog) ([]provider.Model, error) {
			return nil, nil
		},
	}
}

func providerModelIDs(id string) []string {
	var out []string
	for _, m := range modelreg.ModelsForProvider(id) {
		out = append(out, m.ID)
	}
	slices.Sort(out)
	return out
}

// The case the feature exists for: a proxy drops one model and adds another
// while terva runs. One refresh makes the catalog and the cache file match it,
// and a second provider's cached list is left alone.
func TestRefreshProviderModelsFollowsAProxyChange(t *testing.T) {
	isolateBedrockRefresh(t)
	t.Cleanup(modelreg.ResetCatalogLayers)
	proxy := newProxyFixture(t, "alpha", "beta")
	if err := config.SaveConfig(config.Config{Endpoints: map[string]config.EndpointConfig{"proxy": {BaseURL: proxy.srv.URL}}}); err != nil {
		t.Fatal(err)
	}
	path := ModelCachePath()
	stamp := time.Now().Add(-time.Hour).UTC()
	if err := modelfiles.SaveCache(path, provider.ModelCache{
		FetchedAt: stamp, Version: provider.ModelCacheVersion,
		Models: []provider.Model{{Provider: "other", ID: "untouched", Source: "live"}},
	}); err != nil {
		t.Fatal(err)
	}

	res, err := refreshProviderModels(context.Background(), path, "proxy", refreshFixtureDiscoverers())
	if err != nil {
		t.Fatal(err)
	}
	if got := providerModelIDs("proxy"); !slices.Equal(got, []string{"alpha", "beta"}) {
		t.Fatalf("first refresh: catalog holds %v", got)
	}
	if len(res.Providers) != 1 || res.Providers[0].Models != 2 || !slices.Equal(res.Providers[0].Added, []string{"alpha", "beta"}) {
		t.Fatalf("first refresh reported %+v", res.Providers)
	}

	proxy.set("beta", "gamma")
	res, err = refreshProviderModels(context.Background(), path, "proxy", refreshFixtureDiscoverers())
	if err != nil {
		t.Fatal(err)
	}
	want := ctrlproto.ModelsRefreshRow{Provider: "proxy", Models: 2, Added: []string{"gamma"}, Removed: []string{"alpha"}}
	if got := res.Providers[0]; got.Provider != want.Provider || got.Models != want.Models ||
		!slices.Equal(got.Added, want.Added) || !slices.Equal(got.Removed, want.Removed) || got.Error != "" {
		t.Fatalf("second refresh reported %+v, want %+v", got, want)
	}
	if got := providerModelIDs("proxy"); !slices.Equal(got, []string{"beta", "gamma"}) {
		t.Fatalf("second refresh: catalog holds %v", got)
	}

	cached, err := modelfiles.LoadCache(path)
	if err != nil {
		t.Fatal(err)
	}
	var cachedIDs []string
	for _, m := range cached.Models {
		cachedIDs = append(cachedIDs, m.Provider+"/"+m.ID)
	}
	slices.Sort(cachedIDs)
	if !slices.Equal(cachedIDs, []string{"other/untouched", "proxy/beta", "proxy/gamma"}) {
		t.Fatalf("cache holds %v", cachedIDs)
	}
	if !cached.FetchedAt.Equal(stamp) {
		t.Errorf("a one-provider refresh moved the cache timestamp from %v to %v", stamp, cached.FetchedAt)
	}
}

// A failed discovery is no evidence that the models went away. The provider
// keeps its list, and the row carries the error.
func TestRefreshProviderModelsKeepsTheListWhenDiscoveryFails(t *testing.T) {
	isolateBedrockRefresh(t)
	t.Cleanup(modelreg.ResetCatalogLayers)
	proxy := newProxyFixture(t, "alpha")
	if err := config.SaveConfig(config.Config{Endpoints: map[string]config.EndpointConfig{"proxy": {BaseURL: proxy.srv.URL}}}); err != nil {
		t.Fatal(err)
	}
	path := ModelCachePath()
	if _, err := refreshProviderModels(context.Background(), path, "proxy", refreshFixtureDiscoverers()); err != nil {
		t.Fatal(err)
	}

	proxy.fail.Store(true)
	res, err := refreshProviderModels(context.Background(), path, "proxy", refreshFixtureDiscoverers())
	if err != nil {
		t.Fatal(err)
	}
	row := res.Providers[0]
	if row.Error == "" || len(row.Added) != 0 || len(row.Removed) != 0 || row.Models != 1 {
		t.Fatalf("a failed refresh reported %+v", row)
	}
	if got := providerModelIDs("proxy"); !slices.Equal(got, []string{"alpha"}) {
		t.Fatalf("a failed refresh left the catalog holding %v", got)
	}
}

// An explicit provider that terva cannot list is a refusal, not an empty row.
// An unscoped refresh asks only the providers that it can reach.
func TestRefreshProviderModelsScope(t *testing.T) {
	isolateBedrockRefresh(t)
	t.Cleanup(modelreg.ResetCatalogLayers)
	proxy := newProxyFixture(t, "alpha")
	if err := config.SaveConfig(config.Config{Endpoints: map[string]config.EndpointConfig{"proxy": {BaseURL: proxy.srv.URL}}}); err != nil {
		t.Fatal(err)
	}
	path := ModelCachePath()

	_, err := refreshProviderModels(context.Background(), path, "openai", refreshFixtureDiscoverers())
	var cerr *ctrlproto.Error
	if !errors.As(err, &cerr) || cerr.Code != ctrlproto.CodeBadRequest {
		t.Fatalf("refreshing a provider with no credential: err %v, want bad_request", err)
	}

	res, err := refreshProviderModels(context.Background(), path, "", refreshFixtureDiscoverers())
	if err != nil {
		t.Fatal(err)
	}
	var asked []string
	for _, r := range res.Providers {
		asked = append(asked, r.Provider)
	}
	if !slices.Equal(asked, []string{"proxy"}) {
		t.Fatalf("an unscoped refresh with one endpoint and no credentials asked %v", asked)
	}
}

// A done ctx must not lose a free lock. A select with both cases ready picks
// at random, and the refresh would then discard every result it held.
func TestLockCatalogWriteTakesAFreeLockUnderADoneContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for range 200 {
		if err := lockCatalogWrite(ctx); err != nil {
			t.Fatalf("a free lock was refused under a done ctx: %v", err)
		}
		unlockCatalogWrite()
	}
}

// A background sweep that began before an explicit refresh finished keeps the
// refresh's rows for that provider, and its own rows for every other.
func TestBackgroundSweepKeepsANewerExplicitRefresh(t *testing.T) {
	isolateBedrockRefresh(t)
	t.Cleanup(modelreg.ResetCatalogLayers)
	t.Cleanup(func() { clear(discoveredAt); clear(discoveredRows) })
	proxy := newProxyFixture(t, "fresh")
	if err := config.SaveConfig(config.Config{Endpoints: map[string]config.EndpointConfig{"proxy": {BaseURL: proxy.srv.URL}}}); err != nil {
		t.Fatal(err)
	}
	path := ModelCachePath()
	sweepStart := time.Now()
	if _, err := refreshProviderModels(context.Background(), path, "proxy", refreshFixtureDiscoverers()); err != nil {
		t.Fatal(err)
	}
	sweep := []provider.Model{
		{Provider: "proxy", ID: "stale", Source: "live"},
		{Provider: "other", ID: "kept", Source: "live"},
	}

	var got []string
	for _, m := range keepNewerExplicit(sweep, sweepStart, nil, nil) {
		got = append(got, m.Provider+"/"+m.ID)
	}
	slices.Sort(got)
	if !slices.Equal(got, []string{"other/kept", "proxy/fresh"}) {
		t.Fatalf("a sweep older than the refresh wrote %v", got)
	}

	// A sweep that began after the refresh has the newer answer itself.
	if out := keepNewerExplicit(sweep, time.Now(), []string{"proxy", "other"}, nil); len(out) != 2 || out[0].ID != "stale" {
		t.Fatalf("a sweep newer than the refresh lost its own rows: %+v", out)
	}
}

// Bedrock rows written to a cache with no Bedrock label are labelled, so the
// next launch loads them rather than dropping them.
func TestRefreshLabelsBedrockRowsInAnUnlabelledCache(t *testing.T) {
	isolateBedrockRefresh(t)
	t.Cleanup(modelreg.ResetCatalogLayers)
	t.Cleanup(func() { clear(discoveredAt); clear(discoveredRows) })
	t.Setenv("AWS_ACCESS_KEY_ID", "fixture-ak")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "fixture-sk")
	d := refreshFixtureDiscoverers()
	d.bedrock = func(context.Context, provider.BedrockConfig, string, provider.ModelCatalog) ([]provider.Model, error) {
		return []provider.Model{{Provider: "amazon-bedrock", ID: "fixture-bedrock", Source: "live"}}, nil
	}
	path := ModelCachePath()
	if _, err := refreshProviderModels(context.Background(), path, "amazon-bedrock", d); err != nil {
		t.Fatal(err)
	}

	modelreg.ResetCatalogLayers()
	LoadCachedModels()
	if _, err := modelreg.FindModel("amazon-bedrock", "fixture-bedrock"); err != nil {
		t.Fatalf("the next launch dropped the refreshed Bedrock row: %v", err)
	}
	cached, _ := modelfiles.LoadCache(path)
	if !cached.BedrockFetchedAt.IsZero() || !cached.FetchedAt.IsZero() {
		t.Errorf("a refresh marked the cache fresh: %+v", cached)
	}
}

// An attached TUI lists a compatible slot itself after a refresh, because the
// slot's models never reach the cache file it reads.
func TestReloadAttachedCatalogListsCompatibleSlots(t *testing.T) {
	isolateBedrockRefresh(t)
	t.Cleanup(modelreg.ResetCatalogLayers)
	proxy := newProxyFixture(t, "slot-a", "slot-b")
	if err := config.AuthStoreFor().SetCompatEndpoint(provider.OpenAICompatProvider, "", auth.CompatEndpoint{BaseURL: proxy.srv.URL}); err != nil {
		t.Fatal(err)
	}
	modelreg.RegisterExtraModel(provider.Model{Provider: provider.OpenAICompatProvider, ID: "gone", Source: "live"})

	ReloadAttachedCatalog(provider.OpenAICompatProvider)

	if got := providerModelIDs(provider.OpenAICompatProvider); !slices.Equal(got, []string{"slot-a", "slot-b"}) {
		t.Fatalf("after the reload the slot holds %v", got)
	}
}

// The model chosen at login for a compatible slot survives a refresh in which
// the server stopped listing it. A discovered row with its id replaced it on
// the first refresh, and the second refresh would prune it as discovered.
func TestRefreshKeepsTheCompatibleSlotsConfiguredDefault(t *testing.T) {
	isolateBedrockRefresh(t)
	t.Cleanup(modelreg.ResetCatalogLayers)
	t.Cleanup(func() { clear(discoveredAt); clear(discoveredRows) })
	proxy := newProxyFixture(t, "chosen", "other")
	slot := provider.OpenAICompatProvider
	if err := config.AuthStoreFor().SetCompatEndpoint(slot, "", auth.CompatEndpoint{BaseURL: proxy.srv.URL, Model: "chosen"}); err != nil {
		t.Fatal(err)
	}
	LoadCompatModel()
	path := ModelCachePath()

	if _, err := refreshProviderModels(context.Background(), path, slot, refreshFixtureDiscoverers()); err != nil {
		t.Fatal(err)
	}
	proxy.set("other")
	if _, err := refreshProviderModels(context.Background(), path, slot, refreshFixtureDiscoverers()); err != nil {
		t.Fatal(err)
	}
	if got := providerModelIDs(slot); !slices.Equal(got, []string{"chosen", "other"}) {
		t.Fatalf("after the server dropped the configured model, the slot holds %v", got)
	}
}

// Two explicit refreshes overlap: the first asks the proxy, the proxy
// changes, the second asks and writes, and only then does the first answer.
// The first holds the older list, so it must not write it over the second's.
func TestAnOlderExplicitRefreshDoesNotOverwriteANewerOne(t *testing.T) {
	isolateBedrockRefresh(t)
	t.Cleanup(modelreg.ResetCatalogLayers)
	t.Cleanup(func() { clear(discoveredAt); clear(discoveredRows) })
	var current atomic.Pointer[string]
	old := `{"data":[{"id":"old"}]}`
	current.Store(&old)
	held := make(chan struct{})
	release := make(chan struct{})
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		body := *current.Load()
		if calls.Add(1) == 1 {
			close(held) // the first refresh has its answer, and waits
			<-release
		}
		fmt.Fprint(w, body)
	}))
	t.Cleanup(srv.Close)
	if err := config.SaveConfig(config.Config{Endpoints: map[string]config.EndpointConfig{"proxy": {BaseURL: srv.URL}}}); err != nil {
		t.Fatal(err)
	}
	path := ModelCachePath()

	first := make(chan ctrlproto.ModelsRefreshResult, 1)
	go func() {
		res, _ := refreshProviderModels(context.Background(), path, "proxy", refreshFixtureDiscoverers())
		first <- res
	}()
	<-held
	newer := `{"data":[{"id":"new"}]}`
	current.Store(&newer)
	if _, err := refreshProviderModels(context.Background(), path, "proxy", refreshFixtureDiscoverers()); err != nil {
		t.Fatal(err)
	}
	close(release)
	res := <-first

	if got := providerModelIDs("proxy"); !slices.Equal(got, []string{"new"}) {
		t.Fatalf("the older refresh landed last and left %v", got)
	}
	if row := res.Providers[0]; len(row.Added) != 0 || len(row.Removed) != 0 || row.Error != "" {
		t.Errorf("the superseded refresh reported a change: %+v", row)
	}
	cached, _ := modelfiles.LoadCache(path)
	if len(cached.Models) != 1 || cached.Models[0].ID != "new" {
		t.Errorf("the cache holds %+v, want the newer list", cached.Models)
	}
}

// The sweep stamps each provider that answered it, an empty answer included,
// and not DeepSeek's cached rows after its discovery failed. A stamp is what
// stops an older explicit refresh from writing over the sweep.
func TestSweepStampsTheProvidersThatAnswered(t *testing.T) {
	isolateBedrockRefresh(t)
	t.Cleanup(modelreg.ResetCatalogLayers)
	t.Cleanup(func() { clear(discoveredAt); clear(discoveredRows) })
	t.Setenv("DEEPSEEK_API_KEY", "fixture-deepseek-key")
	empty := newProxyFixture(t)
	full := newProxyFixture(t, "kept")
	if err := config.SaveConfig(config.Config{Endpoints: map[string]config.EndpointConfig{
		"emptied": {BaseURL: empty.srv.URL},
		"full":    {BaseURL: full.srv.URL},
	}}); err != nil {
		t.Fatal(err)
	}
	path := ModelCachePath()
	if err := modelfiles.SaveCache(path, provider.ModelCache{Models: []provider.Model{{Provider: "deepseek", ID: "cached-ds", Source: "live"}}}); err != nil {
		t.Fatal(err)
	}
	failing := func(context.Context, string, string) ([]provider.Model, error) { return nil, errors.New("down") }
	sweepStart := time.Now()
	refreshModelsWithDiscovery(path, true, refreshFixtureDiscoverers().bedrock, failing)

	for _, id := range []string{"emptied", "full"} {
		if discoveredAt[id].Before(sweepStart) {
			t.Errorf("%s answered the sweep but carries no stamp", id)
		}
	}
	if _, ok := discoveredAt["deepseek"]; ok {
		t.Error("DeepSeek's cached rows after a failure were stamped as an answer")
	}
	if _, err := modelreg.FindModel("deepseek", "cached-ds"); err != nil {
		t.Errorf("the sweep dropped DeepSeek's cached rows: %v", err)
	}
}

// A cache that cannot be written still leaves the new list in the catalog,
// and the result says the next launch will not see it.
func TestRefreshReportsAnUnwritableCache(t *testing.T) {
	isolateBedrockRefresh(t)
	t.Cleanup(modelreg.ResetCatalogLayers)
	t.Cleanup(func() { clear(discoveredAt); clear(discoveredRows) })
	proxy := newProxyFixture(t, "alpha")
	if err := config.SaveConfig(config.Config{Endpoints: map[string]config.EndpointConfig{"proxy": {BaseURL: proxy.srv.URL}}}); err != nil {
		t.Fatal(err)
	}
	// A path under a regular file can never be written.
	blocker := filepath.Join(config.TervaHome(), "not-a-dir")
	if err := os.WriteFile(blocker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	res, err := refreshProviderModels(context.Background(), filepath.Join(blocker, "models-cache.json"), "proxy", refreshFixtureDiscoverers())
	if err != nil {
		t.Fatal(err)
	}
	if res.CacheError == "" {
		t.Fatal("an unwritable cache was not reported")
	}
	if got := providerModelIDs("proxy"); !slices.Equal(got, []string{"alpha"}) {
		t.Fatalf("the catalog holds %v after a failed cache write", got)
	}
	// The order holds without the file: a sweep that began before this
	// refresh keeps the refresh's rows.
	stale := []provider.Model{{Provider: "proxy", ID: "stale", Source: "live"}}
	if out := keepNewerExplicit(stale, time.Now().Add(-time.Hour), nil, nil); len(out) != 1 || out[0].ID != "alpha" {
		t.Fatalf("an older sweep wrote %+v over a refresh whose cache write failed", out)
	}
}

// When every provider that answers the sweep answers with no models, the
// sweep keeps those empty answers and stamps them. Falling back to the cache
// would bring the removed models back and leave them open to an older
// explicit refresh.
func TestSweepKeepsAnAllEmptyAnswer(t *testing.T) {
	isolateBedrockRefresh(t)
	t.Cleanup(modelreg.ResetCatalogLayers)
	t.Cleanup(func() { clear(discoveredAt); clear(discoveredRows) })
	empty := newProxyFixture(t)
	if err := config.SaveConfig(config.Config{Endpoints: map[string]config.EndpointConfig{"emptied": {BaseURL: empty.srv.URL}}}); err != nil {
		t.Fatal(err)
	}
	path := ModelCachePath()
	if err := modelfiles.SaveCache(path, provider.ModelCache{Models: []provider.Model{{Provider: "emptied", ID: "removed", Source: "live"}}}); err != nil {
		t.Fatal(err)
	}
	modelreg.SetLiveModels([]provider.Model{{Provider: "emptied", ID: "removed", Source: "live"}})
	sweepStart := time.Now()
	refreshModelsWithDiscovery(path, true, refreshFixtureDiscoverers().bedrock, refreshFixtureDiscoverers().deepseek)

	if _, err := modelreg.FindModel("emptied", "removed"); err == nil {
		t.Error("the sweep brought back a model the provider no longer lists")
	}
	if discoveredAt["emptied"].Before(sweepStart) {
		t.Error("an empty answer carries no stamp")
	}
}

// Bedrock rows that the cache cannot take, because it holds another region's
// list, are reported rather than skipped in silence.
func TestRefreshReportsBedrockRowsTheCacheCannotTake(t *testing.T) {
	isolateBedrockRefresh(t)
	t.Cleanup(modelreg.ResetCatalogLayers)
	t.Cleanup(func() { clear(discoveredAt); clear(discoveredRows) })
	t.Setenv("AWS_ACCESS_KEY_ID", "fixture-ak")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "fixture-sk")
	path := ModelCachePath()
	if err := modelfiles.SaveCache(path, provider.ModelCache{Version: provider.ModelCacheVersion, BedrockRegion: "eu-north-9", BedrockScope: "elsewhere"}); err != nil {
		t.Fatal(err)
	}
	d := refreshFixtureDiscoverers()
	d.bedrock = func(context.Context, provider.BedrockConfig, string, provider.ModelCatalog) ([]provider.Model, error) {
		return []provider.Model{{Provider: "amazon-bedrock", ID: "fixture-bedrock", Source: "live"}}, nil
	}
	res, err := refreshProviderModels(context.Background(), path, "amazon-bedrock", d)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.CacheError, "amazon-bedrock was not saved") {
		t.Fatalf("cache_error = %q, want the skipped Bedrock rows named", res.CacheError)
	}
	if _, err := modelreg.FindModel("amazon-bedrock", "fixture-bedrock"); err != nil {
		t.Errorf("the running catalog lost the refreshed row: %v", err)
	}
}

// A sweep that serves a provider from the cache file, because the cache gate
// held or the provider did not answer, does not write those rows over an
// explicit refresh that finished before the sweep began and whose cache write
// failed. The recorded rows are never older than the file.
func TestCachedSweepRowsDoNotOverwriteAnUnsavedRefresh(t *testing.T) {
	isolateBedrockRefresh(t)
	t.Cleanup(modelreg.ResetCatalogLayers)
	t.Cleanup(func() { clear(discoveredAt); clear(discoveredRows) })
	proxy := newProxyFixture(t, "new")
	if err := config.SaveConfig(config.Config{Endpoints: map[string]config.EndpointConfig{"proxy": {BaseURL: proxy.srv.URL}}}); err != nil {
		t.Fatal(err)
	}
	path := ModelCachePath()
	// A current cache, so the sweep's own discovery is gated and it serves
	// the file's rows.
	if err := modelfiles.SaveCache(path, provider.ModelCache{
		FetchedAt: time.Now().UTC(), Version: provider.ModelCacheVersion, Endpoints: endpointsFingerprint(),
		Models: []provider.Model{{Provider: "proxy", ID: "old", Source: "live"}},
	}); err != nil {
		t.Fatal(err)
	}
	// The refresh lands in the catalog, and its cache write fails.
	blocker := filepath.Join(config.TervaHome(), "not-a-dir")
	if err := os.WriteFile(blocker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if res, err := refreshProviderModels(context.Background(), filepath.Join(blocker, "c.json"), "proxy", refreshFixtureDiscoverers()); err != nil || res.CacheError == "" {
		t.Fatalf("setup: refresh err %v, cache_error %q", err, res.CacheError)
	}

	// Bedrock is configured so the sweep is not fully gated and runs its write.
	t.Setenv("AWS_ACCESS_KEY_ID", "fixture-ak")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "fixture-sk")
	refreshModelsWithDiscovery(path, false, refreshFixtureDiscoverers().bedrock, refreshFixtureDiscoverers().deepseek)

	if got := providerModelIDs("proxy"); !slices.Equal(got, []string{"new"}) {
		t.Fatalf("the sweep served %v from the cache over the refresh", got)
	}
}

// A recorded list does not bring back the models of a provider the sweep no
// longer serves at all, such as an endpoint that was removed.
func TestSweepDoesNotResurrectARemovedProvider(t *testing.T) {
	isolateBedrockRefresh(t)
	t.Cleanup(modelreg.ResetCatalogLayers)
	recordDiscovery("gone", time.Now().Add(-time.Hour), []provider.Model{{Provider: "gone", ID: "ghost", Source: "live"}})
	out := keepNewerExplicit([]provider.Model{{Provider: "kept", ID: "k", Source: "live"}}, time.Now(), []string{"kept"}, nil)
	for _, m := range out {
		if m.Provider == "gone" {
			t.Fatalf("a removed provider came back: %+v", out)
		}
	}
}

// A sweep whose discovery of a provider failed keeps that provider's recorded
// rows, rather than dropping it from the live layer.
func TestSweepKeepsRecordedRowsWhenItsDiscoveryFails(t *testing.T) {
	isolateBedrockRefresh(t)
	recordDiscovery("flaky", time.Now().Add(-time.Hour), []provider.Model{{Provider: "flaky", ID: "f", Source: "live"}})
	out := keepNewerExplicit([]provider.Model{{Provider: "kept", ID: "k", Source: "live"}}, time.Now(), []string{"kept"}, []string{"flaky"})
	var ids []string
	for _, m := range out {
		ids = append(ids, m.Provider+"/"+m.ID)
	}
	slices.Sort(ids)
	if !slices.Equal(ids, []string{"flaky/f", "kept/k"}) {
		t.Fatalf("after a failed discovery the sweep holds %v", ids)
	}
}

// A failed Bedrock discovery keeps Bedrock's recorded rows, like any other
// provider whose discovery failed, even with no Bedrock rows in the cache.
func TestSweepKeepsBedrockRowsWhenBedrockFails(t *testing.T) {
	isolateBedrockRefresh(t)
	t.Cleanup(modelreg.ResetCatalogLayers)
	t.Setenv("AWS_ACCESS_KEY_ID", "fixture-ak")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "fixture-sk")
	recordDiscovery("amazon-bedrock", time.Now().Add(-time.Hour), []provider.Model{{Provider: "amazon-bedrock", ID: "refreshed", Source: "live"}})
	failing := func(context.Context, provider.BedrockConfig, string, provider.ModelCatalog) ([]provider.Model, error) {
		return nil, errors.New("throttled")
	}
	refreshModelsWithDiscovery(ModelCachePath(), true, failing, refreshFixtureDiscoverers().deepseek)
	if _, err := modelreg.FindModel("amazon-bedrock", "refreshed"); err != nil {
		t.Fatalf("a failed Bedrock discovery dropped the refreshed rows: %v", err)
	}
}
