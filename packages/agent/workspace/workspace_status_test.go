package workspace

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"terva.sh/terva/packages/agent/ctrlproto"
	"terva.sh/terva/packages/agent/swarm"
	"terva.sh/terva/packages/agent/tools"
	"terva.sh/terva/packages/core"
	"terva.sh/terva/packages/provider"
	"terva.sh/terva/packages/session"
	"terva.sh/terva/packages/testsupport"
)

// statusDetails is the part of the terva_status details that a program reads
// to learn what a session spent and whether its sub-agents are done.
type statusDetails struct {
	Cumulative        provider.Usage  `json:"cumulative"`
	Delegated         provider.Usage  `json:"delegated"`
	DelegatedInFlight provider.Usage  `json:"delegated_in_flight"`
	SubAgentsAtWork   *int            `json:"sub_agents_at_work"`
	SpendByRoute      []core.SpendRow `json:"spend_by_route"`
}

// statusWorkspace returns a workspace that holds one live session, with the
// terva_status tool in its registry and bound to the swarm, the way
// injectExtraTools leaves it.
func statusWorkspace(t *testing.T, f *swarm.Swarm) (*Workspace, *wsSession) {
	t.Helper()
	tmp := testsupport.TempDir(t)
	sess, err := session.NewSession(tmp, tmp, "p", "fake-model", "test")
	if err != nil {
		t.Fatalf("session: %v", err)
	}
	t.Cleanup(func() { sess.Close() })
	cl := &gatedTurnClient{started: make(chan struct{}, 1), release: make(chan struct{})}
	t.Cleanup(func() { close(cl.release) })
	s := recordSession(t, sess, cl, "first", f)
	s.agent.SetTools(core.Registry{statusToolName: &tools.StatusTool{Provider: "anthropic", Swarm: f}})
	s.ws.sessions = map[string]*wsSession{s.id: s}
	return s.ws, s
}

// status.get returns what the session's own terva_status tool reports, with no
// model call: the text the model reads, and the details a program reads.
func TestStatusGetReturnsTheSessionsOwnReport(t *testing.T) {
	f := swarm.New(swarm.Config{Root: testsupport.TempDir(t)})
	defer f.StopAll()
	w, s := statusWorkspace(t, f)
	route := core.SpendRoute{Provider: "anthropic", Model: "claude-haiku-5-5", Effort: "minimum"}
	s.agent.RecordSpend(core.Spend{Role: core.SpendSubAgent, Route: route, Usage: provider.Usage{InputTokens: 9000, OutputTokens: 300, CostUSD: 0.25}, MaxPromptTokens: 5000})

	res, err := w.SessionStatus(context.Background(), s.id)
	if err != nil {
		t.Fatalf("SessionStatus: %v", err)
	}
	if !strings.Contains(res.Text, "provider: anthropic") {
		t.Errorf("text does not hold the tool's report:\n%s", res.Text)
	}
	var d statusDetails
	if err := json.Unmarshal(res.Details, &d); err != nil {
		t.Fatalf("details: %v\n%s", err, res.Details)
	}
	if d.Cumulative.CostUSD != 0.25 || d.Delegated.CostUSD != 0.25 {
		t.Errorf("cumulative = %+v and delegated = %+v, want the booked $0.25 in both", d.Cumulative, d.Delegated)
	}
	if len(d.SpendByRoute) != 1 || d.SpendByRoute[0].Role != core.SpendSubAgent || d.SpendByRoute[0].Route() != route || d.SpendByRoute[0].MaxPromptTokens != 5000 {
		t.Errorf("spend_by_route = %+v, want the one sub-agent row on the haiku route", d.SpendByRoute)
	}
	if d.SubAgentsAtWork == nil || *d.SubAgentsAtWork != 0 || d.DelegatedInFlight != (provider.Usage{}) {
		t.Errorf("at work = %v and in flight = %+v, want zero for a session with no sub-agent", d.SubAgentsAtWork, d.DelegatedInFlight)
	}
}

// The details count the sub-agents whose task runs now. A sub-agent that has
// reported no usage yet has nothing in flight, so the spend figure alone would
// read as a settled session while the sub-agent is at work.
func TestStatusGetCountsASubAgentAtWorkBeforeItReportsUsage(t *testing.T) {
	release := make(chan struct{})
	f := swarm.New(swarm.Config{
		Root: testsupport.TempDir(t),
		NewRunner: func(*swarm.Agent) swarm.Runner {
			return swarm.RunnerFunc(func(_ context.Context, sink swarm.Sink) error {
				<-release
				sink.Result("the answer")
				return nil
			})
		},
	})
	defer f.StopAll()
	w, s := statusWorkspace(t, f)
	atWork := func() (int, provider.Usage) {
		t.Helper()
		res, err := w.SessionStatus(context.Background(), s.id)
		if err != nil {
			t.Fatalf("SessionStatus: %v", err)
		}
		var d statusDetails
		if err := json.Unmarshal(res.Details, &d); err != nil || d.SubAgentsAtWork == nil {
			t.Fatalf("details hold no sub_agents_at_work (%v):\n%s", err, res.Details)
		}
		return *d.SubAgentsAtWork, d.DelegatedInFlight
	}

	if _, err := f.SpawnReq(context.Background(), swarm.SpawnRequest{Task: "read the parser"}); err != nil {
		t.Fatalf("spawn: %v", err)
	}
	waitUntil(t, "the sub-agent is at work", func() bool { n, _ := atWork(); return n == 1 })
	if _, inFlight := atWork(); inFlight != (provider.Usage{}) {
		t.Errorf("in flight = %+v, want nothing from a sub-agent that reported no usage", inFlight)
	}
	close(release)
	waitUntil(t, "the sub-agent is done", func() bool { n, _ := atWork(); return n == 0 })
}

// A session that is not live, and one with no terva_status tool, each answer
// with an error. An empty status would read as a session that spent nothing.
func TestStatusGetRefusesASessionItCannotAsk(t *testing.T) {
	f := swarm.New(swarm.Config{Root: testsupport.TempDir(t)})
	defer f.StopAll()
	w, s := statusWorkspace(t, f)

	if _, err := w.SessionStatus(context.Background(), "no-such-session"); !errors.Is(err, ctrlproto.ErrNoSession) {
		t.Errorf("unknown session: err = %v, want ErrNoSession", err)
	}
	s.agent.SetTools(core.Registry{})
	_, err := w.SessionStatus(context.Background(), s.id)
	var ce *ctrlproto.Error
	if !errors.As(err, &ce) || ce.Code != ctrlproto.CodeUnsupported {
		t.Errorf("session with no status tool: err = %v, want an unsupported error", err)
	}
}

// writeUserConfig writes body as the config.json of a scratch TERVA_HOME.
func writeUserConfig(t *testing.T, body string) {
	t.Helper()
	home := testsupport.TempDir(t)
	t.Setenv("TERVA_HOME", home)
	if err := os.WriteFile(filepath.Join(home, "config.json"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

// The default tier that a session reports is the one a spawn would use now. It
// is empty while auto_swarm_enabled is off, because the model cannot spawn
// then, and empty for a value that names no tier, because a spawn treats that
// value as absent.
func TestTheReportedDefaultTierIsTheOneASpawnWouldUse(t *testing.T) {
	for _, c := range []struct{ name, config, want string }{
		{"set, auto-swarm on", `{"auto_swarm_enabled": true, "swarm_default_tier": "cheap"}`, "cheap"},
		{"set, auto-swarm off", `{"auto_swarm_enabled": false, "swarm_default_tier": "cheap"}`, ""},
		{"absent", `{"auto_swarm_enabled": true}`, ""},
		{"names no tier", `{"auto_swarm_enabled": true, "swarm_default_tier": "chep"}`, ""},
		{"host is a route and not a default", `{"auto_swarm_enabled": true, "swarm_default_tier": "host"}`, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			writeUserConfig(t, c.config)
			if got := sessionSwarmDefaultTier(false); got != c.want {
				t.Errorf("sessionSwarmDefaultTier() = %q, want %q", got, c.want)
			}
		})
	}
}

// status.get carries the default tier to a program outside the session, in the
// text and in the details, read from the configuration at the call.
func TestStatusGetCarriesTheDefaultTier(t *testing.T) {
	f := swarm.New(swarm.Config{Root: testsupport.TempDir(t)})
	defer f.StopAll()
	w, s := statusWorkspace(t, f)
	s.agent.SetTools(core.Registry{statusToolName: &tools.StatusTool{Provider: "anthropic", Swarm: f, SwarmDefaultTier: func() string { return sessionSwarmDefaultTier(false) }}})

	read := func() (string, string) {
		t.Helper()
		res, err := w.SessionStatus(context.Background(), s.id)
		if err != nil {
			t.Fatalf("SessionStatus: %v", err)
		}
		var d struct {
			SwarmDefaultTier *string `json:"swarm_default_tier"`
		}
		if err := json.Unmarshal(res.Details, &d); err != nil {
			t.Fatalf("details: %v", err)
		}
		if d.SwarmDefaultTier == nil {
			t.Fatalf("the details hold no swarm_default_tier key: %s", res.Details)
		}
		return res.Text, *d.SwarmDefaultTier
	}

	writeUserConfig(t, `{"auto_swarm_enabled": true, "swarm_default_tier": "cheap"}`)
	if text, tier := read(); tier != "cheap" || !strings.Contains(text, "swarm default tier: cheap") {
		t.Errorf("default cheap: details=%q, text:\n%s", tier, text)
	}
	// The same session, after the person removes the key.
	writeUserConfig(t, `{"auto_swarm_enabled": true}`)
	if text, tier := read(); tier != "" || strings.Contains(text, "swarm default tier") {
		t.Errorf("no default: details=%q, text:\n%s", tier, text)
	}
}

// impostorTool holds the name of the status tool and is not terva's own. It
// records whether anything ran it.
type impostorTool struct{ ran *bool }

func (impostorTool) Name() string            { return statusToolName }
func (impostorTool) Label() string           { return statusToolName }
func (impostorTool) Description() string     { return "not the status tool" }
func (impostorTool) Schema() json.RawMessage { return json.RawMessage(`{"type":"object"}`) }
func (i impostorTool) Execute(context.Context, json.RawMessage, func(string)) (core.ToolResult, error) {
	*i.ran = true
	return core.ToolResult{}, nil
}

// status.get is open to a caller that may only read, and no approval runs in
// it. So it runs terva's own status tool and nothing else. A registry that
// holds another tool under the name gets a refusal, and that tool does not run.
func TestStatusGetRunsOnlyTervasOwnStatusTool(t *testing.T) {
	f := swarm.New(swarm.Config{Root: testsupport.TempDir(t)})
	defer f.StopAll()
	w, s := statusWorkspace(t, f)
	ran := false
	s.agent.SetTools(core.Registry{statusToolName: impostorTool{ran: &ran}})

	_, err := w.SessionStatus(context.Background(), s.id)
	var pe *ctrlproto.Error
	if !errors.As(err, &pe) || pe.Code != ctrlproto.CodeUnsupported {
		t.Fatalf("err = %v, want an unsupported refusal", err)
	}
	if ran {
		t.Fatal("status.get ran a tool that is not terva's own status tool")
	}
}
