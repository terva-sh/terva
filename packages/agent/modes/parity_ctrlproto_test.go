package modes

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"terva.sh/terva/packages/agent/ctrlproto"
	"terva.sh/terva/packages/agent/ctrlproto/ctrlclient"
	"terva.sh/terva/packages/agent/modes/dialogs"
	"terva.sh/terva/packages/tui"
)

type modesParityPipe struct {
	in   <-chan ctrlproto.Frame
	out  chan<- ctrlproto.Frame
	done chan struct{}
	once *sync.Once
}

func newModesParityPipe() (client, server ctrlproto.FrameConn) {
	a2b := make(chan ctrlproto.Frame, 64)
	b2a := make(chan ctrlproto.Frame, 64)
	done := make(chan struct{})
	once := &sync.Once{}
	return &modesParityPipe{in: b2a, out: a2b, done: done, once: once},
		&modesParityPipe{in: a2b, out: b2a, done: done, once: once}
}

func (p *modesParityPipe) ReadFrame(ctx context.Context) (ctrlproto.Frame, error) {
	select {
	case f := <-p.in:
		return f, nil
	case <-p.done:
		return ctrlproto.Frame{}, errors.New("pipe closed")
	case <-ctx.Done():
		return ctrlproto.Frame{}, ctx.Err()
	}
}

func (p *modesParityPipe) WriteFrame(ctx context.Context, f ctrlproto.Frame) error {
	select {
	case p.out <- f:
		return nil
	case <-p.done:
		return errors.New("pipe closed")
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (p *modesParityPipe) Close() error {
	p.once.Do(func() { close(p.done) })
	return nil
}

// parityStubService implements WorkspaceService plus the four new ctrlproto
// controllers so both local TUI (direct) and attach TUI (via ctrlclient over
// ServeConn) can be driven identically through runSlash.
type parityStubService struct {
	*fakeCarrier
	mu     sync.Mutex
	jailed bool
	cwd    string
	roots  []string
	skills []ctrlproto.SkillEntry
	logs   map[string][]string
}

func (s *parityStubService) Subscribe(ctx context.Context, _ string) (<-chan ctrlproto.Event, error) {
	ch := make(chan ctrlproto.Event)
	go func() {
		<-ctx.Done()
		close(ch)
	}()
	return ch, nil
}

func (s *parityStubService) Jail(_ context.Context, _ ctrlproto.SandboxJailParams) (ctrlproto.SandboxJailResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.jailed = true
	return ctrlproto.SandboxJailResult{Jailed: true, CWD: s.cwd, Roots: append([]string(nil), s.roots...)}, nil
}

func (s *parityStubService) Unjail(_ context.Context, _ ctrlproto.SandboxUnjailParams) (ctrlproto.SandboxUnjailResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.jailed = false
	return ctrlproto.SandboxUnjailResult{Jailed: false, CWD: s.cwd}, nil
}

func (s *parityStubService) ListSkills(_ context.Context, _ string) (ctrlproto.SkillsListResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return ctrlproto.SkillsListResult{Skills: append([]ctrlproto.SkillEntry(nil), s.skills...)}, nil
}

func (s *parityStubService) ReloadSkills(_ context.Context, _ string) (ctrlproto.SkillsReloadResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return ctrlproto.SkillsReloadResult{Skills: append([]ctrlproto.SkillEntry(nil), s.skills...)}, nil
}

func (s *parityStubService) ReloadSkillsPrompt(_ context.Context, _ string) (ctrlproto.SkillsReloadPromptResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return ctrlproto.SkillsReloadPromptResult{
		Available:     len(s.skills),
		Added:         []string{"terva:demo-skill"},
		PromptRebuilt: true,
	}, nil
}

func (s *parityStubService) ReadLogTail(_ context.Context, p ctrlproto.LogsTailParams) (ctrlproto.LogsTailResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return ctrlproto.LogsTailResult{Lines: append([]string(nil), s.logs[p.Kind+":"+p.Name]...)}, nil
}

type ctrlclientCarrier struct {
	*ctrlclient.Service
}

func (c ctrlclientCarrier) SubscribeReliable(ctx context.Context, sess string) (<-chan ctrlproto.Event, error) {
	return c.Service.Subscribe(ctx, sess)
}

func TestInteractiveSlashParityLocalVsAttach(t *testing.T) {
	stub := &parityStubService{
		fakeCarrier: newFakeCarrier(),
		jailed:      true,
		cwd:         "/workspace",
		roots:       []string{"/workspace"},
		skills: []ctrlproto.SkillEntry{
			{Name: "demo-skill", Namespace: "terva", Description: "Demo skill", Source: "user"},
		},
		logs: map[string][]string{
			"ext:demo": {"first log line", "second log line"},
		},
	}

	c, err := ctrlclient.New(ctrlclient.Options{
		Backoff: 10 * time.Millisecond,
		Dial: func(ctx context.Context) (ctrlproto.FrameConn, error) {
			cc, sc := newModesParityPipe()
			go func() {
				_, _ = ctrlproto.ServeConn(ctx, sc, stub, ctrlproto.ServerHello("test-daemon", "test"))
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

	newTUI := func(carrier Carrier) *Interactive {
		iv := newCtrlprotoTestInteractive()
		iv.cfg.Carrier = carrier
		iv.cfg.CarrierSession = "sess-1"
		iv.cfg.CWD = "/workspace"
		iv.cfg.Theme = tui.Dark
		iv.dialog = dialogs.NewLoginDialog()
		iv.skillsDialog = dialogs.NewSkillsDialog()
		iv.logDialog = dialogs.NewLogDialog()
		return iv
	}

	cases := []struct {
		name    string
		carrier Carrier
	}{
		{name: "local", carrier: stub},
		{name: "attach", carrier: ctrlclientCarrier{Service: c.Service()}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			iv := newTUI(tc.carrier)

			// /unjail
			iv.runSlash(ctx, "/unjail")
			if iv.statusErr != "" || !strings.Contains(iv.statusOK, "unjailed") {
				t.Fatalf("/unjail unexpected status: ok=%q err=%q", iv.statusOK, iv.statusErr)
			}
			if iv.carrierJailed {
				t.Fatalf("/unjail left carrierJailed=true")
			}

			// /jail
			iv.runSlash(ctx, "/jail")
			if iv.statusErr != "" || !strings.Contains(iv.statusOK, "jailed to /workspace") {
				t.Fatalf("/jail unexpected status: ok=%q err=%q", iv.statusOK, iv.statusErr)
			}
			if !iv.carrierJailed {
				t.Fatalf("/jail left carrierJailed=false")
			}

			// /reload-skills
			iv.runSlash(ctx, "/reload-skills")
			if iv.statusErr != "" || !strings.Contains(iv.statusOK, "demo-skill") || !strings.Contains(iv.statusOK, "uncached") {
				t.Fatalf("/reload-skills unexpected status: ok=%q err=%q", iv.statusOK, iv.statusErr)
			}

			// /skills picker + reload key
			iv.openSkillsDialog()
			if !iv.skillsDialog.Active() {
				t.Fatal("/skills dialog did not open")
			}
			iv.reloadSkillsDialog()
			if iv.statusErr != "" || !strings.Contains(iv.statusOK, "skills reloaded") {
				t.Fatalf("reloadSkillsDialog unexpected status: ok=%q err=%q", iv.statusOK, iv.statusErr)
			}

			// Log viewer over LogTailController
			iv.openLogDialog("ext", "demo")
			if !iv.logDialog.Active() {
				t.Fatal("openLogDialog did not open log dialog")
			}
		})
	}
}

type failingPersistSandboxService struct {
	*fakeCarrier
	mu     sync.Mutex
	jailed bool
	roots  []string
}

func (s *failingPersistSandboxService) Jail(_ context.Context, _ ctrlproto.SandboxJailParams) (ctrlproto.SandboxJailResult, error) {
	s.mu.Lock()
	s.jailed = true
	s.mu.Unlock()
	return ctrlproto.SandboxJailResult{}, errors.New("persist unjailed.json failed")
}

func (s *failingPersistSandboxService) Unjail(_ context.Context, _ ctrlproto.SandboxUnjailParams) (ctrlproto.SandboxUnjailResult, error) {
	s.mu.Lock()
	s.jailed = false
	s.mu.Unlock()
	return ctrlproto.SandboxUnjailResult{}, errors.New("persist unjailed.json failed")
}

func (s *failingPersistSandboxService) Surface(_ context.Context, _, id string) (ctrlproto.Surface, error) {
	if id == "permissions" {
		s.mu.Lock()
		jailed := s.jailed
		var roots []string
		if jailed {
			roots = append([]string(nil), s.roots...)
		}
		s.mu.Unlock()
		return ctrlproto.Surface{
			ID:   "permissions",
			Kind: "permissions",
			Permissions: &ctrlproto.PermissionsView{
				Jailed:        jailed,
				WritableRoots: roots,
			},
		}, nil
	}
	return ctrlproto.Surface{}, errors.New("not found")
}

// TestInteractiveSlashSandboxSyncsMirrorOnError verifies that when /jail or
// /unjail returns a persistence error after toggling the daemon's live sandbox,
// the TUI refreshes its local mirror from the permissions surface so local
// shell-escape confinement matches the daemon.
func TestInteractiveSlashSandboxSyncsMirrorOnError(t *testing.T) {
	stub := &failingPersistSandboxService{
		fakeCarrier: newFakeCarrier(),
		jailed:      true,
		roots:       []string{"/workspace"},
	}
	iv := newCtrlprotoTestInteractive()
	iv.cfg.Carrier = stub
	iv.cfg.CarrierSession = "sess-1"
	iv.cfg.CWD = "/workspace"
	iv.cfg.Theme = tui.Dark
	iv.carrierJailed = true
	iv.carrierSandboxRoots = []string{"/workspace"}

	iv.runSlash(context.Background(), "/unjail always")
	if iv.statusErr == "" {
		t.Fatal("/unjail always expected statusErr on persistence failure")
	}
	if iv.carrierJailed {
		t.Fatal("/unjail always left carrierJailed=true after daemon unlocked sandbox")
	}

	iv.statusErr = ""
	iv.runSlash(context.Background(), "/jail always")
	if iv.statusErr == "" {
		t.Fatal("/jail always expected statusErr on persistence failure")
	}
	if !iv.carrierJailed || len(iv.carrierSandboxRoots) != 1 || iv.carrierSandboxRoots[0] != "/workspace" {
		t.Fatalf("/jail always left stale mirror: jailed=%v roots=%v", iv.carrierJailed, iv.carrierSandboxRoots)
	}
}

type orderedPanelCarrier struct {
	*fakeCarrier
	mu            sync.Mutex
	inFlight      int
	maxConcurrent int
	seen          []string
	firstStarted  chan struct{}
	releaseFirst  chan struct{}
	done          chan struct{}
	wantCount     int
}

func (c *orderedPanelCarrier) SurfaceAction(_ context.Context, _, _, action string, args map[string]string) error {
	c.mu.Lock()
	c.inFlight++
	if c.inFlight > c.maxConcurrent {
		c.maxConcurrent = c.inFlight
	}
	entry := action
	if action == "key" {
		entry = "key:" + args["key"] + ":" + args["text"]
	}
	isFirst := len(c.seen) == 0
	c.seen = append(c.seen, entry)
	c.mu.Unlock()

	if isFirst {
		close(c.firstStarted)
		<-c.releaseFirst
	}

	c.mu.Lock()
	c.inFlight--
	done := len(c.seen) == c.wantCount
	c.mu.Unlock()
	if done {
		close(c.done)
	}
	return nil
}

// TestExtPanelActionsSerializeKeysAndClose verifies that rapid extension-panel
// keystrokes followed by Esc (closeExtPanel) are delivered strictly in FIFO
// order with no concurrent SurfaceAction overlap.
func TestExtPanelActionsSerializeKeysAndClose(t *testing.T) {
	carrier := &orderedPanelCarrier{
		fakeCarrier:  newFakeCarrier(),
		firstStarted: make(chan struct{}),
		releaseFirst: make(chan struct{}),
		done:         make(chan struct{}),
		wantCount:    4,
	}
	iv := NewInteractive(InteractiveConfig{
		Carrier:        carrier,
		CarrierSession: "sess-1",
		Theme:          tui.Dark,
	})
	iv.extPanel.Open("demo", "main", "Demo", nil, "")
	iv.carrierPanelSurface = "ext:demo:main"

	// Send first key and wait until it is actively inside SurfaceAction, then
	// queue two more keys and Esc (close) while the first is blocked.
	if handled, _ := iv.dispatchOverlayKey(tui.Key{Kind: tui.KeyRune, Rune: 'a'}); !handled {
		t.Fatal("first panel key was not handled by extension panel overlay")
	}
	select {
	case <-carrier.firstStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for first panel key action to start")
	}

	iv.dispatchOverlayKey(tui.Key{Kind: tui.KeyRune, Rune: 'b'})
	iv.dispatchOverlayKey(tui.Key{Kind: tui.KeyRune, Rune: 'c'})
	iv.dispatchOverlayKey(tui.Key{Kind: tui.KeyEsc})

	close(carrier.releaseFirst)
	select {
	case <-carrier.done:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for serialized panel actions to finish")
	}

	carrier.mu.Lock()
	defer carrier.mu.Unlock()
	if carrier.maxConcurrent != 1 {
		t.Fatalf("max concurrent SurfaceAction calls = %d, want 1", carrier.maxConcurrent)
	}
	want := []string{"key:rune:a", "key:rune:b", "key:rune:c", "close"}
	if len(carrier.seen) != len(want) {
		t.Fatalf("seen = %v, want %v", carrier.seen, want)
	}
	for idx := range want {
		if carrier.seen[idx] != want[idx] {
			t.Fatalf("seen[%d] = %q, want %q (all=%v)", idx, carrier.seen[idx], want[idx], carrier.seen)
		}
	}
}

type delayedPermCarrier struct {
	*fakeCarrier
	mu            sync.Mutex
	calls         int
	firstStarted  chan struct{}
	releaseFirst  chan struct{}
	secondStarted chan struct{}
}

func (c *delayedPermCarrier) Jail(_ context.Context, _ ctrlproto.SandboxJailParams) (ctrlproto.SandboxJailResult, error) {
	return ctrlproto.SandboxJailResult{
		Jailed: true,
		CWD:    "/workspace",
		Roots:  []string{"/workspace"},
	}, nil
}

func (c *delayedPermCarrier) Unjail(_ context.Context, _ ctrlproto.SandboxUnjailParams) (ctrlproto.SandboxUnjailResult, error) {
	return ctrlproto.SandboxUnjailResult{
		Jailed: false,
		CWD:    "/workspace",
	}, nil
}

func (c *delayedPermCarrier) Surface(_ context.Context, _, id string) (ctrlproto.Surface, error) {
	if id != "permissions" {
		return ctrlproto.Surface{}, errors.New("not found")
	}
	c.mu.Lock()
	c.calls++
	n := c.calls
	c.mu.Unlock()

	if n == 1 {
		close(c.firstStarted)
		<-c.releaseFirst
		return ctrlproto.Surface{
			ID:          "permissions",
			Kind:        "permissions",
			Permissions: &ctrlproto.PermissionsView{Jailed: false},
		}, nil
	}
	if c.secondStarted != nil && n == 2 {
		close(c.secondStarted)
	}
	return ctrlproto.Surface{
		ID:   "permissions",
		Kind: "permissions",
		Permissions: &ctrlproto.PermissionsView{
			Jailed:        true,
			WritableRoots: []string{"/workspace"},
		},
	}, nil
}

// TestStalePermissionsRefreshDoesNotUndoNewerJail verifies that a pre-mutation
// async permissions fetch returning Jailed=false after /jail succeeds (or
// after a newer refresh succeeds) is discarded instead of disabling local
// shell-escape confinement.
func TestStalePermissionsRefreshDoesNotUndoNewerJail(t *testing.T) {
	t.Run("delayed_fetch_vs_slash_jail", func(t *testing.T) {
		carrier := &delayedPermCarrier{
			fakeCarrier:  newFakeCarrier(),
			firstStarted: make(chan struct{}),
			releaseFirst: make(chan struct{}),
		}
		iv := newCtrlprotoTestInteractive()
		iv.cfg.Carrier = carrier
		iv.cfg.CarrierSession = "sess-1"
		iv.cfg.CWD = "/workspace"
		iv.cfg.Theme = tui.Dark

		staleDone := make(chan struct{})
		go func() {
			iv.refreshCarrierPermissions()
			close(staleDone)
		}()
		select {
		case <-carrier.firstStarted:
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for stale permissions fetch to start")
		}

		// User runs /jail while the older permissions fetch is still in flight.
		iv.runSlash(context.Background(), "/jail")
		if iv.statusErr != "" {
			t.Fatalf("/jail failed: %s", iv.statusErr)
		}

		// Release the stale Jailed=false response and wait for it to finish.
		close(carrier.releaseFirst)
		select {
		case <-staleDone:
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for stale permissions fetch to complete")
		}

		iv.mu.Lock()
		jailed := iv.carrierJailed
		roots := append([]string(nil), iv.carrierSandboxRoots...)
		iv.mu.Unlock()
		if !jailed || len(roots) != 1 || roots[0] != "/workspace" {
			t.Fatalf("stale permissions fetch overwrote /jail mirror: jailed=%v roots=%v", jailed, roots)
		}
	})

	t.Run("out_of_order_concurrent_refreshes", func(t *testing.T) {
		carrier := &delayedPermCarrier{
			fakeCarrier:   newFakeCarrier(),
			firstStarted:  make(chan struct{}),
			releaseFirst:  make(chan struct{}),
			secondStarted: make(chan struct{}),
		}
		iv := newCtrlprotoTestInteractive()
		iv.cfg.Carrier = carrier
		iv.cfg.CarrierSession = "sess-1"

		firstDone := make(chan struct{})
		go func() {
			iv.refreshCarrierPermissions()
			close(firstDone)
		}()
		select {
		case <-carrier.firstStarted:
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for first refresh to start")
		}

		// Second refresh runs and installs Jailed=true while the first is stuck.
		iv.refreshCarrierPermissions()
		select {
		case <-carrier.secondStarted:
		case <-time.After(2 * time.Second):
			t.Fatal("second refresh did not execute")
		}

		// Now let the older Jailed=false refresh finish.
		close(carrier.releaseFirst)
		select {
		case <-firstDone:
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for first refresh to complete")
		}

		iv.mu.Lock()
		jailed := iv.carrierJailed
		roots := append([]string(nil), iv.carrierSandboxRoots...)
		iv.mu.Unlock()
		if !jailed || len(roots) != 1 || roots[0] != "/workspace" {
			t.Fatalf("older refresh overwrote newer refresh: jailed=%v roots=%v", jailed, roots)
		}
	})
}

type sessionScopedCacheCarrier struct {
	*fakeCarrier
	releaseA   chan struct{}
	aCmdsStart chan struct{}
	aStatStart chan struct{}
	aSkStart   chan struct{}
}

func (c *sessionScopedCacheCarrier) Surface(_ context.Context, sess, id string) (ctrlproto.Surface, error) {
	switch id {
	case "commands":
		if sess == "sess-A" {
			close(c.aCmdsStart)
			<-c.releaseA
			return ctrlproto.Surface{
				ID:       "commands",
				Kind:     "commands",
				Commands: &ctrlproto.CommandsView{Commands: []ctrlproto.CommandEntry{{Name: "cmd-a", Ext: "ext-a"}}},
			}, nil
		}
		return ctrlproto.Surface{
			ID:       "commands",
			Kind:     "commands",
			Commands: &ctrlproto.CommandsView{Commands: []ctrlproto.CommandEntry{{Name: "cmd-b", Ext: "ext-b"}}},
		}, nil
	case "status":
		if sess == "sess-A" {
			close(c.aStatStart)
			<-c.releaseA
			return ctrlproto.Surface{
				ID:    "status",
				Kind:  "panel",
				Panel: &ctrlproto.PanelView{Lines: []string{"status-a"}},
			}, nil
		}
		return ctrlproto.Surface{
			ID:    "status",
			Kind:  "panel",
			Panel: &ctrlproto.PanelView{Lines: []string{"status-b"}},
		}, nil
	}
	return ctrlproto.Surface{}, errors.New("not found")
}

func (c *sessionScopedCacheCarrier) ListSkills(_ context.Context, sess string) (ctrlproto.SkillsListResult, error) {
	if sess == "sess-A" {
		close(c.aSkStart)
		<-c.releaseA
		return ctrlproto.SkillsListResult{
			Skills: []ctrlproto.SkillEntry{{Name: "skill-a", Namespace: "terva", Description: "A", Source: "user"}},
		}, nil
	}
	return ctrlproto.SkillsListResult{
		Skills: []ctrlproto.SkillEntry{{Name: "skill-b", Namespace: "terva", Description: "B", Source: "user"}},
	}, nil
}

func (c *sessionScopedCacheCarrier) ReloadSkills(ctx context.Context, sess string) (ctrlproto.SkillsReloadResult, error) {
	res, err := c.ListSkills(ctx, sess)
	return ctrlproto.SkillsReloadResult{Skills: res.Skills}, err
}

func (c *sessionScopedCacheCarrier) ReloadSkillsPrompt(_ context.Context, _ string) (ctrlproto.SkillsReloadPromptResult, error) {
	return ctrlproto.SkillsReloadPromptResult{}, nil
}

// TestSessionSwitchRejectsStaleCacheRefreshes verifies that delayed command,
// status, and skill refreshes started for session A are discarded when they
// complete after switching to session B and populating B's caches.
func TestSessionSwitchRejectsStaleCacheRefreshes(t *testing.T) {
	carrier := &sessionScopedCacheCarrier{
		fakeCarrier: newFakeCarrier(),
		releaseA:    make(chan struct{}),
		aCmdsStart:  make(chan struct{}),
		aStatStart:  make(chan struct{}),
		aSkStart:    make(chan struct{}),
	}
	iv := NewInteractive(InteractiveConfig{
		Carrier:        carrier,
		CarrierSession: "sess-A",
		Theme:          tui.Dark,
	})

	var wg sync.WaitGroup
	wg.Add(3)
	go func() { defer wg.Done(); iv.refreshCarrierCommands() }()
	go func() { defer wg.Done(); iv.refreshCarrierStatusSegments() }()
	go func() { defer wg.Done(); iv.refreshCarrierSkills() }()

	for name, ch := range map[string]chan struct{}{
		"commands": carrier.aCmdsStart,
		"status":   carrier.aStatStart,
		"skills":   carrier.aSkStart,
	} {
		select {
		case <-ch:
		case <-time.After(2 * time.Second):
			t.Fatalf("timed out waiting for sess-A %s refresh to start", name)
		}
	}

	// Switch to session B and refresh all three caches synchronously for B.
	if err := iv.SwitchCarrierSession("sess-B"); err != nil {
		t.Fatalf("SwitchCarrierSession(sess-B): %v", err)
	}
	iv.refreshCarrierCommands()
	iv.refreshCarrierStatusSegments()
	iv.refreshCarrierSkills()

	// Now unblock session A's delayed responses and wait for all three to exit.
	close(carrier.releaseA)
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for sess-A refreshes to finish")
	}

	cmds := iv.carrierCommandsSnapshot()
	if len(cmds) != 1 || cmds[0].Name != "cmd-b" {
		t.Fatalf("carrierCommands overwritten by stale sess-A refresh: %+v", cmds)
	}
	segs := iv.extStatusSegments()
	if len(segs) != 1 || segs[0] != "status-b" {
		t.Fatalf("carrierStatusSegments overwritten by stale sess-A refresh: %+v", segs)
	}
	sk := iv.carrierSkillCompletionsSnapshot()
	if len(sk) != 1 || !strings.Contains(sk[0].Name, "skill-b") {
		t.Fatalf("carrierSkillCompletions overwritten by stale sess-A refresh: %+v", sk)
	}
}
