package build

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"terva.sh/terva/packages/agent/config"
	"terva.sh/terva/packages/agent/tools"
)

// postureSession resolves a host session in a home whose user file holds
// userConfig and a project whose config file holds projectConfig.
func postureSession(t *testing.T, userConfig, projectConfig string) Resolved {
	t.Helper()
	advisorHome(t, userConfig)
	t.Setenv("TERVA_PERSONA_NAME", "")
	args := hostArgs(t)
	if projectConfig != "" {
		dir := filepath.Join(args.CWD, ".terva")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(projectConfig), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	r, err := Resolve(args, false)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	return r
}

// The system prompt of a new session carries the parallel text, the
// orchestrator text, or neither, by the three settings. The session's posture
// follows the prompt.
func TestTheSwarmPostureChoosesTheAddendum(t *testing.T) {
	for _, c := range []struct {
		name, user, project      string
		parallel, orch, delegate bool
	}{
		{"auto-swarm off, orchestrator", `{"auto_swarm_enabled": false, "swarm_posture": "orchestrator"}`, "", false, false, false},
		{"auto-swarm off, parallel", `{"auto_swarm_enabled": false, "swarm_posture": "parallel"}`, "", false, false, false},
		{"auto-swarm off, delegate", `{"auto_swarm_enabled": false, "swarm_posture": "delegate"}`, "", false, false, false},
		{"posture absent", `{"auto_swarm_enabled": true}`, "", true, false, false},
		{"parallel", `{"auto_swarm_enabled": true, "swarm_posture": "parallel"}`, "", true, false, false},
		{"orchestrator", `{"auto_swarm_enabled": true, "swarm_posture": "orchestrator"}`, "", false, true, false},
		{"delegate", `{"auto_swarm_enabled": true, "swarm_posture": "delegate"}`, "", false, false, true},
		{"nudge off, orchestrator", `{"auto_swarm_enabled": true, "auto_swarm_nudge": false, "swarm_posture": "orchestrator"}`, "", false, false, false},
		{"nudge off, delegate", `{"auto_swarm_enabled": true, "auto_swarm_nudge": false, "swarm_posture": "delegate"}`, "", false, false, false},
		{"nudge off, parallel", `{"auto_swarm_enabled": true, "auto_swarm_nudge": false}`, "", false, false, false},
		{"orchestrator in the project file", `{"auto_swarm_enabled": true}`, `{"swarm_posture": "orchestrator"}`, true, false, false},
		{"delegate in the project file", `{"auto_swarm_enabled": true}`, `{"swarm_posture": "delegate"}`, true, false, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := postureSession(t, c.user, c.project)
			if got := strings.Contains(r.SystemPrompt, AutoSwarmSystemAddendum); got != c.parallel {
				t.Errorf("parallel text in the prompt = %v, want %v", got, c.parallel)
			}
			if got := strings.Contains(r.SystemPrompt, OrchestratorSwarmSystemAddendum); got != c.orch {
				t.Errorf("orchestrator text in the prompt = %v, want %v", got, c.orch)
			}
			if got := strings.Contains(r.SystemPrompt, DelegateSwarmSystemAddendum); got != c.delegate {
				t.Errorf("delegate text in the prompt = %v, want %v", got, c.delegate)
			}
			want := ""
			switch {
			case c.orch:
				want = config.SwarmPostureOrchestrator
			case c.delegate:
				want = config.SwarmPostureDelegate
			}
			if got := SessionSwarmPosture(r.PromptSegments()); got != want {
				t.Errorf("SessionSwarmPosture = %q, want %q", got, want)
			}
		})
	}
}

// The persona roster follows the addendum under both postures.
func TestThePersonaRosterFollowsEitherAddendum(t *testing.T) {
	for _, c := range []struct{ posture, text string }{
		{"parallel", AutoSwarmSystemAddendum},
		{"orchestrator", OrchestratorSwarmSystemAddendum},
		{"delegate", DelegateSwarmSystemAddendum},
	} {
		t.Run(c.posture, func(t *testing.T) {
			seedUserConfig(t, `{"swarm_posture": "`+c.posture+`"}`)
			t.Setenv("TERVA_PERSONA_NAME", "")
			roster := personaRoster(dispatchablePersonas())
			if roster == "" {
				t.Fatal("no dispatchable persona, so the roster cannot be checked")
			}
			add := autoSwarmAddendum()
			at := strings.Index(add, c.text)
			if at != 0 || !strings.HasSuffix(add, roster) {
				t.Errorf("addendum = %q..., want the %s text first and the roster after it", add[:min(len(add), 80)], c.posture)
			}
		})
	}
}

// The orchestrator text is one constant, so it is the same with a default tier
// and without one. It names the three tiers a host needs, and no sentence in it
// tells the host to leave tier out.
func TestTheOrchestratorTextNamesATierOnEverySpawn(t *testing.T) {
	for name, text := range map[string]string{"orchestrator": OrchestratorSwarmSystemAddendum, "delegate": DelegateSwarmSystemAddendum} {
		for _, tier := range []string{"cheap", "weak", "host"} {
			if !regexp.MustCompile(`\b` + tier + `\b`).MatchString(text) {
				t.Errorf("the %s text does not name the %s tier", name, tier)
			}
		}
		omit := regexp.MustCompile(`(?i)\b(omit|leave out|drop|skip|without)\b[^.]*\btier\b|\btier\b[^.]*\b(omit|leave out|drop|skip)\b`)
		if m := omit.FindString(text); m != "" {
			t.Errorf("the %s text tells the host to leave tier out: %q", name, m)
		}
	}

	seedUserConfig(t, `{"swarm_posture": "orchestrator"}`)
	t.Setenv("TERVA_PERSONA_NAME", "")
	without := autoSwarmAddendum()
	seedUserConfig(t, `{"swarm_posture": "orchestrator", "swarm_default_tier": "cheap"}`)
	if with := autoSwarmAddendum(); with != without {
		t.Error("the addendum changes with swarm_default_tier")
	}
}

// The status tool that Resolve builds reports the posture that the prompt
// holds. Print mode and the workspace both run on that tool, so the report
// reaches every front end.
func TestTheStatusToolReportsThePostureOfThePrompt(t *testing.T) {
	for _, c := range []struct{ name, user, want string }{
		{"orchestrator", `{"auto_swarm_enabled": true, "swarm_posture": "orchestrator"}`, config.SwarmPostureOrchestrator},
		{"delegate", `{"auto_swarm_enabled": true, "swarm_posture": "delegate"}`, config.SwarmPostureDelegate},
		{"parallel", `{"auto_swarm_enabled": true}`, ""},
		{"auto-swarm off", `{"auto_swarm_enabled": false, "swarm_posture": "orchestrator"}`, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := postureSession(t, c.user, "")
			st, ok := r.ToolRegistry["terva_status"].(*tools.StatusTool)
			if !ok {
				t.Fatal("the session has no status tool")
			}
			if st.SwarmPosture != c.want {
				t.Errorf("status tool posture = %q, want %q", st.SwarmPosture, c.want)
			}
		})
	}
}

// The parallel and orchestrator texts are the measured baselines of stage 6.
// A change to either one makes the rows already recorded under it meaningless,
// so the delegate posture is a new text, and these two stay byte for byte.
func TestTheBaselineTextsDoNotChange(t *testing.T) {
	for name, c := range map[string]struct{ text, sum string }{
		"parallel":     {AutoSwarmSystemAddendum, "f0b9d36f44a89f377868c96d3cd60b70f3916996caed537cd88b90cf0bb323ad"},
		"orchestrator": {OrchestratorSwarmSystemAddendum, "6b38a87def385ab0545fb0593316e95844b6910af2807c08f54534aa5bb570bd"},
	} {
		got := sha256.Sum256([]byte(c.text))
		if hex.EncodeToString(got[:]) != c.sum {
			t.Errorf("the %s text changed. Add a new posture, and keep this text as the baseline", name)
		}
	}
}

// The delegate text puts a plan first and gives work to sub-agents by rule.
// It keeps a small change with the host, which the stage 3 ruling asks, and
// it does not forbid the host's own tools.
func TestTheDelegateTextIsADirective(t *testing.T) {
	text := DelegateSwarmSystemAddendum
	for _, want := range []string{"write a short plan", "to a sub-agent", "Make a change of a few lines in one file yourself", "Example:", "swarm_spawn call with targets", "a fix that a test failure points to", "any tier that runs on your own model, saves nothing"} {
		if !strings.Contains(text, want) {
			t.Errorf("the delegate text lacks %q", want)
		}
	}
	if m := regexp.MustCompile(`(?i)\b(never|do not|don't) (use|call|run) (read|grep|bash|edit|write|your (own )?tools)\b`).FindString(text); m != "" {
		t.Errorf("the delegate text forbids the host's own tools: %q", m)
	}
}
