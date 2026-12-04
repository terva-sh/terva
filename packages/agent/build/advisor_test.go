package build

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"terva.sh/terva/packages/agent/config"
	"terva.sh/terva/packages/agent/internal/coretest"
	"terva.sh/terva/packages/agent/mode"
	"terva.sh/terva/packages/agent/tools"
	"terva.sh/terva/packages/core"
	"terva.sh/terva/packages/provider"
	"terva.sh/terva/packages/testsupport"
)

// advisorHome writes a user configuration that names an advisor on openai, and
// gives the host and the advisor a credential each.
func advisorHome(t *testing.T, config string) {
	t.Helper()
	seedUserConfig(t, config)
	t.Setenv("ANTHROPIC_API_KEY", "host-key")
	t.Setenv("OPENAI_API_KEY", "advisor-key")
}

const advisorOnOpenAI = `{"advisor": {"provider": "openai", "model": "gpt-5"}}`

func hostArgs(t *testing.T) Args {
	t.Helper()
	return Args{Provider: "anthropic", Model: "claude-haiku-4-5", CWD: testsupport.TempDir(t), NoExt: true, NoMCP: true}
}

func advisorOf(r Resolved) *tools.AdvisorTool {
	adv, _ := r.ToolRegistry[tools.AdvisorToolName].(*tools.AdvisorTool)
	return adv
}

// With no advisor block the session has no advisor tool, and its system prompt
// says nothing about one.
func TestNoAdvisorBlockMeansNoToolAndNoAddendum(t *testing.T) {
	advisorHome(t, `{}`)
	r, err := Resolve(hostArgs(t), false)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if advisorOf(r) != nil || r.Advisor != "" {
		t.Fatalf("a session with no advisor block has the tool (label %q)", r.Advisor)
	}
	if strings.Contains(r.SystemPrompt, "advisor") {
		t.Errorf("the system prompt names an advisor that the session lacks")
	}
}

// With a provider, a model and a credential, the host session has the tool, the
// addendum, and the route on the status tool. The tool and the addendum come
// and go together.
func TestAnAdvisorBlockRegistersTheToolWithItsAddendum(t *testing.T) {
	advisorHome(t, advisorOnOpenAI)
	r, err := Resolve(hostArgs(t), false)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	adv := advisorOf(r)
	if adv == nil {
		t.Fatal("the session has no advisor tool")
	}
	want := tools.AdvisorRoute{Provider: "openai", Model: "gpt-5", MaxUses: 3, MaxTokens: 2048}
	if adv.Route != want {
		t.Errorf("route = %+v, want %+v", adv.Route, want)
	}
	if r.Advisor != "openai gpt-5" {
		t.Errorf("Resolved.Advisor = %q, want the route an interface shows", r.Advisor)
	}
	if !strings.Contains(r.SystemPrompt, AdvisorAddendum()) {
		t.Errorf("the system prompt lacks the advisor addendum")
	}
	st, ok := r.ToolRegistry["terva_status"].(*tools.StatusTool)
	if !ok || st.Advisor != want {
		t.Errorf("the status tool holds the route %+v, want %+v", st.Advisor, want)
	}
	// A new agent of the session is bound to the tool, so the count of
	// advisor calls watches the agent before its first message.
	if a := r.NewAgent(core.AllowAll); adv.Agent != a {
		t.Errorf("the advisor tool is not bound to the session's agent")
	}
	// The advisor's own provider answers, under that provider's name.
	client, name, _, err := adv.Connect()
	if err != nil || client == nil || name != "openai" || client.Name() != "openai" {
		t.Errorf("Connect = client %v under %q (err %v), want the openai client", client, name, err)
	}
}

// Who gets no advisor, with the block set: a swarm sub-agent, a session with no
// tools, a chat, and a session whose advisor has no credential. None of them
// gets the addendum either.
func TestWhoGetsNoAdvisor(t *testing.T) {
	for name, change := range map[string]func(*Args){
		"a swarm sub-agent":        func(a *Args) { a.Mode = mode.SwarmAgent },
		"a session with no tools":  func(a *Args) { a.NoTools = true },
		"a chat":                   func(a *Args) { a.Experience = ExperienceChat },
		"no credential for openai": func(*Args) { os.Unsetenv("OPENAI_API_KEY") },
	} {
		t.Run(name, func(t *testing.T) {
			advisorHome(t, advisorOnOpenAI)
			args := hostArgs(t)
			change(&args)
			r, err := Resolve(args, false)
			if err != nil {
				t.Fatalf("Resolve: %v", err)
			}
			if advisorOf(r) != nil || r.Advisor != "" {
				t.Errorf("the session has the advisor tool")
			}
			if strings.Contains(r.SystemPrompt, AdvisorAddendum()) {
				t.Errorf("the system prompt promises an advisor that the session lacks")
			}
			if st, ok := r.ToolRegistry["terva_status"].(*tools.StatusTool); ok && st.Advisor.Model != "" {
				t.Errorf("the status tool names an advisor that the session lacks")
			}
		})
	}
}

// A project configuration that sets the block registers no tool, in a trusted
// directory too.
func TestAProjectAdvisorBlockRegistersNoTool(t *testing.T) {
	advisorHome(t, `{}`)
	args := hostArgs(t)
	if err := os.MkdirAll(filepath.Join(args.CWD, ".terva"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(args.CWD, ".terva", "config.json"), []byte(advisorOnOpenAI), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, trust := range []bool{false, true} {
		args.Trust = trust
		r, err := Resolve(args, false)
		if err != nil {
			t.Fatalf("Resolve: %v", err)
		}
		if advisorOf(r) != nil {
			t.Errorf("trust=%v: a project file gave the session an advisor", trust)
		}
	}
}

// The route is honoured strictly. Resolve gives an unknown model the default of
// the catalog, and an advisor must not bill a model that nobody named.
func TestAnAdvisorModelThatDoesNotResolveRegistersNoTool(t *testing.T) {
	advisorHome(t, `{"advisor": {"provider": "openai", "model": "no-such-model-anywhere"}}`)
	r, err := Resolve(hostArgs(t), false)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if advisorOf(r) != nil {
		t.Fatalf("the session has an advisor on %q, a model nobody named", advisorOf(r).Route.Model)
	}
}

// adviceBox is a stub of an Anthropic-style endpoint. It keeps the header and
// the body of each request, and it answers with one line of advice.
type adviceBox struct {
	mu      sync.Mutex
	headers []http.Header
	bodies  []map[string]any
}

func (b *adviceBox) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	var body map[string]any
	_ = json.Unmarshal(raw, &body)
	b.mu.Lock()
	b.headers = append(b.headers, r.Header.Clone())
	b.bodies = append(b.bodies, body)
	b.mu.Unlock()
	w.Header().Set("content-type", "text/event-stream")
	for _, frame := range []string{
		`{"type":"message_start","message":{"usage":{"input_tokens":120,"output_tokens":0}}}`,
		`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Check the lexer first."}}`,
		`{"type":"content_block_stop","index":0}`,
		`{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":7}}`,
		`{"type":"message_stop"}`,
	} {
		var kind struct {
			Type string `json:"type"`
		}
		_ = json.Unmarshal([]byte(frame), &kind)
		fmt.Fprintf(w, "event: %s\ndata: %s\n\n", kind.Type, frame)
	}
}

// The whole path, down to the bytes that the advisor's provider receives. The
// host runs on anthropic and the advisor on a named endpoint of the person.
// The request goes to that endpoint with that endpoint's key, it carries the
// cap on the answer, and it holds one system prompt, one user message, and no
// tool definition.
//
// 🔑 The cap is read from the request body and not from a struct in this
// process. A call that left the cap off would pass a test of the struct's
// default and fail here.
func TestTheAdvisorRequestOnTheWire(t *testing.T) {
	for _, tc := range []struct {
		name    string
		block   string
		wantCap float64
	}{
		{"the default cap", `"advisor": {"provider": "advice-box", "model": "advice-model"}`, 2048},
		{"a configured cap", `"advisor": {"provider": "advice-box", "model": "advice-model", "max_tokens": 512}`, 512},
	} {
		t.Run(tc.name, func(t *testing.T) {
			box := &adviceBox{}
			srv := httptest.NewServer(box)
			defer srv.Close()

			home := testsupport.TempDir(t)
			t.Setenv("TERVA_HOME", home)
			t.Setenv("ANTHROPIC_API_KEY", "host-key")
			t.Setenv("ADVICE_BOX_KEY", "advice-box-key")
			endpoint := config.EndpointConfig{BaseURL: srv.URL, API: "anthropic", APIKeyEnv: "ADVICE_BOX_KEY", ContextWindow: 200000}
			ep, _ := json.Marshal(endpoint)
			cfg := `{"endpoints": {"advice-box": ` + string(ep) + `}, ` + tc.block + `}`
			if err := os.WriteFile(filepath.Join(home, "config.json"), []byte(cfg), 0o600); err != nil {
				t.Fatal(err)
			}
			// The command line registers the endpoints of the user file at
			// start. A test does that step itself.
			if err := RegisterOrReplaceEndpoint("advice-box", endpoint); err != nil {
				t.Fatalf("register the endpoint: %v", err)
			}
			t.Cleanup(func() { UnregisterEndpoint("advice-box") })

			r, err := Resolve(hostArgs(t), false)
			if err != nil {
				t.Fatalf("Resolve: %v", err)
			}
			adv := advisorOf(r)
			if adv == nil {
				t.Fatal("the session has no advisor tool")
			}

			host := coretest.NewAgent(nil, "claude-haiku-4-5", "", nil)
			host.SetMessages([]provider.Message{
				{Role: provider.RoleUser, Time: time.Now(), Content: []provider.Content{provider.TextBlock{Text: "Why does the parser fail?"}}},
				{Role: provider.RoleAssistant, Content: []provider.Content{provider.ToolCallBlock{ID: "c1", Name: "read", Arguments: json.RawMessage(`{"path":"parser.go"}`)}}},
				{Role: provider.RoleTool, Content: []provider.Content{provider.ToolResultBlock{CallID: "c1", Content: []provider.Content{provider.TextBlock{Text: "package parser"}}}}},
			})
			res, err := adv.Execute(core.ContextWithAgent(context.Background(), host), nil, nil)
			if err != nil || res.IsError {
				t.Fatalf("Execute: err=%v result=%+v", err, res.Content)
			}
			if text := res.Content[0].(provider.TextBlock).Text; text != "Check the lexer first." {
				t.Errorf("advice = %q, want the text the endpoint sent", text)
			}

			if len(box.bodies) != 1 {
				t.Fatalf("the endpoint got %d request(s), want 1", len(box.bodies))
			}
			if got := box.headers[0].Get("x-api-key"); got != "advice-box-key" {
				t.Errorf("x-api-key = %q, want the key of the advisor's endpoint and not the host's", got)
			}
			body := box.bodies[0]
			if body["max_tokens"] != tc.wantCap {
				t.Errorf("max_tokens on the wire = %v, want %v", body["max_tokens"], tc.wantCap)
			}
			if body["model"] != "advice-model" {
				t.Errorf("model on the wire = %v, want advice-model", body["model"])
			}
			if _, has := body["tools"]; has {
				t.Errorf("the request holds tool definitions: %v", body["tools"])
			}
			raw, _ := json.Marshal(body)
			for _, native := range []string{`"tool_use"`, `"tool_result"`} {
				if strings.Contains(string(raw), native) {
					t.Errorf("the request holds a native %s block: %s", native, raw)
				}
			}
			msgs, _ := body["messages"].([]any)
			if len(msgs) != 1 {
				t.Fatalf("the request holds %d message(s), want 1: %s", len(msgs), raw)
			}
			if !strings.Contains(string(raw), "[tool call: read]") || !strings.Contains(string(raw), "package parser") {
				t.Errorf("the message lacks the tool call and its result as text: %s", raw)
			}
			system, _ := json.Marshal(body["system"])
			if !strings.Contains(string(system), "You are an advisor to a coding agent.") {
				t.Errorf("system on the wire = %s, want the advisor's fixed prompt", system)
			}

			// The spend books on the advisor's route.
			rows := host.SpendByRoute()
			if len(rows) != 1 || rows[0].Role != core.SpendAdvisor || rows[0].Provider != "advice-box" || rows[0].Model != "advice-model" {
				t.Fatalf("rows = %+v, want one advisor row on advice-box", rows)
			}
			if rows[0].Usage.InputTokens != 120 || rows[0].Usage.OutputTokens != 7 {
				t.Errorf("advisor usage = %+v, want 120 in and 7 out", rows[0].Usage)
			}
		})
	}
}
