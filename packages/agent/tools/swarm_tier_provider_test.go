package tools

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"terva.sh/terva/packages/agent/modelreg"
	"terva.sh/terva/packages/agent/swarm"
	"terva.sh/terva/packages/testsupport"
)

// kimiOverDeepSeek is the ticket's example: a Kimi ladder whose weak rung runs
// on DeepSeek, and a medium rung on a provider with no credential.
var kimiOverDeepSeek = SwarmTierMap{"kimi": {
	"weak":   {Provider: "deepseek", Model: "deepseek-v4-flash"},
	"medium": {Provider: "nocred", Model: "nocred-model"},
}}

// The route of a spawn on a rung of another provider is that provider and that
// model. A caller that took the model and kept the host provider would send a
// DeepSeek model id to Kimi.
func TestASpawnRouteOnARungOfAnotherProviderTakesItsProvider(t *testing.T) {
	route, msg := resolveSpawnRoute(swarmSpawnArgs{Tier: "weak"}, "kimi", "k3", kimiOverDeepSeek, "")
	if msg != "" {
		t.Fatal(msg)
	}
	if route.Provider != "deepseek" || route.Model != "deepseek-v4-flash" {
		t.Errorf("route = %s/%s, want deepseek/deepseek-v4-flash", route.Provider, route.Model)
	}
	p, m, _ := ResolveTierRoute("kimi", "k3", "weak", kimiOverDeepSeek)
	if p != "deepseek" || m != "deepseek-v4-flash" {
		t.Errorf("ResolveTierRoute = %s/%s, want deepseek/deepseek-v4-flash", p, m)
	}
}

// A rung that names no provider, or names the provider of its own ladder,
// resolves on the host provider as on trunk.
func TestARungWithNoOtherProviderStaysOnTheHost(t *testing.T) {
	for _, rung := range []TierPick{{Model: "k3-mini"}, {Provider: "kimi", Model: "k3-mini"}, {Provider: "KIMI", Model: "k3-mini"}} {
		tiers := SwarmTierMap{"kimi": {"weak": rung}}
		route, msg := resolveSpawnRoute(swarmSpawnArgs{Tier: "weak"}, "kimi", "k3", tiers, "")
		if msg != "" {
			t.Fatal(msg)
		}
		if route.Provider != "kimi" || route.Model != "k3-mini" || route.Tier.Provider != "" {
			t.Errorf("rung %+v: route = %s/%s (pick provider %q), want kimi/k3-mini on the host", rung, route.Provider, route.Model, route.Tier.Provider)
		}
	}
}

// providerTierTool returns a spawn tool on a Kimi host with the ladder above.
// The route check refuses the provider with no credential.
func providerTierTool(t *testing.T, check func(string, string) error) (*SwarmSpawnTool, *swarm.Swarm) {
	t.Helper()
	root := testsupport.TempDir(t)
	sw := swarm.New(swarm.Config{
		Root:     root,
		RepoRoot: root,
		NewRunner: func(a *swarm.Agent) swarm.Runner {
			return swarm.RunnerFunc(func(ctx context.Context, sink swarm.Sink) error { return nil })
		},
	})
	t.Cleanup(sw.StopAll)
	return &SwarmSpawnTool{
		Swarm:        sw,
		Enabled:      func() bool { return true },
		HostProvider: "kimi",
		HostModel:    "k3",
		Tiers:        kimiOverDeepSeek,
		CheckRoute:   check,
	}, sw
}

func checkNoCred(provider, _ string) error {
	if provider == "nocred" {
		return errors.New(`no credential for provider "nocred"`)
	}
	return nil
}

// A Kimi host that spawns with tier weak starts a sub-agent on DeepSeek, and
// the result names both the provider and the model.
func TestASpawnOnARungOfAnotherProviderStartsThere(t *testing.T) {
	tool, sw := providerTierTool(t, checkNoCred)
	res, err := tool.Execute(context.Background(), json.RawMessage(`{"task":"read the parser","tier":"weak"}`), nil)
	if err != nil || res.IsError {
		t.Fatalf("Execute: err=%v result=%s", err, resultText(res))
	}
	agents := sw.List()
	if len(agents) != 1 || agents[0].Provider != "deepseek" || agents[0].Model != "deepseek-v4-flash" {
		t.Fatalf("sub-agents = %+v, want one on deepseek/deepseek-v4-flash", agents)
	}
	text := resultText(res)
	for _, want := range []string{"deepseek deepseek-v4-flash", "provider: deepseek"} {
		if !strings.Contains(text, want) {
			t.Errorf("the result should hold %q:\n%s", want, text)
		}
	}
}

// A rung whose provider cannot run refuses the spawn with an error that names
// the setting and the rung. No sub-agent starts, and nothing falls back to the
// host model. A host with no route check refuses every such rung.
func TestARungThatCannotRunRefusesTheSpawn(t *testing.T) {
	for _, c := range []struct {
		name  string
		check func(string, string) error
		args  string
		want  []string
	}{
		{"no credential", checkNoCred, `{"task":"x","tier":"medium"}`, []string{"swarm_tiers.kimi.medium", "nocred", "no credential"}},
		{"no check in this host", nil, `{"task":"x","tier":"weak"}`, []string{"swarm_tiers.kimi.weak", "deepseek"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			tool, sw := providerTierTool(t, c.check)
			res, err := tool.Execute(context.Background(), json.RawMessage(c.args), nil)
			if err != nil {
				t.Fatal(err)
			}
			if !res.IsError {
				t.Fatalf("the spawn did not refuse:\n%s", resultText(res))
			}
			for _, want := range c.want {
				if !strings.Contains(resultText(res), want) {
					t.Errorf("the refusal should name %q:\n%s", want, resultText(res))
				}
			}
			if n := len(sw.List()); n != 0 {
				t.Errorf("%d sub-agents started, want none", n)
			}
		})
	}
}

// outputPrice reads a model's output price from the catalog, and stops the
// test when the catalog cannot answer, so a cap test never passes on a catalog
// it did not expect.
func outputPrice(t *testing.T, provider, model string) float64 {
	t.Helper()
	m, err := modelreg.FindModel(provider, model)
	if err != nil || m.PriceOutput <= 0 {
		t.Fatalf("the catalog has no output price for %s/%s (%v)", provider, model, err)
	}
	return m.PriceOutput
}

// The host cap compares output prices across providers. A host that costs less
// than a rung on another provider cannot reach that rung through medium or
// strong, and a rung on another provider that costs less than the host still
// counts when the cap ranks the host.
func TestTheHostCapPricesARungOnItsOwnProvider(t *testing.T) {
	host := outputPrice(t, "anthropic", "claude-sonnet-4-5")
	weak := outputPrice(t, "anthropic", "claude-haiku-4-5")
	dear := outputPrice(t, "azure-openai-responses", "gpt-5-pro")
	cheap := outputPrice(t, "azure-openai-responses", "gpt-5-nano")
	if !(weak <= host && dear > host && cheap <= host) {
		t.Fatalf("prices no longer fit the test: host %v, weak %v, dear %v, cheap %v", host, weak, dear, cheap)
	}

	t.Run("a dearer rung on another provider is out of reach", func(t *testing.T) {
		tiers := SwarmTierMap{"anthropic": {
			"weak":   {Model: "claude-haiku-4-5"},
			"medium": {Provider: "azure-openai-responses", Model: "gpt-5-pro"},
			"strong": {Provider: "azure-openai-responses", Model: "gpt-5-pro"},
		}}
		for _, tier := range []string{"medium", "strong"} {
			if p := ResolveSwarmTier("anthropic", "claude-sonnet-4-5", tier, tiers); p.Model != "claude-haiku-4-5" || p.Provider != "" {
				t.Errorf("%s under a sonnet host = %+v, want the weak haiku rung", tier, p)
			}
		}
	})
	t.Run("a cheaper rung on another provider ranks the host", func(t *testing.T) {
		tiers := SwarmTierMap{"anthropic": {
			"weak":   {Model: "claude-haiku-4-5"},
			"medium": {Provider: "azure-openai-responses", Model: "gpt-5-nano"},
			"strong": {Provider: "azure-openai-responses", Model: "gpt-5-pro"},
		}}
		if p := ResolveSwarmTier("anthropic", "claude-sonnet-4-5", "strong", tiers); p.Model != "gpt-5-nano" || p.Provider != "azure-openai-responses" {
			t.Errorf("strong under a sonnet host = %+v, want the azure gpt-5-nano medium rung", p)
		}
	})
}

// An override match compares the provider and the model together. A host
// whose model id equals a rung's model on another provider is not that rung.
func TestAnOverrideMatchComparesTheProvider(t *testing.T) {
	tiers := SwarmTierMap{"kimi": {
		"weak":   {Provider: "deepseek", Model: "k3"},
		"strong": {Model: "k3"},
	}}
	if rank, ok := swarmTierRankOf("kimi", "k3", tiers); !ok || swarmRankName[rank] != "strong" {
		t.Errorf("rank of the kimi k3 host = %v (%v), want strong: the deepseek rung of the same id is not the host", rank, ok)
	}
}

// A pick on another provider names it in its label.
func TestALabelNamesTheOtherProvider(t *testing.T) {
	if got := (TierPick{Provider: "deepseek", Model: "deepseek-v4-flash", Reasoning: "minimum"}).Label(); got != "deepseek deepseek-v4-flash (thinking: minimum)" {
		t.Errorf("label = %q", got)
	}
	if got := (TierPick{Model: "k3"}).Label(); got != "k3" {
		t.Errorf("label = %q", got)
	}
}

// TierProviders names each provider that a rung of any ladder sends work to,
// once, and nothing for ladders that stay on their own providers.
func TestTierProvidersNamesTheOtherProvidersOfTheHostLadder(t *testing.T) {
	tiers := SwarmTierMap{
		"kimi": {
			"weak":   {Provider: "deepseek", Model: "deepseek-v4-flash"},
			"cheap":  {Provider: "deepseek", Model: "deepseek-v4-flash", Reasoning: "minimum"},
			"medum":  {Provider: "typo", Model: "x"},
			"strong": {Provider: "openai", Model: "gpt-5"},
		},
		"anthropic": {"weak": {Provider: "openai", Model: "gpt-5-nano"}},
	}
	if got := TierProviders("kimi", tiers); strings.Join(got, ",") != "deepseek,openai" {
		t.Errorf("kimi = %v, want [deepseek openai]", got)
	}
	// Raati can seat a panel from another provider's ladder, so a rung of
	// that ladder counts too. The host itself is never another provider, and
	// a key that names no tier, such as medum, is not a rung.
	if got := TierProviders("deepseek", tiers); strings.Join(got, ",") != "openai" {
		t.Errorf("deepseek, with no ladder of its own = %v, want [openai]", got)
	}
	if got := TierProviders("kimi", SwarmTierMap{"kimi": {"weak": {Model: "k3-mini"}}}); got != nil {
		t.Errorf("a ladder on the host alone = %v, want nil", got)
	}
}

// A rung that names another provider and no model, where that provider has no
// built-in model for the rung, keeps its provider. The spawn then refuses and
// names the setting. Nothing falls back to the host model.
func TestARungOnAProviderWithNoBuiltInModelRefuses(t *testing.T) {
	tiers := SwarmTierMap{"kimi": {"weak": {Provider: "nofamily"}}}
	if p := ResolveSwarmTier("kimi", "k3", "weak", tiers); p.Provider != "nofamily" || p.Model != "" {
		t.Fatalf("pick = %+v, want provider nofamily with no model", p)
	}
	if p, m, _ := ResolveTierRoute("kimi", "k3", "weak", tiers); p != "nofamily" || m != "" {
		t.Errorf("ResolveTierRoute = %s/%q, want nofamily and no model", p, m)
	}
	tool, sw := providerTierTool(t, func(string, string) error { return nil })
	tool.Tiers = tiers
	res, err := tool.Execute(context.Background(), json.RawMessage(`{"task":"x","tier":"weak"}`), nil)
	if err != nil {
		t.Fatal(err)
	}
	if !res.IsError || !strings.Contains(resultText(res), "swarm_tiers.kimi.weak") || !strings.Contains(resultText(res), "no model") {
		t.Fatalf("the spawn did not refuse with the setting:\n%s", resultText(res))
	}
	if n := len(sw.List()); n != 0 {
		t.Errorf("%d sub-agents started, want none", n)
	}
}
