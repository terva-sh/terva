package build

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"terva.sh/terva/packages/agent/mode"
	"terva.sh/terva/packages/agent/swarm"
	"terva.sh/terva/packages/agent/tools"
	"terva.sh/terva/packages/core"
	"terva.sh/terva/packages/core/stall"
	"terva.sh/terva/packages/testsupport"
)

type stubToolDepsAsker struct{}

func (stubToolDepsAsker) Ask(context.Context, []core.UserQuestion) ([]core.UserAnswer, error) {
	return nil, nil
}

type stubToolDepsEscalator struct{}

func (stubToolDepsEscalator) Target() (stall.EscalationTarget, bool) {
	return stall.EscalationTarget{}, false
}

func (stubToolDepsEscalator) Escalate(context.Context, stall.EscalationRequest) (stall.EscalationOutcome, error) {
	return stall.EscalationOutcome{}, nil
}

func hasSegmentSource(segs []PromptSegment, src string) bool {
	for _, s := range segs {
		if s.Source == src {
			return true
		}
	}
	return false
}

// TestSessionToolDepsConstructsBoundToolsOnFirstBuildAndRebuild verifies that
// passing caller-owned stores, channels, and status hooks into build.Resolve
// binds every built-in tool on first build and preserves those bindings across
// LiveToolSet.Rebuild without a post-resolve re-binding chain.
func TestSessionToolDepsConstructsBoundToolsOnFirstBuildAndRebuild(t *testing.T) {
	home := testsupport.TempDir(t)
	t.Setenv("TERVA_HOME", home)
	t.Setenv("OPENAI_API_KEY", "test-key")
	cwd := initTicketDir(t)

	sb := tools.NewSandbox(cwd)
	_, tasksCtrl := sharedTasksResolved()
	memTool := &tools.MemoryTool{}
	files := tools.NewFileState()
	card := &tools.TicketCard{}
	asker := stubToolDepsAsker{}
	esc := stubToolDepsEscalator{}
	sw := &swarm.Swarm{}
	outsideCalled := false
	outside := func(path string) (string, bool) {
		outsideCalled = true
		return "watcher", strings.HasSuffix(path, "outside.txt")
	}
	extIdentities := []tools.ExtensionIdentity{{Name: "ext-alpha", Version: "1.0.0"}}

	deps := &SessionToolDeps{
		Sandbox:     sb,
		Tasks:       tasksCtrl,
		Memory:      memTool,
		Files:       files,
		TicketCard:  card,
		Asker:       asker,
		Escalator:   esc,
		OutsideData: outside,
		Status: StatusToolHooks{
			Swarm:            sw,
			SwarmDefaultTier: func() string { return "high" },
			Extensions:       func() []tools.ExtensionIdentity { return extIdentities },
		},
	}

	baseArgs := Args{
		Provider: "openai",
		Model:    "gpt-5",
		CWD:      cwd,
		NoExt:    true,
		NoMCP:    true,
	}
	args := baseArgs
	args.ToolDeps = deps

	r, err := Resolve(args, true)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}

	assertBound := func(label string, reg core.Registry, resolved *Resolved) {
		t.Helper()
		if resolved != nil {
			if resolved.Sandbox != sb {
				t.Errorf("%s: Resolved.Sandbox did not adopt SessionToolDeps.Sandbox", label)
			}
			if resolved.Tasks != tasksCtrl {
				t.Errorf("%s: Resolved.Tasks did not adopt SessionToolDeps.Tasks", label)
			}
			if resolved.Files() != files {
				t.Errorf("%s: Resolved.Files() did not adopt SessionToolDeps.Files", label)
			}
			if resolved.asker != asker {
				t.Errorf("%s: Resolved.asker did not adopt SessionToolDeps.Asker", label)
			}
			if resolved.escalator != esc {
				t.Errorf("%s: Resolved.escalator did not adopt SessionToolDeps.Escalator", label)
			}
		}

		rt, ok := reg["read"].(*tools.ReadTool)
		if !ok {
			t.Fatalf("%s: read is %T", label, reg["read"])
		}
		if rt.Sandbox != sb || rt.Files != files {
			t.Errorf("%s: ReadTool not bound to caller Sandbox/Files", label)
		}
		if rt.OutsideData == nil {
			t.Errorf("%s: ReadTool.OutsideData not bound", label)
		} else {
			src, ok := rt.OutsideData("/tmp/outside.txt")
			if !ok || src != "watcher" || !outsideCalled {
				t.Errorf("%s: ReadTool.OutsideData = (%q, %v), called=%v", label, src, ok, outsideCalled)
			}
		}

		if wt, ok := reg["write"].(*tools.WriteTool); !ok || wt.Sandbox != sb || wt.Files != files {
			t.Errorf("%s: WriteTool not bound to caller Sandbox/Files", label)
		}
		if et, ok := reg["edit"].(*tools.EditTool); !ok || et.Sandbox != sb || et.Files != files {
			t.Errorf("%s: EditTool not bound to caller Sandbox/Files", label)
		}
		if bt, ok := reg["bash"].(*tools.BashTool); !ok || bt.Sandbox != sb {
			t.Errorf("%s: BashTool not bound to caller Sandbox", label)
		}
		if at, ok := reg["ask_user_question"].(*tools.AskUserTool); !ok || at.Asker != asker {
			t.Errorf("%s: AskUserTool.Asker not bound", label)
		}
		if mt, ok := reg["memory"].(*tools.MemoryTool); !ok || mt != memTool {
			t.Errorf("%s: memory tool did not reuse caller MemoryTool", label)
		}
		if ct, ok := reg["ticket_claim"].(*tools.TicketClaimTool); !ok || ct.Tasks != tools.TaskBoard(tasksCtrl.Store()) {
			t.Errorf("%s: ticket_claim not bound to caller Tasks", label)
		} else if ct.TicketCore.Card != card {
			t.Errorf("%s: TicketCore.Card did not adopt caller TicketCard", label)
		}
		if st, ok := reg["terva_status"].(*tools.StatusTool); !ok {
			t.Errorf("%s: terva_status missing", label)
		} else {
			if st.Swarm != sw {
				t.Errorf("%s: StatusTool.Swarm not bound", label)
			}
			if st.SwarmDefaultTier == nil || st.SwarmDefaultTier() != "high" {
				t.Errorf("%s: StatusTool.SwarmDefaultTier did not use hook override", label)
			}
		}
	}

	assertBound("first build", r.ToolRegistry, &r)

	// Verify LiveToolSet.Rebuild preserves caller-owned bindings via SessionToolDeps.
	ag := r.NewAgent(core.AllowAll)
	live := LiveToolSet{
		Args:        baseArgs,
		Sandbox:     sb,
		Tasks:       tasksCtrl,
		Memory:      memTool,
		Files:       files,
		TicketCard:  card,
		Asker:       asker,
		Escalator:   esc,
		OutsideData: outside,
		Status:      deps.Status,
	}
	outsideCalled = false
	live.Rebuild(ag)
	rebuiltReg := ag.ToolsSnapshot()
	if rt, ok := rebuiltReg["read"].(*tools.ReadTool); !ok || rt.Sandbox != sb || rt.Files != files {
		t.Errorf("rebuild: ReadTool lost Sandbox/Files binding")
	} else if rt.OutsideData == nil {
		t.Errorf("rebuild: ReadTool lost OutsideData callback")
	} else if src, ok := rt.OutsideData("/tmp/outside.txt"); !ok || src != "watcher" || !outsideCalled {
		t.Errorf("rebuild: ReadTool.OutsideData = (%q, %v), called=%v", src, ok, outsideCalled)
	}
	if mt, ok := rebuiltReg["memory"].(*tools.MemoryTool); !ok || mt != memTool {
		t.Errorf("rebuild: memory lost caller MemoryTool")
	}
	if at, ok := rebuiltReg["ask_user_question"].(*tools.AskUserTool); !ok || at.Asker != asker {
		t.Errorf("rebuild: AskUserTool lost Asker binding")
	}
	if ct, ok := rebuiltReg["ticket_claim"].(*tools.TicketClaimTool); !ok || ct.Tasks != tools.TaskBoard(tasksCtrl.Store()) || ct.TicketCore.Card != card {
		t.Errorf("rebuild: ticket_claim lost Tasks or TicketCard binding")
	}
	if st, ok := rebuiltReg["terva_status"].(*tools.StatusTool); !ok || st.Swarm != sw || st.SwarmDefaultTier == nil || st.SwarmDefaultTier() != "high" {
		t.Errorf("rebuild: terva_status lost StatusToolHooks")
	}

	// Verify LiveToolSet.Rebuild also preserves dependencies supplied only on
	// Args.ToolDeps (such as OutsideData) when LiveToolSet does not repeat them.
	outsideCalled = false
	LiveToolSet{Args: args}.Rebuild(ag)
	inheritedReg := ag.ToolsSnapshot()
	if rt, ok := inheritedReg["read"].(*tools.ReadTool); !ok || rt.Sandbox != sb || rt.Files != files {
		t.Errorf("rebuild (inherited Args.ToolDeps): ReadTool lost Sandbox/Files binding")
	} else if rt.OutsideData == nil {
		t.Errorf("rebuild (inherited Args.ToolDeps): ReadTool lost OutsideData callback")
	} else if src, ok := rt.OutsideData("/tmp/outside.txt"); !ok || src != "watcher" || !outsideCalled {
		t.Errorf("rebuild (inherited Args.ToolDeps): ReadTool.OutsideData = (%q, %v), called=%v", src, ok, outsideCalled)
	}
}

// TestStatusToolPopulatesCrossHostFieldsInResolve checks that terva_status gets
// SwarmDefaultTier, SwarmPosture, and Advisor populated inside Resolve itself,
// so non-workspace hosts (print/json/rpc/acp) report the same metadata as
// workspace sessions without relying on workspace injectExtraTools.
func TestStatusToolPopulatesCrossHostFieldsInResolve(t *testing.T) {
	seedUserConfig(t, `{
		"auto_swarm_enabled": true,
		"swarm_default_tier": "weak",
		"swarm_posture": "orchestrator",
		"advisor": {"provider": "openai", "model": "gpt-5"}
	}`)
	t.Setenv("ANTHROPIC_API_KEY", "host-key")
	t.Setenv("OPENAI_API_KEY", "advisor-key")

	for _, m := range []mode.Mode{mode.Print, mode.JSON, mode.RPC, mode.ACP} {
		r, err := Resolve(Args{
			Mode:     m,
			Provider: "anthropic",
			Model:    "claude-haiku-4-5",
			CWD:      testsupport.TempDir(t),
			NoExt:    true,
			NoMCP:    true,
		}, false)
		if err != nil {
			t.Fatalf("mode %v Resolve: %v", m, err)
		}
		st, ok := r.ToolRegistry["terva_status"].(*tools.StatusTool)
		if !ok {
			t.Fatalf("mode %v: terva_status missing", m)
		}
		if st.SwarmDefaultTier == nil {
			t.Fatalf("mode %v: StatusTool.SwarmDefaultTier is nil", m)
		}
		if got := st.SwarmDefaultTier(); got != "weak" {
			t.Errorf("mode %v: SwarmDefaultTier() = %q, want %q", m, got, "weak")
		}
		if st.SwarmPosture != "orchestrator" {
			t.Errorf("mode %v: StatusTool.SwarmPosture = %q, want %q", m, st.SwarmPosture, "orchestrator")
		}
		if st.Advisor.Provider != "openai" || st.Advisor.Model != "gpt-5" {
			t.Errorf("mode %v: StatusTool.Advisor = %+v, want openai/gpt-5", m, st.Advisor)
		}
	}
}

// TestToolsAllowlistFiltersStage1AndStage2BuiltinsUniformly verifies that
// --tools filters Stage 2 built-in tools (skill, advisor, activate_tools,
// task_*) consistently with Stage 1 built-ins, withholds matching prompt
// segments when excluded, and preserves the deliver_result exemption for
// structured-deliverable swarm children.
func TestToolsAllowlistFiltersStage1AndStage2BuiltinsUniformly(t *testing.T) {
	home := testsupport.TempDir(t)
	t.Setenv("TERVA_HOME", home)
	t.Setenv("ANTHROPIC_API_KEY", "host-key")
	t.Setenv("OPENAI_API_KEY", "advisor-key")

	cfgJSON := `{"lazy_tools": true, "advisor": {"provider": "openai", "model": "gpt-5"}}`
	if err := os.WriteFile(filepath.Join(home, "config.json"), []byte(cfgJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	skillDir := filepath.Join(home, "skills", "demo-skill")
	if err := os.MkdirAll(skillDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte("---\nname: demo-skill\ndescription: Demo skill\n---\nBody.\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	cwd := initTicketDir(t)

	// 1. Allowlist with only Stage 1 tools excludes all Stage 2 built-ins and
	// their prompt segments.
	rOnlyRead, err := Resolve(Args{
		Provider: "anthropic",
		Model:    "claude-haiku-4-5",
		CWD:      cwd,
		Tools:    []string{"read", "terva_status"},
		NoExt:    true,
		NoMCP:    true,
	}, false)
	if err != nil {
		t.Fatalf("Resolve (read only): %v", err)
	}
	for _, excluded := range []string{"skill", "advisor", "activate_tools", "task_list", "task_create", "task_update", "task_archive"} {
		if _, ok := rOnlyRead.ToolRegistry[excluded]; ok {
			t.Errorf("Stage 2 tool %q leaked past --tools allowlist", excluded)
		}
	}
	if rOnlyRead.SkillTool != nil {
		t.Error("Resolved.SkillTool should be nil when skill is excluded by --tools")
	}
	if rOnlyRead.Advisor != "" {
		t.Errorf("Resolved.Advisor = %q, want empty when advisor is excluded by --tools", rOnlyRead.Advisor)
	}
	if st, ok := rOnlyRead.ToolRegistry["terva_status"].(*tools.StatusTool); ok && st.Advisor.Provider != "" {
		t.Errorf("StatusTool.Advisor = %+v, want zero when advisor is excluded", st.Advisor)
	}
	for _, src := range []string{SourceSkills, SourceAdvisor, SourceTasks} {
		if hasSegmentSource(rOnlyRead.SystemSegments, src) {
			t.Errorf("prompt segment %q present even though its tool was excluded by --tools", src)
		}
	}

	// 2. Allowlist naming specific Stage 2 built-ins admits only those tools.
	rSelected, err := Resolve(Args{
		Provider: "anthropic",
		Model:    "claude-haiku-4-5",
		CWD:      cwd,
		Tools:    []string{"read", "skill", "advisor", "activate_tools", "task_list"},
		NoExt:    true,
		NoMCP:    true,
	}, false)
	if err != nil {
		t.Fatalf("Resolve (selected stage 2): %v", err)
	}
	for _, want := range []string{"read", "skill", "advisor", "activate_tools", "task_list"} {
		if _, ok := rSelected.ToolRegistry[want]; !ok {
			t.Errorf("expected allowed tool %q in registry", want)
		}
	}
	for _, unwanted := range []string{"task_create", "task_update", "task_archive", "write"} {
		if _, ok := rSelected.ToolRegistry[unwanted]; ok {
			t.Errorf("excluded tool %q should not be in registry", unwanted)
		}
	}
	for _, src := range []string{SourceSkills, SourceAdvisor, SourceTasks} {
		if !hasSegmentSource(rSelected.SystemSegments, src) {
			t.Errorf("expected prompt segment %q when its tool is allowed", src)
		}
	}

	// 3. Swarm child with DeliverableSchema retains deliver_result even when
	// --tools narrows the registry.
	rChild, err := Resolve(Args{
		Mode:              mode.SwarmAgent,
		Provider:          "anthropic",
		Model:             "claude-haiku-4-5",
		CWD:               cwd,
		Tools:             []string{"read"},
		DeliverableSchema: json.RawMessage(`{"type":"object"}`),
		NoExt:             true,
		NoMCP:             true,
	}, false)
	if err != nil {
		t.Fatalf("Resolve (swarm child): %v", err)
	}
	if _, ok := rChild.ToolRegistry["deliver_result"]; !ok {
		t.Error("deliver_result must remain registered for schema-carrying swarm children even under --tools")
	}
}
