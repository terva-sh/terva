package provider

import "testing"

func TestUnknownModelMaxOutput(t *testing.T) {
	cases := []struct {
		wire       CapWire
		configured int
		want       int
	}{
		{CapOptional, 0, 0},
		{CapRequired, 0, requiredWireMaxOutput},
		// No setting exists before step 4, so configured changes nothing yet.
		{CapOptional, 32768, 0},
		{CapRequired, 65536, requiredWireMaxOutput},
		// Bedrock holds 4096 until a refused cap is retried (plan step 3).
		{CapBedrock, 0, bedrockUnknownMaxOutput},
	}
	for _, c := range cases {
		if got := UnknownModelMaxOutput(c.wire, c.configured); got != c.want {
			t.Errorf("UnknownModelMaxOutput(%v, %d) = %d; want %d", c.wire, c.configured, got, c.want)
		}
	}
	if CompatSlotCapWire(AnthropicCompatProvider) != CapRequired || CompatSlotCapWire(OpenAICompatProvider) != CapOptional {
		t.Error("CompatSlotCapWire maps the slots to the wrong wires")
	}
}

// findAnthropicClient walks wrapper layers down to the concrete client.
func findAnthropicClient(t *testing.T, c Client) *anthropicClient {
	t.Helper()
	for cur := c; cur != nil; {
		if a, ok := cur.(*anthropicClient); ok {
			return a
		}
		u, ok := cur.(unwrapper)
		if !ok {
			break
		}
		cur = u.Unwrap()
	}
	t.Fatalf("%T wraps no anthropicClient", c)
	return nil
}

// TestAnthropicWireNeverSendsZeroCap: the Messages API refuses a request with
// max_tokens 0. A model the catalog lists with no cap reaches the builder with
// a budget of 0, now that a swap no longer carries the previous model's budget,
// so every client on this wire must supply one itself.
func TestAnthropicWireNeverSendsZeroCap(t *testing.T) {
	clients := map[string]Client{
		"anthropic":            NewAnthropic("k", ""),
		"anthropic-oauth":      NewAnthropicOAuthSource(StaticCredential("k"), ""),
		"anthropic-compatible": NewAnthropicCompatible("k", "http://127.0.0.1:1", AnthropicCompatOptions{}),
		"named-endpoint":       NewAnthropicCompatOpts("anth-ep", "k", "http://127.0.0.1:1", AnthropicCompatOptions{}),
		"minimax":              NewMinimaxAnthropic("k", ""),
		"minimax-cn":           NewMinimaxCNAnthropic("k", ""),
		"fireworks":            NewFireworksAnthropic("k", ""),
		"vercel-ai-gateway":    NewVercelGatewayAnthropic("k", ""),
		"kimi":                 NewKimiCodingWithHeaders("k", "", nil),
		"kimi-source":          NewKimiCodingSourceWithHeaders(StaticCredential("k"), "", nil),
	}
	for label, c := range clients {
		t.Run(label, func(t *testing.T) {
			a := findAnthropicClient(t, c)
			reg := NewRegistry()
			reg.SetUserModels([]Model{{Provider: a.Name(), ID: "no-cap-model", ContextWindow: 200000, MaxOutput: 0, Source: "user"}})
			WithCatalog(c, reg)
			out, err := a.buildRequest(Request{
				Model:     "no-cap-model",
				MaxTokens: 0,
				Messages:  []Message{{Role: RoleUser, Content: []Content{TextBlock{Text: "hi"}}}},
			})
			if err != nil {
				t.Fatalf("buildRequest: %v", err)
			}
			if out.MaxTokens != requiredWireMaxOutput {
				t.Fatalf("max_tokens = %d; want the required-wire fallback %d", out.MaxTokens, requiredWireMaxOutput)
			}
		})
	}
}

// TestBedrockCapFallback: Converse takes the catalog's cap when the turn has
// none, and Bedrock's own fallback for a model the catalog does not know.
// It used to send a flat 4096 in both cases.
func TestBedrockCapFallback(t *testing.T) {
	reg := NewRegistry()
	reg.SetUserModels([]Model{{Provider: "amazon-bedrock", ID: "listed-model", ContextWindow: 200000, MaxOutput: 6000, Source: "user"}})
	c := &bedrockClient{region: "us-east-1"}
	c.setCatalog(reg)
	msgs := []Message{{Role: RoleUser, Content: []Content{TextBlock{Text: "hi"}}}}

	out, err := c.buildRequest(Request{Model: "listed-model", Messages: msgs})
	if err != nil {
		t.Fatal(err)
	}
	if out.InferenceConfig.MaxTokens != 6000 {
		t.Errorf("listed model: maxTokens = %d; want the catalog's 6000", out.InferenceConfig.MaxTokens)
	}

	out, err = c.buildRequest(Request{Model: "unlisted-model", Messages: msgs})
	if err != nil {
		t.Fatal(err)
	}
	if out.InferenceConfig.MaxTokens != bedrockUnknownMaxOutput {
		t.Errorf("unlisted model: maxTokens = %d; want Bedrock's fallback %d, not more: a discovered non-Claude model refuses a higher cap", out.InferenceConfig.MaxTokens, bedrockUnknownMaxOutput)
	}

	out, err = c.buildRequest(Request{Model: "listed-model", MaxTokens: 2000, Messages: msgs})
	if err != nil {
		t.Fatal(err)
	}
	if out.InferenceConfig.MaxTokens != 2000 {
		t.Errorf("positive control: an explicit budget became %d; want 2000", out.InferenceConfig.MaxTokens)
	}
}
