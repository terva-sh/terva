package provider

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

// The prefix-check opt-out (TKT-01MADDSHCQ330YNTBZK7MXW6HT). On models that
// reject a replayed thinking block whose prefix changed, terva sends
// block_binding drop_block and its beta. These tests read the wire, because
// the body field without the header is a 400 on every turn. A test that only
// inspected the struct would pass with the header wiring deleted.

func TestOpus56AndSonnet56CatalogRows(t *testing.T) {
	want := map[string][4]float64{
		"claude-opus-5-6":   {4, 20, 0.2, 5},
		"claude-sonnet-5-6": {2, 10, 0.1, 2.5},
	}
	for id, p := range want {
		var got Model
		found := false
		for _, m := range catalog {
			if m.Provider == "anthropic" && m.ID == id {
				got, found = m, true
				break
			}
		}
		if !found {
			t.Errorf("no anthropic/%s row in the catalog", id)
			continue
		}
		// A speculative row is skipped by swarm tier resolution, and Opus 5.6
		// is the anthropic default and the medium/strong rung.
		if got.Speculative {
			t.Errorf("%s is Speculative, but it is live on the public API", id)
		}
		// Thinking cannot be turned off or budgeted. Without the flag
		// buildRequest sends a budget and a temperature, and the first
		// request is a 400.
		if !got.AdaptiveThinking {
			t.Errorf("%s must set AdaptiveThinking", id)
		}
		if got.PriceInput != p[0] || got.PriceOutput != p[1] ||
			got.PriceCacheRead != p[2] || got.PriceCacheWrite != p[3] {
			t.Errorf("%s pricing = %v/%v/%v/%v, want %v/%v/%v/%v (in/out/read/write)",
				id, got.PriceInput, got.PriceOutput, got.PriceCacheRead, got.PriceCacheWrite,
				p[0], p[1], p[2], p[3])
		}
		if got.ContextWindow != 1000000 || got.MaxOutput != 128000 {
			t.Errorf("%s limits = %d ctx / %d out, want 1000000 / 128000",
				id, got.ContextWindow, got.MaxOutput)
		}
	}
}

func TestStrictPrefixCheckModelsSendDropBlock(t *testing.T) {
	for _, model := range []string{"claude-opus-5-6", "claude-sonnet-5-6", "claude-fable-5-2"} {
		t.Run(model, func(t *testing.T) {
			// No reasoning set: the thinking field must appear anyway, because
			// block_binding lives inside it.
			h, body := anthCompatCapture(t, "k", AnthropicCompatOptions{}, Request{Model: model})
			th, _ := body["thinking"].(map[string]any)
			if th == nil {
				t.Fatalf("no thinking object on the wire: %v", body)
			}
			if th["type"] != "adaptive" {
				t.Errorf("thinking.type = %v, want adaptive", th["type"])
			}
			bb, _ := th["block_binding"].(map[string]any)
			if bb["prefix_mismatch_behavior"] != "drop_block" {
				t.Errorf("thinking.block_binding = %v, want prefix_mismatch_behavior drop_block", th["block_binding"])
			}
			if _, ok := body["temperature"]; ok {
				t.Errorf("temperature on the wire for an adaptive model: %v", body["temperature"])
			}
			if got := h.Get("anthropic-beta"); got != anthropicThinkingBindingBeta {
				t.Errorf("anthropic-beta = %q, want %q", got, anthropicThinkingBindingBeta)
			}
		})
	}
}

// An effort the operator set must survive beside the binding.
func TestStrictPrefixCheckKeepsEffort(t *testing.T) {
	_, body := anthCompatCapture(t, "k", AnthropicCompatOptions{},
		Request{Model: "claude-opus-5-6", Reasoning: "high", ReasoningSet: true})
	oc, _ := body["output_config"].(map[string]any)
	if oc["effort"] != "high" {
		t.Errorf("output_config = %v, want effort high", body["output_config"])
	}
	th, _ := body["thinking"].(map[string]any)
	if _, ok := th["block_binding"]; !ok {
		t.Errorf("thinking = %v, want block_binding beside the effort", th)
	}
}

// The operator's beta flags are kept, and the binding beta is added to them.
// A Set in place of the merge would drop one or the other.
func TestStrictPrefixCheckMergesOperatorBeta(t *testing.T) {
	h, _ := anthCompatCapture(t, "k", AnthropicCompatOptions{Beta: "context-1m-2025-08-07"},
		Request{Model: "claude-sonnet-5-6"})
	want := "context-1m-2025-08-07," + anthropicThinkingBindingBeta
	if got := h.Get("anthropic-beta"); got != want {
		t.Errorf("anthropic-beta = %q, want %q", got, want)
	}
}

// The 5.5 models only might 400, and an older model is not promised to accept
// the field. Their requests must stay exactly as they were.
func TestNonStrictModelsSendNoBinding(t *testing.T) {
	for _, model := range []string{"claude-opus-5-5", "claude-sonnet-5-5", "claude-opus-4-8", "claude-sonnet-4.5"} {
		t.Run(model, func(t *testing.T) {
			h, body := anthCompatCapture(t, "k", AnthropicCompatOptions{}, Request{Model: model})
			if th, ok := body["thinking"].(map[string]any); ok {
				if _, has := th["block_binding"]; has {
					t.Errorf("thinking = %v, want no block_binding", th)
				}
			}
			if got := h.Get("anthropic-beta"); got != "" {
				t.Errorf("anthropic-beta = %q, want it unset", got)
			}
		})
	}
}

// The OAuth request must match the official CLI, so it carries no extra beta
// and no binding. It replays no thinking to a strict model instead, and still
// replays it to every other model.
func TestStrictPrefixCheckOAuthDropsReplayInstead(t *testing.T) {
	c := NewAnthropicOAuthSource(StaticCredential("t"), "").(*anthropicClient)
	c.catalogRef = catalogRef{testReg}
	history := []Message{
		{Role: RoleUser, Content: []Content{TextBlock{Text: "hi"}}},
		{Role: RoleAssistant, Content: []Content{
			ReasoningBlock{Summary: "the config is read twice", Encrypted: "SIG", Shape: ReasoningShapeAnthropicThinking},
			TextBlock{Text: "hello"},
		}},
		{Role: RoleUser, Content: []Content{TextBlock{Text: "again"}}},
	}
	thinkingSent := func(wire *anthRequest) bool {
		b, err := json.Marshal(wire.Messages)
		if err != nil {
			t.Fatal(err)
		}
		return strings.Contains(string(b), `"type":"thinking"`)
	}

	wire, err := c.buildRequest(Request{Model: "claude-opus-5-6", Messages: history})
	if err != nil {
		t.Fatalf("buildRequest: %v", err)
	}
	if wire.Thinking != nil && wire.Thinking.BlockBinding != nil {
		t.Errorf("OAuth request carries block_binding %+v", wire.Thinking.BlockBinding)
	}
	if len(wire.betas) != 0 {
		t.Errorf("OAuth request asks for betas %v, want none", wire.betas)
	}
	if thinkingSent(wire) {
		t.Error("OAuth request to claude-opus-5-6 replays a thinking block; a changed prefix would 400 every later turn")
	}

	// Positive control: the same history to a non-strict model keeps its block,
	// so the check above is not passing because replay never worked.
	wire, err = c.buildRequest(Request{Model: "claude-opus-5-5", Messages: history})
	if err != nil {
		t.Fatalf("buildRequest: %v", err)
	}
	if !thinkingSent(wire) {
		t.Error("OAuth request to claude-opus-5-5 dropped its thinking block; only strict models should")
	}
}

// The drop must hold in an active tool loop too: the assistant turn that
// called the tool loses its thinking and keeps its tool_use, and the
// tool_result still answers it. Anthropic's prefix-check docs allow leaving
// out every thinking block, and a live probe on 2026-12-21 sent exactly this
// shape to claude-fable-5-2, a strict model, and got a 200 back.
func TestStrictPrefixCheckOAuthDropKeepsTheToolLoop(t *testing.T) {
	c := NewAnthropicOAuthSource(StaticCredential("t"), "").(*anthropicClient)
	c.catalogRef = catalogRef{testReg}
	wire, err := c.buildRequest(Request{Model: "claude-sonnet-5-6", Messages: []Message{
		{Role: RoleUser, Content: []Content{TextBlock{Text: "price of A-1137?"}}},
		{Role: RoleAssistant, Content: []Content{
			ReasoningBlock{Summary: "look it up first", Encrypted: "SIG", Shape: ReasoningShapeAnthropicThinking},
			ToolCallBlock{ID: "toolu_1", Name: "lookup_price", Arguments: json.RawMessage(`{"sku":"A-1137"}`)},
		}},
		{Role: RoleTool, Content: []Content{ToolResultBlock{CallID: "toolu_1", Content: []Content{TextBlock{Text: "41.60"}}}}},
	}})
	if err != nil {
		t.Fatalf("buildRequest: %v", err)
	}
	b, err := json.Marshal(wire.Messages)
	if err != nil {
		t.Fatal(err)
	}
	got := string(b)
	if strings.Contains(got, `"type":"thinking"`) {
		t.Errorf("tool-loop turn still replays thinking: %s", got)
	}
	if !strings.Contains(got, `"type":"tool_use"`) || !strings.Contains(got, `"tool_use_id":"toolu_1"`) {
		t.Errorf("the tool_use or its tool_result was lost with the thinking: %s", got)
	}
}

// A built-in third party that reuses the Anthropic wire does not stand in for
// Anthropic's API, so it gets neither the field nor the beta.
func TestStrictPrefixCheckSkipsBuiltinThirdParty(t *testing.T) {
	c := newAnthropicCompat("vercel-ai-gateway", "k", "https://example.invalid").(*anthropicClient)
	c.catalogRef = catalogRef{testReg}
	wire, err := c.buildRequest(Request{
		Model:    "claude-opus-5-6",
		Messages: []Message{{Role: RoleUser, Content: []Content{TextBlock{Text: "hi"}}}},
	})
	if err != nil {
		t.Fatalf("buildRequest: %v", err)
	}
	if wire.Thinking != nil && wire.Thinking.BlockBinding != nil {
		t.Errorf("built-in third party carries block_binding %+v", wire.Thinking.BlockBinding)
	}
	if len(wire.betas) != 0 {
		t.Errorf("built-in third party asks for betas %v, want none", wire.betas)
	}
}

func TestStrictPrefixCheckMatchesAtAVersionBoundary(t *testing.T) {
	for id, want := range map[string]bool{
		"claude-opus-5-6":                  true,
		"claude-opus-5-6-low":              true,
		"global.anthropic.claude-opus-5-6": true,
		"anthropic/claude-sonnet-5.6":      true,
		"claude-mythos-5-1":                true,
		"claude-mythos-5-10":               false,
		"claude-opus-5-60":                 false,
		"anthropic/claude-sonnet-5.6.1":    false,
		"claude-opus-5-5":                  false,
		"claude-fable-5-1":                 false,
	} {
		if got := strictPrefixCheck(id); got != want {
			t.Errorf("strictPrefixCheck(%q) = %v, want %v", id, got, want)
		}
	}
}

func TestMergeAnthropicBeta(t *testing.T) {
	cases := []struct {
		have string
		add  []string
		want string
	}{
		{"", []string{"b"}, "b"},
		{"a", []string{"b"}, "a,b"},
		{"a, b", []string{"b"}, "a,b"},
		{"a", nil, "a"},
	}
	for _, tc := range cases {
		h := http.Header{}
		if tc.have != "" {
			h.Set("anthropic-beta", tc.have)
		}
		mergeAnthropicBeta(h, tc.add)
		if got := h.Get("anthropic-beta"); got != tc.want {
			t.Errorf("merge(%q, %v) = %q, want %q", tc.have, tc.add, got, tc.want)
		}
	}
}
