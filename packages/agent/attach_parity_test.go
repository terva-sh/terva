package agent

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sync"
	"testing"
	"time"

	"terva.sh/terva/packages/agent/build"
	"terva.sh/terva/packages/agent/config"
	"terva.sh/terva/packages/agent/ctrlproto"
	"terva.sh/terva/packages/agent/ctrlproto/ctrlclient"
	"terva.sh/terva/packages/agent/modes"
	"terva.sh/terva/packages/agent/workspace"
	"terva.sh/terva/packages/testsupport"
)

type parityPipeConn struct {
	in   <-chan ctrlproto.Frame
	out  chan<- ctrlproto.Frame
	done chan struct{}
	once *sync.Once
}

func newParityPipe() (client, server ctrlproto.FrameConn) {
	a2b := make(chan ctrlproto.Frame, 64)
	b2a := make(chan ctrlproto.Frame, 64)
	done := make(chan struct{})
	once := &sync.Once{}
	return &parityPipeConn{in: b2a, out: a2b, done: done, once: once},
		&parityPipeConn{in: a2b, out: b2a, done: done, once: once}
}

func (p *parityPipeConn) ReadFrame(ctx context.Context) (ctrlproto.Frame, error) {
	select {
	case f := <-p.in:
		return f, nil
	case <-p.done:
		return ctrlproto.Frame{}, errors.New("pipe closed")
	case <-ctx.Done():
		return ctrlproto.Frame{}, ctx.Err()
	}
}

func (p *parityPipeConn) WriteFrame(ctx context.Context, f ctrlproto.Frame) error {
	select {
	case p.out <- f:
		return nil
	case <-p.done:
		return errors.New("pipe closed")
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (p *parityPipeConn) Close() error {
	p.once.Do(func() { close(p.done) })
	return nil
}

// newParityWorkspaceAndAttach starts a real *workspace.Workspace (local TUI
// carrier) and a real *ctrlclient.Service wired over ctrlproto.ServeConn
// (terva attach carrier) backed by that same workspace.
func newParityWorkspaceAndAttach(t *testing.T) (w *workspace.Workspace, attachSvc *ctrlclient.Service, sessID, home, cwd string) {
	t.Helper()
	home = testsupport.TempDir(t)
	cwd = testsupport.TempDir(t)
	t.Setenv("TERVA_HOME", home)
	t.Setenv("OPENAI_API_KEY", "test-key-parity")

	var err error
	w, err = workspace.NewWorkspace(build.Args{
		Provider:   "openai",
		Model:      "gpt-5",
		CWD:        cwd,
		NoExt:      true,
		NoMCP:      true,
		WithSkills: true,
	}, "test")
	if err != nil {
		t.Fatalf("NewWorkspace: %v", err)
	}
	t.Cleanup(func() { w.Close() })

	info, err := w.CreateSession(context.Background(), ctrlproto.CreateOpts{})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	c, err := ctrlclient.New(ctrlclient.Options{
		Backoff: 10 * time.Millisecond,
		Dial: func(ctx context.Context) (ctrlproto.FrameConn, error) {
			cc, sc := newParityPipe()
			go func() {
				_, _ = ctrlproto.ServeConn(ctx, sc, w, ctrlproto.ServerHello("test-daemon", "test"))
				_ = sc.Close()
			}()
			return cc, nil
		},
	})
	if err != nil {
		t.Fatalf("ctrlclient.New: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	t.Cleanup(func() { _ = c.Close() })
	go func() { _ = c.Run(ctx) }()

	deadline := time.Now().Add(5 * time.Second)
	for !c.Connected() {
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for ctrlclient connect")
		}
		time.Sleep(2 * time.Millisecond)
	}
	return w, c.Service(), info.ID, home, cwd
}

func writeParitySkill(t *testing.T, home, name, desc, body string) {
	t.Helper()
	dir := filepath.Join(home, "skills", name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", dir, err)
	}
	doc := "---\nname: " + name + "\ndescription: " + desc + "\n---\n\n" + body + "\n"
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(doc), 0o644); err != nil {
		t.Fatalf("write SKILL.md: %v", err)
	}
}

func TestLocalAndAttachParityJailUnjail(t *testing.T) {
	w, attachSvc, sessID, _, cwd := newParityWorkspaceAndAttach(t)
	ctx := context.Background()

	type peer struct {
		name string
		ctrl ctrlproto.SandboxController
		svc  ctrlproto.WorkspaceService
	}
	peers := []peer{
		{name: "local", ctrl: w, svc: w},
		{name: "attach", ctrl: attachSvc, svc: attachSvc},
	}

	for _, p := range peers {
		t.Run(p.name, func(t *testing.T) {
			// Start locked.
			jRes, err := p.ctrl.Jail(ctx, ctrlproto.SandboxJailParams{})
			if err != nil {
				t.Fatalf("Jail: %v", err)
			}
			if !jRes.Jailed || !w.Sandbox().Locked() {
				t.Fatalf("expected jailed state, got result=%+v locked=%v", jRes, w.Sandbox().Locked())
			}
			if sf, err := p.svc.Surface(ctx, sessID, "permissions"); err != nil || sf.Permissions == nil || !sf.Permissions.Jailed {
				t.Fatalf("permissions surface did not reflect jailed=true: sf=%+v err=%v", sf.Permissions, err)
			}

			// Session-only unjail unlocks live sandbox without persisting.
			uRes, err := p.ctrl.Unjail(ctx, ctrlproto.SandboxUnjailParams{})
			if err != nil {
				t.Fatalf("Unjail: %v", err)
			}
			if uRes.Jailed || w.Sandbox().Locked() {
				t.Fatalf("expected unjailed state, got result=%+v locked=%v", uRes, w.Sandbox().Locked())
			}
			if sf, err := p.svc.Surface(ctx, sessID, "permissions"); err != nil || sf.Permissions == nil || sf.Permissions.Jailed {
				t.Fatalf("permissions surface did not reflect jailed=false: sf=%+v err=%v", sf.Permissions, err)
			}

			// Persisted unjail + rejail round-trip.
			if _, err := p.ctrl.Unjail(ctx, ctrlproto.SandboxUnjailParams{Always: true}); err != nil {
				t.Fatalf("Unjail(always): %v", err)
			}
			if unjailed, err := config.IsPathUnjailed(cwd); err != nil || !unjailed {
				t.Fatalf("Unjail(always) did not persist unjail for %s: unjailed=%v err=%v", cwd, unjailed, err)
			}
			if _, err := p.ctrl.Jail(ctx, ctrlproto.SandboxJailParams{Always: true}); err != nil {
				t.Fatalf("Jail(always): %v", err)
			}
			if unjailed, err := config.IsPathUnjailed(cwd); err != nil || unjailed {
				t.Fatalf("Jail(always) did not clear persisted unjail for %s: unjailed=%v err=%v", cwd, unjailed, err)
			}
		})
	}
}

func TestLocalAndAttachParitySkillReload(t *testing.T) {
	w, attachSvc, sessID, home, _ := newParityWorkspaceAndAttach(t)
	ctx := context.Background()

	// Write a skill and reload from the local carrier.
	writeParitySkill(t, home, "parity-alpha", "first parity skill", "Alpha body")
	localRes, err := w.ReloadSkillsPrompt(ctx, sessID)
	if err != nil {
		t.Fatalf("local ReloadSkillsPrompt: %v", err)
	}
	if !localRes.PromptRebuilt || !slices.Contains(localRes.Added, "terva:parity-alpha") {
		t.Fatalf("local reload unexpected result: %+v", localRes)
	}

	// Write a second skill and reload over the wire from the attach carrier.
	writeParitySkill(t, home, "parity-beta", "second parity skill", "Beta body")
	attachRes, err := attachSvc.ReloadSkillsPrompt(ctx, sessID)
	if err != nil {
		t.Fatalf("attach ReloadSkillsPrompt: %v", err)
	}
	if !attachRes.PromptRebuilt || !slices.Contains(attachRes.Added, "terva:parity-beta") {
		t.Fatalf("attach reload unexpected result: %+v", attachRes)
	}

	// Both ListSkills and ReloadSkills must report identical catalogs.
	localList, err := w.ListSkills(ctx, sessID)
	if err != nil {
		t.Fatalf("local ListSkills: %v", err)
	}
	attachList, err := attachSvc.ListSkills(ctx, sessID)
	if err != nil {
		t.Fatalf("attach ListSkills: %v", err)
	}
	if !reflect.DeepEqual(localList, attachList) {
		t.Fatalf("ListSkills mismatch between local (%d) and attach (%d)", len(localList.Skills), len(attachList.Skills))
	}
	localReload, err := w.ReloadSkills(ctx, sessID)
	if err != nil {
		t.Fatalf("local ReloadSkills: %v", err)
	}
	attachReload, err := attachSvc.ReloadSkills(ctx, sessID)
	if err != nil {
		t.Fatalf("attach ReloadSkills: %v", err)
	}
	if !reflect.DeepEqual(localReload, attachReload) {
		t.Fatalf("ReloadSkills mismatch between local and attach")
	}
}

func TestLocalAndAttachParityLogTailAndExtensions(t *testing.T) {
	w, attachSvc, sessID, _, _ := newParityWorkspaceAndAttach(t)
	ctx := context.Background()

	// Seed an extension log file under $TERVA_HOME/logs/ext-demo.log.
	if err := os.MkdirAll(config.LogsPath(), 0o755); err != nil {
		t.Fatalf("mkdir logs: %v", err)
	}
	logFile := filepath.Join(config.LogsPath(), "ext-demo.log")
	if err := os.WriteFile(logFile, []byte("line one\nline two\n"), 0o644); err != nil {
		t.Fatalf("write log: %v", err)
	}

	localLog, err := w.ReadLogTail(ctx, ctrlproto.LogsTailParams{Kind: "ext", Name: "demo"})
	if err != nil {
		t.Fatalf("local ReadLogTail: %v", err)
	}
	attachLog, err := attachSvc.ReadLogTail(ctx, ctrlproto.LogsTailParams{Kind: "ext", Name: "demo"})
	if err != nil {
		t.Fatalf("attach ReadLogTail: %v", err)
	}
	wantLines := []string{"line one", "line two"}
	if !slices.Equal(localLog.Lines, wantLines) || !slices.Equal(attachLog.Lines, wantLines) {
		t.Fatalf("ReadLogTail mismatch: local=%v attach=%v want=%v", localLog.Lines, attachLog.Lines, wantLines)
	}

	wireCode := func(err error) string {
		var we *ctrlproto.Error
		if errors.As(err, &we) {
			return we.Code
		}
		return ""
	}

	// Bad kind returns CodeBadRequest on both local and attach.
	for _, tc := range []struct {
		name string
		ctrl ctrlproto.LogTailController
	}{
		{"local", w},
		{"attach", attachSvc},
	} {
		if _, err := tc.ctrl.ReadLogTail(ctx, ctrlproto.LogsTailParams{Kind: "bogus", Name: "demo"}); wireCode(err) != ctrlproto.CodeBadRequest {
			t.Errorf("%s ReadLogTail(bogus) err=%v, want CodeBadRequest", tc.name, err)
		}
	}

	// ExtensionsHostController returns identical CodeNotFound for unknown command on both.
	for _, tc := range []struct {
		name string
		ctrl ctrlproto.ExtensionsHostController
	}{
		{"local", w},
		{"attach", attachSvc},
	} {
		if _, err := tc.ctrl.InvokeExtensionCommand(ctx, sessID, ctrlproto.ExtInvokeParams{Name: "missing"}); wireCode(err) != ctrlproto.CodeNotFound {
			t.Errorf("%s InvokeExtensionCommand(missing) err=%v, want CodeNotFound", tc.name, err)
		}
	}
}

// TestInteractiveConfigHasNoHostCrutches pins that the local-only host crutches
// migrated onto ctrlproto do not creep back onto modes.InteractiveConfig.
func TestInteractiveConfigHasNoHostCrutches(t *testing.T) {
	forbidden := []string{
		"Sandbox",
		"Extensions",
		"SkillSnapshot",
		"ReloadSkills",
		"ReloadSkillsAndPrompt",
		"SkillCompletions",
		"ReadLogTail",
		"AuthStore",
	}
	rt := reflect.TypeOf(modes.InteractiveConfig{})
	for _, name := range forbidden {
		if _, exists := rt.FieldByName(name); exists {
			t.Errorf("modes.InteractiveConfig still carries removed host crutch %q", name)
		}
	}
}
