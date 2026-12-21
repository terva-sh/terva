package modes

import (
	"context"
	"fmt"
	"strings"
	"time"

	"terva.sh/terva/packages/agent/ctrlproto"
	"terva.sh/terva/packages/i18n"
)

// modelRefreshTimeout bounds one ctrl+r refresh. The daemon bounds its own
// discovery at twenty seconds, so this only stops a dead connection from
// holding the busy flag.
const modelRefreshTimeout = 30 * time.Second

// refreshProviderModels re-lists prov's models through the carrier, or every
// provider's when prov is empty. It runs off the input goroutine, because a
// slow proxy takes seconds to answer. The picker picks up the new rows from
// the catalog revision, and the status line reports the outcome.
func (i *Interactive) refreshProviderModels(prov string) {
	rc, ok := i.cfg.Carrier.(ctrlproto.ModelsRefreshController)
	if !ok {
		i.setStatusErr(i18n.T("model refresh: not available from this session"))
		i.invalidate()
		return
	}
	if !i.modelRefreshBusy.CompareAndSwap(false, true) {
		i.setStatusErr(i18n.T("model refresh: one is already running"))
		i.invalidate()
		return
	}
	label := prov
	if label == "" {
		label = i18n.T("every provider")
	}
	i.setStatusOK(i18n.T("refreshing models for %s…", label))
	i.invalidate()
	go func() {
		defer i.modelRefreshBusy.Store(false)
		ctx, cancel := context.WithTimeout(i.carrierCtx(), modelRefreshTimeout)
		defer cancel()
		res, err := rc.ModelsRefresh(ctx, ctrlproto.ModelsRefreshParams{Provider: prov})
		if err == nil {
			// Through the same one-at-a-time reloader the daemon's broadcast
			// uses, so the two reloads a refresh causes run in order, and the
			// second folds into the first when it is still waiting.
			i.reloadCatalogAfterRemoteChange()
		}
		i.runOnMain(func() {
			if err != nil {
				i.setStatusErr(i18n.T("model refresh: %s", err))
			} else if msg, failed := modelRefreshSummary(res); failed {
				i.setStatusErr(msg)
			} else {
				i.setStatusOK(msg)
			}
			i.invalidate()
		})
	}()
}

// reloadCatalogAfterRemoteChange re-reads an attached TUI's catalog when the
// daemon says the models changed. A no-op for the in-process TUI, which shares
// the daemon's catalog.
//
// One reload runs at a time. A change that arrives during it sets the pending
// flag, and the running reload goes round once more, so no broadcast is lost.
// It has its own flags, so it never refuses a ctrl+r.
func (i *Interactive) reloadCatalogAfterRemoteChange() {
	reload := i.cfg.ReloadModelCatalog
	if reload == nil {
		return
	}
	i.catalogReloadPending.Store(true)
	if !i.catalogReloadBusy.CompareAndSwap(false, true) {
		return
	}
	go func() {
		for {
			for i.catalogReloadPending.Swap(false) {
				reload("")
				i.runOnMain(i.invalidate)
			}
			i.catalogReloadBusy.Store(false)
			// ⚠️ A change that set pending after the last Swap and before the
			// Store found busy still set, and went away. Take it here.
			if !i.catalogReloadPending.Load() || !i.catalogReloadBusy.CompareAndSwap(false, true) {
				return
			}
		}
	}()
}

// modelRefreshSummary renders a refresh result as one status line, and
// reports whether any provider failed.
func modelRefreshSummary(res ctrlproto.ModelsRefreshResult) (string, bool) {
	msg, failed := modelRefreshRows(res)
	if res.CacheError != "" {
		return msg + " · " + i18n.T("not saved for the next launch: %s", res.CacheError), true
	}
	return msg, failed
}

func modelRefreshRows(res ctrlproto.ModelsRefreshResult) (string, bool) {
	if len(res.Providers) == 0 {
		return i18n.T("model refresh: no provider with a model list to ask"), false
	}
	if len(res.Providers) == 1 {
		r := res.Providers[0]
		if r.Error != "" {
			return i18n.T("model refresh: %s: %s", r.Provider, r.Error), true
		}
		return i18n.T("%s: %d models %s", r.Provider, r.Models, refreshDelta(len(r.Added), len(r.Removed))), false
	}
	var models, added, removed int
	var failed []string
	for _, r := range res.Providers {
		if r.Error != "" {
			failed = append(failed, r.Provider)
			continue
		}
		models += r.Models
		added += len(r.Added)
		removed += len(r.Removed)
	}
	msg := i18n.TN(len(res.Providers)-len(failed), "refreshed %d provider: %d models %s", "refreshed %d providers: %d models %s",
		len(res.Providers)-len(failed), models, refreshDelta(added, removed))
	if len(failed) > 0 {
		return msg + " · " + i18n.T("failed: %s", strings.Join(failed, ", ")), true
	}
	return msg, false
}

// refreshDelta is "(+2 −1)", or "(no change)".
func refreshDelta(added, removed int) string {
	if added == 0 && removed == 0 {
		return i18n.T("(no change)")
	}
	return fmt.Sprintf("(+%d −%d)", added, removed)
}
