package core

import (
	"context"
	"testing"

	"terva.sh/terva/packages/provider"
)

// swapFakeClient is a no-op client; these tests exercise only the model-swap
// bookkeeping on Agent, not any request round-trip.
type swapFakeClient struct{ name string }

func (c *swapFakeClient) Name() string { return c.name }
func (c *swapFakeClient) Stream(ctx context.Context, req provider.Request) (<-chan provider.Event, error) {
	return nil, nil
}

// TestSetModelRefreshesMaxTokens: a /model swap must re-derive the agent's maxTokens
// from the target model's MaxOutput. MaxTokens is seeded once at build time
// from the launch model; without the refresh a swap to a lower-cap model
// leaves the field pinned to the old (larger) budget, which then misreports in
// cost/context accounting and terva_status.
func TestSetModelRefreshesMaxTokens(t *testing.T) {
	testCatalog.SetUserModels([]provider.Model{
		{Provider: "anthropic", ID: "big-cap", DisplayName: "Big", ContextWindow: 200000, MaxOutput: 128000, Source: "user"},
		{Provider: "anthropic", ID: "small-cap", DisplayName: "Small", ContextWindow: 200000, MaxOutput: 64000, Source: "user"},
		{Provider: "anthropic", ID: "no-cap", DisplayName: "NoCap", ContextWindow: 200000, MaxOutput: 0, Source: "user"},
	})
	t.Cleanup(func() { testCatalog.SetUserModels(nil) })

	a := &Agent{model: "big-cap", maxTokens: 128000}
	a.SetCatalog(testCatalog)

	// Swap down to the lower-cap model: MaxTokens must follow.
	a.SetModel("small-cap")
	if a.maxTokens != 64000 {
		t.Fatalf("after swap to small-cap, MaxTokens = %d; want 64000", a.maxTokens)
	}

	// Swap back up: MaxTokens must grow again.
	a.SetModel("big-cap")
	if a.maxTokens != 128000 {
		t.Fatalf("after swap back to big-cap, MaxTokens = %d; want 128000", a.maxTokens)
	}
}

// TestSetModelRefreshUnknownAndUncapped: an id the catalog does not know says
// nothing about its cap, so the previous budget stays. A model the catalog lists
// with no cap is different: its budget becomes 0, which each request builder
// reads as its own wire's default. Keeping the old budget there once sent a
// local model the 8192 or 128000 of whatever model came before it.
func TestSetModelRefreshUnknownAndUncapped(t *testing.T) {
	testCatalog.SetUserModels([]provider.Model{
		{Provider: "anthropic", ID: "no-cap", DisplayName: "NoCap", ContextWindow: 200000, MaxOutput: 0, Source: "user"},
	})
	t.Cleanup(func() { testCatalog.SetUserModels(nil) })

	a := &Agent{model: "big-cap", maxTokens: 128000}
	a.SetCatalog(testCatalog)

	// Unknown id: keep the previous budget.
	a.SetModel("totally-unknown-model")
	if a.maxTokens != 128000 {
		t.Fatalf("unknown-model swap changed MaxTokens to %d; want 128000 preserved", a.maxTokens)
	}

	// Listed with no cap: the budget follows the model to 0.
	a.SetModel("no-cap")
	if a.maxTokens != 0 {
		t.Fatalf("no-cap swap left MaxTokens at %d; want 0 so the wire decides", a.maxTokens)
	}
}

// TestSwapToUncappedModelSendsNoOldCap checks the request itself, not the field:
// after a swap from a capped model to one with no cap, the next request must
// not carry the old model's cap.
func TestSwapToUncappedModelSendsNoOldCap(t *testing.T) {
	testCatalog.SetUserModels([]provider.Model{
		{Provider: "advance-fake", ID: "capped", ContextWindow: 32768, MaxOutput: 8192, Source: "user"},
		{Provider: "advance-fake", ID: "local", ContextWindow: 32768, MaxOutput: 0, Source: "user"},
	})
	t.Cleanup(func() { testCatalog.SetUserModels(nil) })
	client := &advanceFakeClient{reply: "ok"}
	a := newTestAgent(client, "capped", "system", Registry{})
	a.SetModel("capped")

	if err := a.Prompt(context.Background(), "one", nil, nil); err != nil {
		t.Fatalf("first prompt: %v", err)
	}
	a.SetModel("local")
	if err := a.Prompt(context.Background(), "two", nil, nil); err != nil {
		t.Fatalf("second prompt: %v", err)
	}
	if len(client.reqs) != 2 {
		t.Fatalf("positive control: %d requests reached the client; want 2", len(client.reqs))
	}
	if got := client.reqs[0].MaxTokens; got != 8192 {
		t.Fatalf("positive control: the capped model sent MaxTokens=%d; want 8192", got)
	}
	if got := client.reqs[1].MaxTokens; got != 0 {
		t.Fatalf("after the swap the request carried MaxTokens=%d; want 0, not the old model's 8192", got)
	}
}

// TestSetClientAndModelRefreshesMaxTokens: the cross-endpoint rebuild path
// (SetClientAndModel) must refresh the budget too, so a same-transcript swap to
// a different provider/model doesn't carry the old cap.
func TestSetClientAndModelRefreshesMaxTokens(t *testing.T) {
	testCatalog.SetUserModels([]provider.Model{
		{Provider: "anthropic", ID: "big-cap", DisplayName: "Big", ContextWindow: 200000, MaxOutput: 128000, Source: "user"},
		{Provider: "anthropic", ID: "small-cap", DisplayName: "Small", ContextWindow: 200000, MaxOutput: 64000, Source: "user"},
	})
	t.Cleanup(func() { testCatalog.SetUserModels(nil) })

	a := &Agent{model: "big-cap", maxTokens: 128000}
	a.SetCatalog(testCatalog)
	a.SetClientAndModel(&swapFakeClient{name: "anthropic"}, "", "small-cap")
	if a.maxTokens != 64000 {
		t.Fatalf("after SetClientAndModel to small-cap, MaxTokens = %d; want 64000", a.maxTokens)
	}
}
