package modes

// Scripted-key harness for Interactive (TUI plan Phase 0.2): runs the
// real Run() loop against a fake terminal, types bytes the way a user
// would, and asserts on the VT-emulated screen — the first tests that
// exercise interactive.go's event loop end-to-end.
//
// The harness is deliberately not-ready: cfg.Ready is false, the real
// "not logged in" startup state (the TUI holds no agent at all — plan
// 4.1). The login dialog that auto-opens is part of that contract and
// the tests script their way out of it with Esc.
//
// It is NOT carrier-less. Both production constructors of an Interactive
// (cli_ctrlproto.go, replay_mode.go) bind a Carrier, so a carrier-less
// harness would exercise a path that ships to nobody — which is exactly
// how the non-carrier transcript branch in buildChat survived long after
// its driver was deleted.

import (
	"context"
	"strings"
	"testing"
	"time"

	"terva.sh/terva/packages/agent/ctrlproto"
	"terva.sh/terva/packages/testsupport"
	"terva.sh/terva/packages/tui"
	"terva.sh/terva/packages/tui/tuitest"
)

type harness struct {
	t    *testing.T
	term *tuitest.FakeTerm
	i    *Interactive
	done chan error
	stop context.CancelFunc
	// clock times the steps of a next-step test, so a timeout reports which
	// earlier step used the budget. nil outside nextStepHarness.
	clock *stepClock
}

// startInteractive boots a real Interactive on a fake 80x24 terminal.
// mutate, if non-nil, adjusts the config before construction.
//
// The default config mirrors a production credential-less boot on the
// in-process carrier: a Carrier, a non-nil CarrierLogin (which is what
// marks the carrier login-capable), no CarrierSession, and not Ready. Both
// production constructors of an Interactive set a Carrier, so a
// carrier-less harness would exercise a path that ships to nobody.
// CarrierSession == "" parks runCarrierLoop before it ever subscribes,
// so the pump stays quiet for terminal-level tests.
func startInteractive(t *testing.T, mutate func(*InteractiveConfig)) *harness {
	t.Helper()
	// Pin host-environment detection so tests behave the same in any
	// terminal (or none).
	t.Setenv("TERM_PROGRAM", "")
	// Run() detects OSC 8 support from the environment and stores the
	// answer process-wide. Pin it off and put the previous value back:
	// without this, running the suite from inside kitty or Ghostty would
	// leave hyperlinks on for every test that follows in this binary.
	t.Setenv("TERVA_HYPERLINKS", "off")
	prevHyperlinks := tui.HyperlinksEnabled()
	t.Cleanup(func() { tui.SetHyperlinks(prevHyperlinks) })
	// Same treatment for OSC 9;4 progress, and for the same reason: Run()
	// stores the sniff process-wide, so an unpinned harness would leak the
	// host terminal's answer into every later test in this binary. Tests that
	// want the sequences turn them on themselves.
	t.Setenv("TERVA_PROGRESS", "off")
	prevProgress := tui.ProgressEnabled()
	t.Cleanup(func() { tui.SetProgress(prevProgress) })
	noImages := false
	term := tuitest.NewFakeTerm(80, 24)
	cfg := InteractiveConfig{
		Terminal:            term,
		Theme:               tui.Dark,
		Model:               "test-model",
		Provider:            "test",
		CWD:                 testsupport.TempDir(t),
		TervaHome:           testsupport.TempDir(t),
		Version:             "v0.0.0-test",
		PersonaName:         "Mieli",
		PersonaPhonetic:     "MYEH-lee",
		InlineImagesEnabled: &noImages,
		Carrier:             newFakeCarrier(),
		CarrierLogin: func(current string) (ctrlproto.SessionInfo, error) {
			return ctrlproto.SessionInfo{ID: current}, nil
		},
	}
	if mutate != nil {
		mutate(&cfg)
	}
	i := NewInteractive(cfg)
	ctx, cancel := context.WithCancel(context.Background())
	h := &harness{t: t, term: term, i: i, done: make(chan error, 1), stop: cancel}
	go func() { h.done <- i.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		term.CloseInput()
		select {
		case <-h.done:
		case <-time.After(5 * time.Second):
			t.Error("Interactive.Run did not exit after context cancel")
		}
	})
	return h
}

// waitScreen polls the emulated screen until pred is satisfied,
// failing the test with a full screen dump on timeout. The TUI paints
// asynchronously (throttled redraws, 120ms animation ticks), so
// screen assertions must wait rather than read immediately.
func (h *harness) waitScreen(desc string, pred func(*tuitest.Screen) bool) {
	h.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if pred(h.term.Screen()) {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	h.t.Fatalf("timed out waiting for %s; screen:\n%s", desc, h.term.Screen().Text())
}

func (h *harness) waitText(snippet string) {
	h.t.Helper()
	h.waitScreen("screen to contain "+snippet, func(s *tuitest.Screen) bool {
		return strings.Contains(s.Text(), snippet)
	})
}

func (h *harness) waitGone(snippet string) {
	h.t.Helper()
	h.waitScreen("screen to no longer contain "+snippet, func(s *tuitest.Screen) bool {
		return !strings.Contains(s.Text(), snippet)
	})
}

// pressUntil types seq repeatedly until pred holds, and returns how many
// presses it took.
//
// It exists so a test can assert that a key MOVES something without asserting
// how far — the distance is usually a function of how many entries a catalog
// happens to hold, and pinning it turns every added command into a failure of
// a test that is about key routing.
func (h *harness) pressUntil(desc, seq string, max int, pred func(*tuitest.Screen) bool) int {
	h.t.Helper()
	for n := 1; n <= max; n++ {
		h.term.Type(seq)
		deadline := time.Now().Add(500 * time.Millisecond)
		for time.Now().Before(deadline) {
			if pred(h.term.Screen()) {
				return n
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
	h.t.Fatalf("timed out waiting for %s after %d presses; screen:\n%s", desc, max, h.term.Screen().Text())
	return 0
}

// waitExit blocks until Run has returned, so a test can assert on the
// terminal state teardown left behind rather than on a half-written exit.
// The result goes back on the channel: t.Cleanup receives from it too, and
// draining it here would strand the cleanup on an empty channel.
func (h *harness) waitExit() {
	h.t.Helper()
	select {
	case err := <-h.done:
		h.done <- err
	case <-time.After(5 * time.Second):
		h.t.Fatal("Interactive.Run did not exit")
	}
}

// dismissLoginDialog scripts past the auto-opened login dialog that
// every agent-less startup shows.
func (h *harness) dismissLoginDialog() {
	h.t.Helper()
	h.waitText("── login")
	h.term.Type("\x1b") // Esc
	h.waitGone("── login")
}

func TestInteractiveStartupShowsWelcomeAndLogin(t *testing.T) {
	h := startInteractive(t, nil)
	h.waitText("i'm Mieli")
	h.waitText("── login")
	// Not logged in: the status line must say so.
	h.waitText("not logged in")
}

func TestInteractiveTypingEchoesInEditor(t *testing.T) {
	h := startInteractive(t, nil)
	h.dismissLoginDialog()
	h.term.Type("hello tui harness")
	h.waitText("hello tui harness")

	// Esc clears the draft.
	h.term.Type("\x1b")
	h.waitGone("hello tui harness")
}

func TestInteractiveSlashSuggestPopup(t *testing.T) {
	h := startInteractive(t, nil)
	h.dismissLoginDialog()
	h.term.Type("/mod")
	// The suggest popup filters the catalog down to /model.
	h.waitText("/model")
	// Tab completes the highlighted command into the editor.
	h.term.Type("\t")
	h.waitText("/model")
	// Esc-clearing the editor must also drop the popup's source text.
	h.term.Type("\x1b")
	h.waitGone("/model")
}

// TestInteractiveSlashPopupPagination: PageDown must page the open
// slash popup instead of scrolling the chat (the global scroll
// binding used to shadow the popup's pagination entirely).
func TestInteractiveSlashPopupPagination(t *testing.T) {
	h := startInteractive(t, nil)
	h.dismissLoginDialog()
	h.term.Type("/")
	h.waitText("/new") // page 1 (session group, top of the catalog)
	// Page down until the window has travelled past the session and context
	// groups into model & account. How MANY steps that takes is deliberately
	// not asserted: it is a function of how many commands the catalog holds,
	// so pinning it made adding any slash command fail a test that is about
	// PageDown reaching the popup at all.
	steps := h.pressUntil("the popup to page into model & account", "\x1b[6~", 16, func(s *tuitest.Screen) bool {
		return strings.Contains(s.Text(), "/model")
	})
	h.waitGone("/new")
	for range steps { // PageUp back over the same distance
		h.term.Type("\x1b[5~")
	}
	h.waitText("/new")
	h.term.Type("\x1b") // Esc closes the popup and clears the editor
	h.waitGone("/new")
}

func TestInteractiveHelpBlock(t *testing.T) {
	h := startInteractive(t, nil)
	h.dismissLoginDialog()
	h.term.Type("/help\r")
	// The help block is taller than the 24-row screen; its header
	// scrolls off the top, so assert on rows near its bottom.
	h.waitText("pgup / pgdn")
	h.waitText("expand / collapse long tool results")
	// Esc dismisses the help block.
	h.term.Type("\x1b")
	h.waitGone("pgup / pgdn")
}

// TestInteractiveDialogRegistryRoundTrip drives two dialogs through
// the overlay registry end-to-end: slash command opens, registry
// renders, registry-level Ctrl+C closes.
func TestInteractiveDialogRegistryRoundTrip(t *testing.T) {
	h := startInteractive(t, nil)
	h.dismissLoginDialog()

	h.term.Type("/model\r")
	h.waitText("── model")
	h.term.Type("\x03") // Ctrl+C closes via the entry's ctrlC hook
	h.waitGone("── model")

	// Settings is two-level: the category picker, then one category's
	// items. Esc unwinds a level rather than closing, and the registry's
	// Ctrl+C still closes from anywhere in the stack.
	h.term.Type("/settings\r")
	h.waitText("── settings")
	h.waitText("other settings") // a category row; the items are one level down
	// The status-line category is nine toggles with descriptions, so it
	// still outruns a 24-row screen: the window keeps the cursor item
	// visible and advertises the clipped remainder.
	h.term.Type("\r")
	h.waitText("status: ")
	h.waitText("more below")
	h.term.Type("\x1b") // Esc goes back to the picker, it does not close
	h.waitText("other settings")
	// Down one category and in: the daemon surface's rows, with the
	// TUI-local theme picker standing in for the wire's theme row.
	h.term.Type("\x1b[B\r")
	h.waitText("Approval mode")
	h.waitText("color theme")
	h.term.Type("\x03")
	h.waitGone("── settings")
}

// TestInteractiveSlashAliasDispatch submits "/tg" — an alias, and not
// a prefix of any catalog name, so the popup can't intercept it and
// the editor submit path must resolve it. Before the slash registry,
// aliases were rejected there as unknown commands.
func TestInteractiveSlashAliasDispatch(t *testing.T) {
	h := startInteractive(t, nil)
	h.dismissLoginDialog()
	h.term.Type("/tg\r")
	// /connect runs and reports connector state (exact copy depends
	// on compiled-in connectors); the old bug surfaced "unknown
	// command" instead.
	h.waitScreen("connector status (not an unknown-command error)", func(s *tuitest.Screen) bool {
		txt := s.Text()
		if strings.Contains(txt, "unknown command") {
			return false
		}
		return strings.Contains(txt, "not configured") ||
			strings.Contains(txt, "no chat connectors")
	})
}

// TestInteractiveCtrlLRepaints drives the "repaint" keymap binding:
// Ctrl+L must clear and replay the full frame with the draft intact.
func TestInteractiveCtrlLRepaints(t *testing.T) {
	h := startInteractive(t, nil)
	h.dismissLoginDialog()
	h.term.Type("draft survives repaint")
	h.waitText("draft survives repaint")
	h.term.Type("\x0c") // Ctrl+L
	h.waitText("draft survives repaint")
	h.waitText("i'm Mieli")
}

func TestInteractiveCtrlDExitsCleanly(t *testing.T) {
	h := startInteractive(t, nil)
	h.dismissLoginDialog()
	h.waitText("i'm Mieli")
	// The status bar (provider/model line of the bottom band) is on
	// screen while running.
	h.waitText("(test) test-model")
	h.term.Type("\x04") // Ctrl+D on an empty editor quits
	var runErr error
	select {
	case runErr = <-h.done:
		// Re-feed immediately so the cleanup's wait finds it even if
		// an assertion below fails.
		h.done <- runErr
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not exit after Ctrl+D")
	}
	if runErr != nil {
		t.Fatalf("Run returned %v, want nil", runErr)
	}
	// Exit must tear down the live band (TeardownLog): the transcript
	// (welcome banner, status notes) stays, the input/status chrome
	// does not.
	txt := h.term.Screen().Text()
	if !strings.Contains(txt, "i'm Mieli") {
		t.Fatalf("transcript should survive teardown; screen:\n%s", txt)
	}
	if strings.Contains(txt, "(test) test-model") {
		t.Fatalf("status band survived teardown; screen:\n%s", txt)
	}
}

func TestInteractiveResizeRepaints(t *testing.T) {
	h := startInteractive(t, nil)
	h.dismissLoginDialog()
	h.term.Type("resize draft")
	h.waitText("resize draft")
	h.term.Resize(60, 16)
	// After SIGWINCH the frame repaints at the new size with the
	// draft intact.
	h.waitText("resize draft")
	h.waitText("i'm Mieli")
}

// A terminal multiplexer (dtach/abduco/screen) re-sends SIGWINCH on reattach,
// but at the SAME size, and it does not restore the screen it cleared — the
// program has to repaint itself. terva's resize path no-ops on an unchanged
// size, so without the same-size force-repaint the reattached terminal would
// stay blank until the next keypress.
//
// Simulate a reattach: blank the emulated screen out-of-band (as a mux does on
// attach), which terva's renderer knows nothing about — its frame cache still
// believes the old frame is displayed. Then fire a same-size SIGWINCH. Only a
// cache-resetting repaint brings the frame back: a plain redraw diffs against
// the stale cache and emits nothing, and so does every background timer redraw,
// which is what makes this assertion immune to spurious repaints.
func TestInteractiveReattachRepaints(t *testing.T) {
	h := startInteractive(t, nil)
	h.dismissLoginDialog()
	h.term.Type("reattach marker")
	h.waitText("reattach marker")

	// Clear the emulator directly (screen + scrollback + home), bypassing
	// terva — exactly what a multiplexer leaves behind on reattach.
	_, _ = h.term.Screen().Write([]byte("\x1b[3J\x1b[2J\x1b[H"))
	h.waitGone("reattach marker")

	// The reattach signal: a SIGWINCH at the unchanged size.
	h.term.Resize(80, 24)
	h.waitText("reattach marker")
}

// TestInteractiveResizeWhileTypingStress interleaves resize callbacks
// (which run on the signal-handler goroutine in production) with
// typing on the main loop. Under -race this pins the invariant that
// every Renderer access is serialized on i.mu — the harness caught a
// real Resize-vs-DrawLog data race here when it was first written.
func TestInteractiveResizeWhileTypingStress(t *testing.T) {
	h := startInteractive(t, nil)
	h.dismissLoginDialog()
	sizes := [][2]int{{60, 16}, {100, 30}, {80, 24}, {72, 20}}
	for round := range 12 {
		h.term.Type("xyzzy")
		s := sizes[round%len(sizes)]
		h.term.Resize(s[0], s[1])
		h.term.Type("\x1b") // clear the draft again
	}
	h.waitText("i'm Mieli")
}
