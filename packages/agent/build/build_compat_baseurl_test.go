package build

import (
	"testing"

	"terva.sh/terva/packages/agent/config"
	"terva.sh/terva/packages/agent/modelreg"
	"terva.sh/terva/packages/auth"
	"terva.sh/terva/packages/provider"
	"terva.sh/terva/packages/testsupport"
)

// Regression: an openai-compatible model with its own baseUrl in
// models.json must be reached at THAT endpoint, not the base URL stored
// at /login. Previously the login base URL was assigned to args.BaseURL
// before the model was resolved, so the per-model override never applied
// and every model hit the login endpoint regardless of models.json.
func TestResolveModelBaseURLBeatsLoginBaseURL(t *testing.T) {
	t.Setenv("TERVA_HOME", testsupport.TempDir(t))

	// Login-captured openai-compatible endpoint (the default/fallback).
	if err := config.AuthStoreFor().SetCompatEndpoint("openai-compatible", "", auth.CompatEndpoint{BaseURL: "https://login.example/v1", Model: "login-default", ContextWindow: 32768}); err != nil {
		t.Fatal(err)
	}

	// A models.json model pinned to a DIFFERENT endpoint.
	modelreg.ResetCatalogLayers()
	defer modelreg.ResetCatalogLayers()
	modelreg.SetUserModels([]provider.Model{{
		Provider:      "openai-compatible",
		ID:            "model-on-gateway",
		DisplayName:   "Model On Gateway",
		ContextWindow: 131072,
		MaxOutput:     16384,
		BaseURL:       "https://gateway.example/v1",
		Source:        "user",
	}})

	r, err := Resolve(Args{Provider: "openai-compatible", Model: "model-on-gateway"}, false)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if r.BaseURL != "https://gateway.example/v1" {
		t.Fatalf("BaseURL = %q, want the per-model models.json baseUrl https://gateway.example/v1 (not the login default)", r.BaseURL)
	}
}

// Regression: the open-catalogue fallback must register its synthesized
// model in the active catalog. Auto-compaction, the status-bar gauge,
// and /status all read the context window via modelreg.FindModel — an
// unregistered model left them all seeing 0, so auto-compaction never
// fired and the configured compat context window was silently dropped.
func TestResolveRegistersOpenCatalogueModel(t *testing.T) {
	t.Setenv("TERVA_HOME", testsupport.TempDir(t))
	if err := config.AuthStoreFor().SetCompatEndpoint("openai-compatible", "", auth.CompatEndpoint{BaseURL: "https://login.example/v1", Model: "login-default", ContextWindow: 192000}); err != nil {
		t.Fatal(err)
	}
	modelreg.ResetCatalogLayers()
	defer modelreg.ResetCatalogLayers()

	if _, err := Resolve(Args{Provider: "openai-compatible", Model: "some-unregistered-model"}, false); err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	m, err := modelreg.FindModel("openai-compatible", "some-unregistered-model")
	if err != nil {
		t.Fatalf("synthesized model not in the active catalog: %v", err)
	}
	if m.ContextWindow != 192000 {
		t.Fatalf("ContextWindow = %d, want the configured compat default 192000", m.ContextWindow)
	}
}

// A model id the endpoint serves but that isn't pinned in models.json
// (open-catalogue) has no baseUrl of its own, so it correctly falls back
// to the login endpoint.
func TestResolveUnregisteredModelFallsBackToLoginBaseURL(t *testing.T) {
	t.Setenv("TERVA_HOME", testsupport.TempDir(t))
	if err := config.AuthStoreFor().SetCompatEndpoint("openai-compatible", "", auth.CompatEndpoint{BaseURL: "https://login.example/v1", Model: "login-default", ContextWindow: 32768}); err != nil {
		t.Fatal(err)
	}
	modelreg.ResetCatalogLayers()
	defer modelreg.ResetCatalogLayers()

	r, err := Resolve(Args{Provider: "openai-compatible", Model: "some-unregistered-model"}, false)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if r.BaseURL != "https://login.example/v1" {
		t.Fatalf("BaseURL = %q, want the login fallback https://login.example/v1", r.BaseURL)
	}
}

// An explicit --base-url flag still wins over both.
func TestResolveBaseURLFlagBeatsEverything(t *testing.T) {
	t.Setenv("TERVA_HOME", testsupport.TempDir(t))
	if err := config.AuthStoreFor().SetCompatEndpoint("openai-compatible", "", auth.CompatEndpoint{BaseURL: "https://login.example/v1", Model: "login-default", ContextWindow: 32768}); err != nil {
		t.Fatal(err)
	}
	modelreg.ResetCatalogLayers()
	defer modelreg.ResetCatalogLayers()
	modelreg.SetUserModels([]provider.Model{{
		Provider: "openai-compatible", ID: "model-on-gateway",
		ContextWindow: 131072, MaxOutput: 16384,
		BaseURL: "https://gateway.example/v1", Source: "user",
	}})

	r, err := Resolve(Args{Provider: "openai-compatible", Model: "model-on-gateway", BaseURL: "https://flag.example/v1"}, false)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if r.BaseURL != "https://flag.example/v1" {
		t.Fatalf("BaseURL = %q, want the --base-url flag https://flag.example/v1", r.BaseURL)
	}
}

// TestResolveSynthesizedModelCapFollowsWire: the row synthesized for a --model
// id no catalog knows takes its cap from the wire. It once said 8192 for every
// wire, which cut a local model's long replies at 8192 for the whole session.
// The OpenAI wire takes no cap, so the row must say 0. The Anthropic wire
// requires one, on the shared slot and on a named endpoint alike.
func TestResolveSynthesizedModelCapFollowsWire(t *testing.T) {
	t.Setenv("TERVA_HOME", testsupport.TempDir(t))
	modelreg.ResetCatalogLayers()
	t.Cleanup(modelreg.ResetCatalogLayers)
	store := config.AuthStoreFor()
	if err := store.SetCompatEndpoint(provider.OpenAICompatProvider, "", auth.CompatEndpoint{BaseURL: "https://oai.example/v1", Model: "login-default"}); err != nil {
		t.Fatal(err)
	}
	if err := store.SetCompatEndpoint(provider.AnthropicCompatProvider, "k", auth.CompatEndpoint{BaseURL: "https://anth.example", Model: "login-default"}); err != nil {
		t.Fatal(err)
	}
	ep := config.EndpointConfig{BaseURL: "https://anth-ep.example", API: config.EndpointAPIAnthropic}
	if err := config.SaveConfig(config.Config{Endpoints: map[string]config.EndpointConfig{"anth-ep": ep}}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { UnregisterEndpoint("anth-ep") })
	if err := RegisterEndpoint("anth-ep", ep); err != nil {
		t.Fatal(err)
	}

	required := provider.UnknownModelMaxOutput(provider.CapRequired, 0)
	for _, c := range []struct {
		prov string
		want int
	}{
		{provider.OpenAICompatProvider, 0},
		{provider.AnthropicCompatProvider, required},
		{"anth-ep", required},
	} {
		if _, err := Resolve(Args{Provider: c.prov, Model: "unlisted-model"}, false); err != nil {
			t.Fatalf("%s: Resolve: %v", c.prov, err)
		}
		m, err := modelreg.FindModel(c.prov, "unlisted-model")
		if err != nil {
			t.Fatalf("%s: positive control: no synthesized row: %v", c.prov, err)
		}
		if m.MaxOutput != c.want {
			t.Errorf("%s: synthesized row MaxOutput = %d; want %d", c.prov, m.MaxOutput, c.want)
		}
	}
}
