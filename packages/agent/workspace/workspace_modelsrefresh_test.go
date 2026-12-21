package workspace

import (
	"context"
	"errors"
	"testing"

	"terva.sh/terva/packages/agent/ctrlproto"
)

// Without a host hook the verb refuses with a code a client can branch on,
// rather than answering an empty result that reads as "nothing changed".
func TestModelsRefreshUnsupportedWithoutAHook(t *testing.T) {
	w := &Workspace{ctx: context.Background(), diag: func(string) {}, sessions: map[string]*wsSession{}}
	_, err := w.ModelsRefresh(context.Background(), ctrlproto.ModelsRefreshParams{Provider: "cpa"})
	if code := wireCode(t, err); code != ctrlproto.CodeUnsupported {
		t.Fatalf("code %q, want %q", code, ctrlproto.CodeUnsupported)
	}
}

// A refresh hands the provider to the host and tells every client to re-read
// the model list. A refusal from the host sends no such signal.
func TestModelsRefreshCallsTheHookAndBroadcasts(t *testing.T) {
	w := &Workspace{ctx: context.Background(), diag: func(string) {}, sessions: map[string]*wsSession{}}
	events := w.events().add(nil, true)

	var asked string
	w.EnableModelsRefresh(func(_ context.Context, id string) (ctrlproto.ModelsRefreshResult, error) {
		asked = id
		if id == "broken" {
			return ctrlproto.ModelsRefreshResult{}, errors.New("no list")
		}
		return ctrlproto.ModelsRefreshResult{Providers: []ctrlproto.ModelsRefreshRow{{Provider: id, Models: 3}}}, nil
	})

	if _, err := w.ModelsRefresh(context.Background(), ctrlproto.ModelsRefreshParams{Provider: "broken"}); err == nil {
		t.Fatal("the host's refusal did not reach the caller")
	}
	select {
	case ev := <-events:
		t.Fatalf("a refused refresh broadcast %+v", ev)
	default:
	}

	res, err := w.ModelsRefresh(context.Background(), ctrlproto.ModelsRefreshParams{Provider: "cpa"})
	if err != nil {
		t.Fatal(err)
	}
	if asked != "cpa" || len(res.Providers) != 1 || res.Providers[0].Models != 3 {
		t.Fatalf("hook asked %q, result %+v", asked, res)
	}
	ev := <-events
	if ev.Type != ctrlproto.EventSurfaceUpdated || ev.SurfaceID != "models" {
		t.Fatalf("want surface_updated(models), got %+v", ev)
	}
}
