package workspace

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"terva.sh/terva/packages/agent/build"
	"terva.sh/terva/packages/agent/ctrlproto"
	"terva.sh/terva/packages/provider"
	"terva.sh/terva/packages/testsupport"
)

// A session that launched on a model without image input kept refusing image
// reads after a /model switch to a vision model. Resolve baked the verdict into
// the ReadTool once, and build.ApplyModelSwap never touched it, so read kept
// answering "pixels were NOT sent" until an unrelated rebuild re-resolved the
// tool set. The paste and tool-result paths looked the model up per turn and
// were already right; read was the one stale verdict.
//
// These tests call read the way the model would and assert on what comes back,
// not on the flag, so a fix that set the flag on an instance the agent no
// longer dispatches to would still fail here.

// visionSession opens a live session on deepseek-v4-pro, which the catalog
// marks as having no image input. deepseek-flash shares its endpoint and has
// image input, and claude-sonnet-4-5 is a cross-provider vision target, so one
// fixture covers both switch paths.
func visionSession(t *testing.T) (*Workspace, *wsSession, string) {
	t.Helper()
	t.Setenv("TERVA_HOME", testsupport.TempDir(t))
	t.Setenv("DEEPSEEK_API_KEY", "test-key")
	t.Setenv("ANTHROPIC_API_KEY", "test-key")

	cwd := testsupport.TempDir(t)
	png := filepath.Join(cwd, "pic.png")
	if err := os.WriteFile(png, []byte("\x89PNG\r\n\x1a\nfake-pixels"), 0o644); err != nil {
		t.Fatal(err)
	}

	w, err := NewWorkspace(build.Args{
		Provider: "deepseek", Model: "deepseek-v4-pro", CWD: cwd, NoExt: true, NoMCP: true,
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
	return w, s, png
}

// readReturnsImage runs the live read tool on path and reports whether the
// result carries an ImageBlock.
func readReturnsImage(t *testing.T, s *wsSession, path string) bool {
	t.Helper()
	tl, ok := s.agent.LookupTool("read")
	if !ok {
		t.Fatal("read is not in the agent's registry")
	}
	raw, _ := json.Marshal(map[string]any{"path": path})
	res, err := tl.Execute(context.Background(), raw, func(string) {})
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	for _, c := range res.Content {
		if _, ok := c.(provider.ImageBlock); ok {
			return true
		}
	}
	return false
}

func TestASwitchToAVisionModelLetsReadReturnImages(t *testing.T) {
	for _, tc := range []struct {
		name, provider, model string
	}{
		{"same endpoint", "deepseek", "deepseek-flash"},
		{"cross provider", "anthropic", swapTarget},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w, s, png := visionSession(t)
			if readReturnsImage(t, s, png) {
				t.Fatal("precondition: deepseek-v4-pro has no image input, so read must not return an image")
			}
			if err := w.switchModel(s, tc.provider, tc.model, false); err != nil {
				t.Fatalf("switchModel: %v", err)
			}
			if !readReturnsImage(t, s, png) {
				t.Errorf("after switching to %s/%s, read still refuses the image. The "+
					"verdict is the launch model's, not the one the session now runs", tc.provider, tc.model)
			}
		})
	}
}

// The reverse direction, so the fix re-derives the verdict rather than only
// ever turning it on. A vision-less model handed an image block drops it at the
// wire, and the model then sees nothing and is not told why.
func TestASwitchAwayFromAVisionModelStopsReadReturningImages(t *testing.T) {
	w, s, png := visionSession(t)
	if err := w.switchModel(s, "deepseek", "deepseek-flash", false); err != nil {
		t.Fatalf("switchModel: %v", err)
	}
	if !readReturnsImage(t, s, png) {
		t.Fatal("precondition: deepseek-flash has image input, so read must return an image")
	}
	if err := w.switchModel(s, "deepseek", "deepseek-v4-pro", false); err != nil {
		t.Fatalf("switchModel: %v", err)
	}
	if readReturnsImage(t, s, png) {
		t.Error("after switching back to deepseek-v4-pro, read still returns an image block the wire will drop")
	}
}
