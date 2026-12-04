package build

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"terva.sh/terva/packages/agent/imagegen"
	"terva.sh/terva/packages/agent/tools"
	"terva.sh/terva/packages/core"
	"terva.sh/terva/packages/core/permission"
	"terva.sh/terva/packages/provider"
	"terva.sh/terva/packages/testsupport"
)

type stubImageBackend struct{}

func (stubImageBackend) ID() string { return "stub" }

func (stubImageBackend) Generate(_ context.Context, _ imagegen.Request) (imagegen.Result, error) {
	png := append([]byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a}, []byte("stub")...)
	return imagegen.Result{
		Images:  []imagegen.Image{{Data: png, MimeType: "image/png"}},
		Backend: "stub",
		Model:   "stub-model",
	}, nil
}

// TestUseSandboxUpdatesGenerateImageAndSessionInspect verifies that
// Resolved.UseSandbox replaces the sandbox pointer on every sandbox-holding
// tool in ToolRegistry — including GenerateImageTool and SessionInspectTool,
// which the old concrete type switch missed — and that live Lock/Unlock flips
// (/jail and /unjail) and policy updates on the workspace sandbox immediately
// govern tool execution.
func TestUseSandboxUpdatesGenerateImageAndSessionInspect(t *testing.T) {
	root := testsupport.TempDir(t)
	outside := testsupport.TempDir(t)

	// Start with an unlocked throwaway sandbox (mimicking Resolve's per-resolve
	// sandbox before Workspace swaps in the session sandbox).
	throwaway := tools.NewSandbox(root)
	workspaceSB := tools.NewSandbox(root)
	workspaceSB.Lock()

	// Register a secret root on workspaceSB only, so SessionInspectTool rejects
	// reading from it iff it adopted workspaceSB.
	secretDir := filepath.Join(outside, "secrets")
	if err := os.MkdirAll(secretDir, 0o755); err != nil {
		t.Fatalf("mkdir secretDir: %v", err)
	}
	secretTranscript := filepath.Join(secretDir, "secret.jsonl")
	if err := os.WriteFile(secretTranscript, []byte(`{"type":"session","id":"s1","timestamp":"2026-01-01T00:00:00Z"}`+"\n"), 0o644); err != nil {
		t.Fatalf("write secret transcript: %v", err)
	}
	workspaceSB.AddSecretRoot(secretDir)

	imgReg := imagegen.NewRegistry()
	imgReg.Add(stubImageBackend{})

	genTool := &tools.GenerateImageTool{CWD: root, Sandbox: throwaway, Registry: imgReg}
	inspectTool := &tools.SessionInspectTool{CWD: root, Sandbox: throwaway}
	readTool := &tools.ReadTool{CWD: root, Sandbox: throwaway}
	writeTool := &tools.WriteTool{CWD: root, Sandbox: throwaway}

	r := &Resolved{
		Sandbox: throwaway,
		ToolRegistry: map[string]core.Tool{
			"generate_image":  genTool,
			"session_inspect": inspectTool,
			"read":            readTool,
			"write":           writeTool,
		},
	}

	r.UseSandbox(workspaceSB)

	if r.Sandbox != workspaceSB {
		t.Fatal("Resolved.Sandbox was not updated to workspace sandbox")
	}
	if genTool.Sandbox != workspaceSB {
		t.Fatal("GenerateImageTool.Sandbox still points to stale throwaway sandbox")
	}
	if inspectTool.Sandbox != workspaceSB {
		t.Fatal("SessionInspectTool.Sandbox still points to stale throwaway sandbox")
	}

	// 1. GenerateImageTool must observe live Lock/Unlock (/jail and /unjail)
	// on the replaced workspace sandbox.
	escapedPath := filepath.Join(outside, "escaped.png")
	args, err := json.Marshal(map[string]any{"prompt": "test", "path": escapedPath})
	if err != nil {
		t.Fatalf("marshal generate_image args: %v", err)
	}
	if _, err := genTool.Execute(context.Background(), args, nil); err == nil {
		t.Fatalf("expected locked workspace sandbox to reject generate_image write to %s", escapedPath)
	}

	// Flip /unjail on workspaceSB; GenerateImageTool must observe it without
	// another UseSandbox call.
	workspaceSB.Unlock()
	if _, err := genTool.Execute(context.Background(), args, nil); err != nil {
		t.Fatalf("expected unlocked workspace sandbox to allow generate_image write, got: %v", err)
	}
	if _, err := os.Stat(escapedPath); err != nil {
		t.Fatalf("expected generated image at %s: %v", escapedPath, err)
	}

	// Re-lock (/jail); GenerateImageTool must reject outside writes again.
	workspaceSB.Lock()
	escapedPath2 := filepath.Join(outside, "escaped2.png")
	args2, _ := json.Marshal(map[string]any{"prompt": "test", "path": escapedPath2})
	if _, err := genTool.Execute(context.Background(), args2, nil); err == nil {
		t.Fatalf("expected re-locked workspace sandbox to reject generate_image write to %s", escapedPath2)
	}

	// 2. SessionInspectTool must enforce the replaced workspace sandbox's
	// secret root and live Lock/Unlock state.
	if !inspectTool.Sandbox.Locked() {
		t.Fatal("SessionInspectTool.Sandbox.Locked() should reflect live workspace Lock()")
	}
	inspectArgs, _ := json.Marshal(map[string]any{"path": secretTranscript})
	res, err := inspectTool.Execute(context.Background(), inspectArgs, nil)
	if err != nil {
		t.Fatalf("unexpected Go error from session_inspect: %v", err)
	}
	if !res.IsError {
		t.Fatalf("expected workspace sandbox secret root to block session_inspect on %s, got success: %+v", secretTranscript, res.Content)
	}
	var errText strings.Builder
	for _, c := range res.Content {
		if tb, ok := c.(provider.TextBlock); ok {
			errText.WriteString(tb.Text)
		}
	}
	if !strings.Contains(errText.String(), "session_inspect:") || strings.Contains(errText.String(), "no such file") {
		t.Fatalf("unexpected session_inspect error message: %q", errText.String())
	}
}

// TestUseSandboxRebindsEveryRegisteredSandboxField builds a full default tool
// registry (including optional imagegen) and checks via reflection that every
// registered tool holding a *tools.Sandbox field adopts the replacement sandbox
// after UseSandbox.
func TestUseSandboxRebindsEveryRegisteredSandboxField(t *testing.T) {
	cwd := testsupport.TempDir(t)
	throwaway := tools.NewSandbox(cwd)
	replacement := tools.NewSandbox(cwd)
	replacement.Lock()

	imgReg := imagegen.NewRegistry()
	imgReg.Add(stubImageBackend{})

	reg := BuildToolRegistry(Args{}, permission.ApprovalWorkspace, cwd, throwaway, "", "", false, imgReg)
	r := &Resolved{Sandbox: throwaway, ToolRegistry: reg}
	r.UseSandbox(replacement)

	sandboxPtrType := reflect.TypeOf((*tools.Sandbox)(nil))
	checked := 0
	for name, tool := range r.ToolRegistry {
		v := reflect.ValueOf(tool)
		if v.Kind() == reflect.Ptr {
			v = v.Elem()
		}
		if v.Kind() != reflect.Struct {
			continue
		}
		typ := v.Type()
		for i := 0; i < v.NumField(); i++ {
			if typ.Field(i).Type != sandboxPtrType {
				continue
			}
			checked++
			got := v.Field(i).Interface().(*tools.Sandbox)
			if got != replacement {
				t.Errorf("tool %q (%T) field %s still points to stale sandbox after UseSandbox", name, tool, typ.Field(i).Name)
			}
		}
	}
	if checked < 8 {
		t.Fatalf("expected at least 8 sandbox-holding tools in BuildToolRegistry, checked %d", checked)
	}
}
