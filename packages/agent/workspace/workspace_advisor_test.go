package workspace

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"terva.sh/terva/packages/agent/build"
	"terva.sh/terva/packages/agent/ctrlproto"
	"terva.sh/terva/packages/agent/tools"
	"terva.sh/terva/packages/testsupport"
)

// advisorSession returns a workspace session on openai, in a home whose user
// file holds config. Both providers have a credential.
func advisorSession(t *testing.T, config string) (*Workspace, *wsSession) {
	t.Helper()
	home := testsupport.TempDir(t)
	t.Setenv("TERVA_HOME", home)
	t.Setenv("OPENAI_API_KEY", "host-key")
	t.Setenv("ANTHROPIC_API_KEY", "advisor-key")
	if err := os.WriteFile(filepath.Join(home, "config.json"), []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	w, err := NewWorkspace(build.Args{
		Provider: "openai", Model: "gpt-5", CWD: testsupport.TempDir(t), NoExt: true, NoMCP: true,
	}, "test")
	if err != nil {
		t.Fatalf("NewWorkspace: %v", err)
	}
	t.Cleanup(func() { w.Close() })
	info, err := w.CreateSession(context.Background(), ctrlproto.CreateOpts{})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	s := w.existing(info.ID)
	if s == nil {
		t.Fatal("session did not materialize")
	}
	return w, s
}

// advisorItem returns the advisor item of the session's settings surface.
func advisorItem(s *wsSession) (ctrlproto.SettingItem, bool) {
	return settingsItem(s.settingsView(), "advisor")
}

// A session that the workspace builds holds the advisor tool when the user file
// names one, and its settings surface shows the advisor's provider and model.
// The TUI badge and the web panel both read that surface. The item has one
// option and the surface refuses a change, so no client can move a transcript
// to another provider.
func TestASessionShowsItsAdvisorAndRefusesAChange(t *testing.T) {
	_, s := advisorSession(t, `{"advisor": {"provider": "anthropic", "model": "claude-opus-4-5", "reasoning": "high"}}`)

	tl, ok := s.agent.LookupTool(tools.AdvisorToolName)
	if !ok {
		t.Fatal("the session has no advisor tool")
	}
	if _, ok := tl.(*tools.AdvisorTool); !ok {
		t.Fatalf("advisor is %T, want *tools.AdvisorTool", tl)
	}

	it, ok := advisorItem(s)
	if !ok {
		t.Fatal("the settings surface has no advisor item")
	}
	if it.Value != "anthropic claude-opus-4-5 (thinking: high)" || it.Group != "security" {
		t.Errorf("advisor item = %q in group %q, want the route in the security group", it.Value, it.Group)
	}
	if len(it.Options) != 1 || it.Options[0].Value != it.Value {
		t.Errorf("advisor item offers %v, want its own value alone", it.Options)
	}

	err := s.settingsAction("set", map[string]string{"key": "advisor", "value": "openai gpt-5"})
	if err == nil || !strings.Contains(err.Error(), "user config.json") {
		t.Fatalf("a change of the advisor from the surface gave %v, want a refusal that names the user file", err)
	}
	if again, _ := advisorItem(s); again.Value != it.Value {
		t.Errorf("the refused change moved the advisor to %q", again.Value)
	}
}

// A session with no advisor shows nothing for it.
func TestASessionWithNoAdvisorShowsNoAdvisorItem(t *testing.T) {
	_, s := advisorSession(t, `{}`)
	if _, ok := s.agent.LookupTool(tools.AdvisorToolName); ok {
		t.Fatal("a session with no advisor block has the tool")
	}
	if it, ok := advisorItem(s); ok {
		t.Fatalf("the settings surface shows an advisor item: %+v", it)
	}
}

// status.get carries the advisor to a program outside the session: its route in
// the text and in the details, and the count of calls that failed.
func TestTheStatusOfASessionNamesItsAdvisor(t *testing.T) {
	w, s := advisorSession(t, `{"advisor": {"provider": "anthropic", "model": "claude-opus-4-5"}}`)
	res, err := w.SessionStatus(context.Background(), s.id)
	if err != nil {
		t.Fatalf("SessionStatus: %v", err)
	}
	if !strings.Contains(res.Text, "advisor: anthropic claude-opus-4-5, at most 3 call(s)") {
		t.Errorf("the status report does not name the advisor:\n%s", res.Text)
	}
	if !strings.Contains(string(res.Details), `"advisor_errors":0`) || !strings.Contains(string(res.Details), `"model":"claude-opus-4-5"`) {
		t.Errorf("the details lack the advisor and its error count: %s", res.Details)
	}
}
