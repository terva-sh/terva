package agent

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"terva.sh/terva/packages/agent/config"
	"terva.sh/terva/packages/agent/modelreg"
	"terva.sh/terva/packages/auth"
	"terva.sh/terva/packages/provider"
	"terva.sh/terva/packages/testsupport"
)

// captureBody serves one chat-completions request, records its JSON body, and
// answers with an error so the stream ends at once. Only the request matters.
func captureBody(t *testing.T) (*httptest.Server, func() map[string]any) {
	t.Helper()
	var (
		mu   sync.Mutex
		body map[string]any
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		mu.Lock()
		defer mu.Unlock()
		body = map[string]any{}
		if err := json.Unmarshal(raw, &body); err != nil {
			t.Errorf("request body is not JSON: %v", err)
		}
		http.Error(w, `{"error":{"message":"test stops here"}}`, http.StatusBadRequest)
	}))
	t.Cleanup(srv.Close)
	return srv, func() map[string]any {
		mu.Lock()
		defer mu.Unlock()
		return body
	}
}

// TestCompatPlaceholderSendsNoCapToOpenAICompatible: a session that starts
// before discovery finishes reads the placeholder LoadCompatModel registered.
// That placeholder once said 8192, so a local model's long replies stopped at
// 8192 tokens for the whole session. The OpenAI-compatible wire takes no cap
// when terva does not know the model, so the request must carry none.
func TestCompatPlaceholderSendsNoCapToOpenAICompatible(t *testing.T) {
	t.Setenv("TERVA_HOME", testsupport.TempDir(t))
	modelreg.ResetCatalogLayers()
	t.Cleanup(modelreg.ResetCatalogLayers)
	srv, got := captureBody(t)

	store := config.AuthStoreFor()
	if err := store.SetCompatEndpoint(provider.OpenAICompatProvider, "", auth.CompatEndpoint{BaseURL: srv.URL + "/v1", Model: "local-model"}); err != nil {
		t.Fatal(err)
	}
	if err := store.SetCompatEndpoint(provider.AnthropicCompatProvider, "k", auth.CompatEndpoint{BaseURL: srv.URL, Model: "gateway-alias"}); err != nil {
		t.Fatal(err)
	}
	LoadCompatModel()

	m, err := modelreg.FindModel(provider.OpenAICompatProvider, "local-model")
	if err != nil {
		t.Fatalf("placeholder not registered: %v", err)
	}
	c := provider.WithCatalog(provider.NewOpenAICompatible("", srv.URL+"/v1"), modelreg.Registry())
	ch, err := c.Stream(context.Background(), provider.Request{
		Model:     "local-model",
		MaxTokens: m.MaxOutput, // what build.go seeds the agent with
		Messages:  []provider.Message{{Role: provider.RoleUser, Content: []provider.Content{provider.TextBlock{Text: "hi"}}}},
	})
	if err == nil {
		for range ch {
		}
	}
	body := got()
	if body == nil {
		t.Fatal("positive control: the server saw no request")
	}
	if body["model"] != "local-model" {
		t.Fatalf("positive control: request was for %v, not local-model", body["model"])
	}
	for _, k := range []string{"max_tokens", "max_completion_tokens"} {
		if v, ok := body[k]; ok {
			t.Errorf("OpenAI-compatible placeholder sent %s=%v; want no cap so the server decides", k, v)
		}
	}

	// The Anthropic slot's placeholder must still carry a cap, since that wire
	// refuses a request without one.
	am, err := modelreg.FindModel(provider.AnthropicCompatProvider, "gateway-alias")
	if err != nil {
		t.Fatalf("anthropic placeholder not registered: %v", err)
	}
	if am.MaxOutput <= 0 {
		t.Errorf("Anthropic-compatible placeholder MaxOutput = %d; want a positive cap", am.MaxOutput)
	}
}

// TestLoginPlaceholderCapFollowsWire: a fresh login registers the same
// placeholder LoadCompatModel does, and it once said 8192 too. The server here
// refuses discovery, so the placeholder is the row that stays.
func TestLoginPlaceholderCapFollowsWire(t *testing.T) {
	t.Setenv("TERVA_HOME", testsupport.TempDir(t))
	modelreg.ResetCatalogLayers()
	t.Cleanup(modelreg.ResetCatalogLayers)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "no discovery here", http.StatusInternalServerError)
	}))
	t.Cleanup(srv.Close)

	store := config.AuthStoreFor()
	for _, c := range []struct {
		slot, model, base string
		want              int
	}{
		{provider.OpenAICompatProvider, "local-model", srv.URL + "/v1", 0},
		{provider.AnthropicCompatProvider, "gateway-alias", srv.URL, provider.UnknownModelMaxOutput(provider.CapRequired, 0)},
	} {
		if err := store.SetCompatEndpoint(c.slot, "k", auth.CompatEndpoint{BaseURL: c.base, Model: c.model}); err != nil {
			t.Fatal(err)
		}
		ApplyLoginSuccess(store, c.slot, nil)
		m, err := modelreg.FindModel(c.slot, c.model)
		if err != nil {
			t.Fatalf("%s: positive control: login registered no placeholder: %v", c.slot, err)
		}
		if m.MaxOutput != c.want {
			t.Errorf("%s: login placeholder MaxOutput = %d; want %d", c.slot, m.MaxOutput, c.want)
		}
	}
}
