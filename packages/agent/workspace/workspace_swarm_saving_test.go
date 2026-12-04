package workspace

import (
	"context"
	"errors"
	"strings"
	"testing"

	"terva.sh/terva/packages/agent/swarm"
	"terva.sh/terva/packages/agent/tools"
	"terva.sh/terva/packages/core"
	"terva.sh/terva/packages/provider"
	"terva.sh/terva/packages/session"
	"terva.sh/terva/packages/testsupport"
)

// opusPrices is a host price sheet with binary-fraction rates, so the sums
// below are exact.
func opusPrices(string, string) (provider.Model, error) {
	return provider.Model{ID: "claude-opus-5-5", PriceInput: 4, PriceOutput: 16, PriceCacheRead: 0.5, PriceCacheWrite: 4}, nil
}

func subPart(prov, model string, in, out, cacheRead int, cost float64) core.Spend {
	return core.Spend{Role: core.SpendSubAgent, Route: core.SpendRoute{Provider: prov, Model: model},
		Usage: provider.Usage{InputTokens: in, OutputTokens: out, CacheReadTokens: cacheRead, CostUSD: cost}}
}

func savingFor() recapSaving {
	return recapSaving{hostProvider: "anthropic", hostModel: "claude-opus-5-5", find: opusPrices, hostSpent: 2, delegated: 0.25}
}

// The saving prices each sub-agent route at the host's rates, with the cache
// split kept, and the split line follows.
func TestTheRecapReportsTheSavingAndTheSplit(t *testing.T) {
	// 1M input at 4 + 1M output at 16 + 2M cache reads at 0.5 = 21.
	parts := []core.Spend{subPart("anthropic", "claude-haiku-5-5", 1_000_000, 1_000_000, 2_000_000, 0.25)}
	got := delegationSavingLines(parts, savingFor())
	for _, want := range []string{
		"On your own model, the work of this batch would cost about $21.0000. The sub-agents spent $0.2500.",
		"This session so far: your own turns spent $2.0000, and sub-agents spent $0.2500.",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("lines lack %q:\n%s", want, got)
		}
	}
}

// A batch with a part on the host route counts that part at its own cost on
// both sides, so the line states the whole batch.
func TestAMixedBatchCountsTheHostRoutePart(t *testing.T) {
	parts := []core.Spend{
		subPart("anthropic", "claude-opus-5-5", 1000, 100, 0, 1),
		// 1M input at 4 = 4 on the host.
		subPart("anthropic", "claude-haiku-5-5", 1_000_000, 0, 0, 0.25),
	}
	got := delegationSavingLines(parts, savingFor())
	if want := "would cost about $5.0000. The sub-agents spent $1.2500."; !strings.Contains(got, want) {
		t.Errorf("lines lack %q:\n%s", want, got)
	}
}

// What drops the saving line, and keeps the split: a sub-agent route with no
// price, a host with no price or no catalog entry, and a batch that ran on
// the host route alone.
func TestTheSavingLineIsLeftOutWhenItWouldBeAGuess(t *testing.T) {
	cheap := subPart("anthropic", "claude-haiku-5-5", 1000, 100, 0, 0.01)
	for _, c := range []struct {
		name  string
		parts []core.Spend
		find  func(string, string) (provider.Model, error)
	}{
		{"a route with no price", []core.Spend{cheap, subPart("local", "llama", 1000, 100, 0, 0)}, opusPrices},
		{"a host with no price", []core.Spend{cheap}, func(string, string) (provider.Model, error) { return provider.Model{}, nil }},
		{"a host the catalog lacks", []core.Spend{cheap}, func(string, string) (provider.Model, error) { return provider.Model{}, errors.New("unknown") }},
		{"the host route alone", []core.Spend{subPart("anthropic", "claude-opus-5-5", 1000, 100, 0, 0.5)}, opusPrices},
	} {
		t.Run(c.name, func(t *testing.T) {
			rs := savingFor()
			rs.find = c.find
			got := delegationSavingLines(c.parts, rs)
			if strings.Contains(got, "On your own model") {
				t.Errorf("a saving line appeared:\n%s", got)
			}
			if !strings.Contains(got, "This session so far") {
				t.Errorf("the split line is missing:\n%s", got)
			}
		})
	}
}

// The base-rate price ignores a long-context sheet. A sub-agent's usage sums
// many requests, and its total prompt would select the long sheet.
func TestTheSavingUsesTheBaseRates(t *testing.T) {
	m := provider.Model{PriceInput: 1, PriceOutput: 2, LongContextTiers: []provider.PriceTier{{Above: 100, Input: 100, Output: 200}}}
	if got := baseRateCost(m, provider.Usage{InputTokens: 1_000_000, OutputTokens: 1_000_000}); got != 3 {
		t.Errorf("baseRateCost = %v, want 3 at the base rates", got)
	}
}

// Through the recap: under a cost posture the recap ends with the split line
// before the instruction, and under the parallel default it has neither line.
func TestTheRecapCarriesTheLinesUnderACostPostureOnly(t *testing.T) {
	for _, c := range []struct {
		posture string
		want    bool
	}{{"orchestrator", true}, {"delegate", true}, {"", false}} {
		t.Run("posture "+c.posture, func(t *testing.T) {
			tmp := testsupport.TempDir(t)
			sess, err := session.NewSession(tmp, tmp, "p", "fake-model", "test")
			if err != nil {
				t.Fatalf("session: %v", err)
			}
			t.Cleanup(func() { sess.Close() })
			release := make(chan struct{})
			f := swarm.New(swarm.Config{
				Root:     testsupport.TempDir(t),
				RepoRoot: tmp,
				NewRunner: func(a *swarm.Agent) swarm.Runner {
					return swarm.RunnerFunc(func(_ context.Context, sink swarm.Sink) error {
						<-release
						swarm.IngestEvent(swarm.NewEvent("usage", map[string]any{
							"usage":      map[string]any{"input": float64(1000), "output": float64(10), "cost_usd": 0.25},
							"cumulative": map[string]any{"input": float64(1000), "output": float64(10), "cost_usd": 0.25},
						}), nil, sink, a)
						sink.Result("the answer")
						return nil
					})
				},
			})
			defer f.StopAll()
			cl := &gatedTurnClient{started: make(chan struct{}, 1), release: make(chan struct{})}
			s := recordSession(t, sess, cl, "first", f)
			defer close(cl.release)
			s.agent.SetTools(core.Registry{statusToolName: &tools.StatusTool{Provider: "p", SwarmPosture: c.posture}})

			if err := s.prompt("start the work", nil, core.UserMessageExtras{}); err != nil {
				t.Fatalf("prompt: %v", err)
			}
			<-cl.started
			a, err := f.SpawnReq(context.Background(), swarm.SpawnRequest{Task: "read the parser", Provider: "anthropic", Model: "claude-haiku-5-5"})
			if err != nil {
				t.Fatalf("spawn: %v", err)
			}
			s.trackSwarmAgent(a, "read the parser")
			close(release)
			recap := waitQueuedRecap(t, s)[0]

			split := strings.Index(recap, "This session so far:")
			if got := split >= 0; got != c.want {
				t.Fatalf("split line present = %v, want %v:\n%s", got, c.want, recap)
			}
			if c.want {
				if !strings.Contains(recap, "sub-agents spent $0.2500") {
					t.Errorf("the split does not count this batch:\n%s", recap)
				}
				if j := strings.Index(recap, "This note reports the state"); j < split {
					t.Errorf("the split line is not before the instruction:\n%s", recap)
				}
			}
		})
	}
}
