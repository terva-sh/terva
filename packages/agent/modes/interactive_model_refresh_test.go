package modes

import (
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"terva.sh/terva/packages/agent/ctrlproto"
)

// The status line names what changed, and a failed provider makes the line
// an error even when the other providers succeeded.
func TestModelRefreshSummary(t *testing.T) {
	cases := []struct {
		name   string
		res    ctrlproto.ModelsRefreshResult
		want   string
		failed bool
	}{
		{"one changed", ctrlproto.ModelsRefreshResult{Providers: []ctrlproto.ModelsRefreshRow{
			{Provider: "cpa", Models: 12, Added: []string{"x", "y"}, Removed: []string{"z"}}}},
			"cpa: 12 models (+2 −1)", false},
		{"one unchanged", ctrlproto.ModelsRefreshResult{Providers: []ctrlproto.ModelsRefreshRow{
			{Provider: "cpa", Models: 12}}},
			"cpa: 12 models (no change)", false},
		{"one failed", ctrlproto.ModelsRefreshResult{Providers: []ctrlproto.ModelsRefreshRow{
			{Provider: "cpa", Models: 12, Error: "502 bad gateway"}}},
			"cpa: 502 bad gateway", true},
		{"several, one failed", ctrlproto.ModelsRefreshResult{Providers: []ctrlproto.ModelsRefreshRow{
			{Provider: "a", Models: 3, Added: []string{"n"}},
			{Provider: "b", Models: 4},
			{Provider: "c", Error: "down"}}},
			"refreshed 2 providers: 7 models (+1 −0) · failed: c", true},
		{"several, one succeeded", ctrlproto.ModelsRefreshResult{Providers: []ctrlproto.ModelsRefreshRow{
			{Provider: "a", Models: 3},
			{Provider: "c", Error: "down"}}},
			"refreshed 1 provider: 3 models (no change) · failed: c", true},
		{"none", ctrlproto.ModelsRefreshResult{}, "no provider with a model list", false},
		{"cache not written", ctrlproto.ModelsRefreshResult{CacheError: "disk full", Providers: []ctrlproto.ModelsRefreshRow{
			{Provider: "cpa", Models: 2}}},
			"cpa: 2 models (no change) · not saved for the next launch: disk full", true},
	}
	for _, c := range cases {
		got, failed := modelRefreshSummary(c.res)
		if !strings.Contains(got, c.want) || failed != c.failed {
			t.Errorf("%s: got (%q, %v), want it to contain %q with failed=%v", c.name, got, failed, c.want, c.failed)
		}
	}
}

// A change that arrives while an attached TUI is reloading is not dropped: the
// running reload goes round again. Changes that pile up during one reload
// cost one more reload, not one each.
func TestRemoteCatalogReloadNeverDropsAChange(t *testing.T) {
	started := make(chan struct{}, 8)
	release := make(chan struct{})
	var calls atomic.Int32
	i := &Interactive{}
	i.cfg.ReloadModelCatalog = func(string) {
		calls.Add(1)
		started <- struct{}{}
		<-release
	}

	i.reloadCatalogAfterRemoteChange()
	<-started // the first reload is running
	i.reloadCatalogAfterRemoteChange()
	i.reloadCatalogAfterRemoteChange()
	if !i.modelRefreshBusy.CompareAndSwap(false, true) {
		t.Fatal("a remote reload holds the ctrl+r flag, so ctrl+r would be refused")
	}
	i.modelRefreshBusy.Store(false)
	release <- struct{}{}
	<-started // the second round, for the changes that came in meanwhile
	close(release)

	deadline := time.After(5 * time.Second)
	for i.catalogReloadBusy.Load() {
		select {
		case <-deadline:
			t.Fatal("the reload loop did not finish")
		default:
			runtime.Gosched()
		}
	}
	if n := calls.Load(); n != 2 {
		t.Fatalf("reloads = %d, want 2: the first, and one for the changes during it", n)
	}
}
