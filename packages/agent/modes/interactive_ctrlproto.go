package modes

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"

	"terva.sh/terva/packages/agent/ctrlproto"
	"terva.sh/terva/packages/agent/modes/dialogs"
	"terva.sh/terva/packages/agent/swarm"
	"terva.sh/terva/packages/core"
	"terva.sh/terva/packages/core/permission"
	"terva.sh/terva/packages/i18n"
	"terva.sh/terva/packages/provider"
	"terva.sh/terva/packages/tui"
)

// This file is the TUI's ctrlproto carrier path — the only shipping
// backend (docs/proposals/archive/tui-on-ctrlproto.md; --tui-legacy is a
// deprecated no-op). Where the removed legacy path drove a *core.Agent
// directly and consumed typed core.AgentEvent through a synchronous
// sink, this path drives the in-process ctrlproto WorkspaceService and consumes
// the wire event stream (core.WireEvent + control events) off a reliable
// subscription. handleWireEvent is the wire twin of handleEvent: it makes the
// same rendering-state mutations, keyed on the string WireEvent.Type instead of
// the Go event type, reconstructing from the wire what the typed events carried.
//
// It consumes the actual wire vocabulary (not an in-process-only typed channel)
// deliberately: that is what lets the same TUI later drive a *remote* daemon over
// a serialized carrier. Any field the wire drops is closed in the wire vocabulary
// (Stage 0), not smuggled through a side channel.

// carrierSession returns the id of the workspace session the TUI is currently
// bound to. Mutable state (SwitchCarrierSession re-points it), so every read
// goes through here rather than touching cfg.CarrierSession directly.
func (i *Interactive) carrierSession() string {
	i.mu.Lock()
	defer i.mu.Unlock()
	return i.cfg.CarrierSession
}

// CarrierSessionID is the exported read for the host's session-op closures
// (e.g. CurrentSessionPath in the ctrlproto entry point).
func (i *Interactive) CarrierSessionID() string { return i.carrierSession() }

// carrierResubscribeDelay paces the pump's retry against a reconnecting
// carrier whose transport is down — a touch above the transport's own
// reconnect backoff so one retry usually lands on a live connection. A var
// so the pump test can compress the wait.
var carrierResubscribeDelay = 2 * time.Second

// subscribeCarrier subscribes to addr and reports whether a failure is
// transient: the carrier reconnects on its own, and its transport was down
// at some point across the attempt. Both pumps retry a transient failure and
// treat any other failure as final.
//
// 🔑 Reconnecting() is read before the attempt as well as after it. The
// transport can come back between a failed subscribe and the check after it.
// A pump that asked only afterwards then read "connected", took the in-process
// fail-stop, and never subscribed again. A failure with the transport up at
// both reads came from a live connection, so it stays final.
func subscribeCarrier(ctx context.Context, c Carrier, addr string) (ch <-chan ctrlproto.Event, transient bool, err error) {
	rc, reconnects := c.(ReconnectingCarrier)
	downBefore := reconnects && rc.Reconnecting()
	ch, err = c.SubscribeReliable(ctx, addr)
	if err != nil && reconnects {
		transient = downBefore || rc.Reconnecting()
	}
	return ch, transient, err
}

// runWorkspaceLoop is the pump's sibling: a reliable subscription to the
// WORKSPACE, feeding the facts that are true of the daemon rather than of any
// session — a workspace surface changing (tasks, mcp, chat, settings,
// permissions, raati), the locale changing, a restart notice — through the same
// handler.
//
// These used to ride the session stream, stamped with each live session's id by
// the workspace itself. They arrive once now, on their own address, which is
// what lets a client hear them while holding no session subscription at all.
//
// Unlike runCarrierLoop this is NOT torn down on a session switch: the workspace
// does not change when the session does. It exits only when the context ends, or
// when the carrier turns out to have no workspace stream at all — a replay
// carrier, or a daemon too old to know the address. Neither is a failure: an old
// daemon relays those events into the session subscription anyway, which is
// exactly the fallback this replaces.
func (i *Interactive) runWorkspaceLoop(ctx context.Context) {
	for ctx.Err() == nil {
		ch, transient, err := subscribeCarrier(ctx, i.cfg.Carrier, ctrlproto.AddrWorkspace)
		if err != nil {
			// Transient, on an attached carrier whose transport is down: the
			// session pump owns the user-visible outage message, so just wait
			// and retry quietly.
			if transient {
				select {
				case <-ctx.Done():
					return
				case <-time.After(carrierResubscribeDelay):
				}
				continue
			}
			return // this carrier has no workspace stream; nothing to pump
		}
		for ev := range ch {
			i.handleCarrierEvent(ev)
			i.invalidate()
		}
		// Closed channel: the transport dropped (attached) or the workspace is
		// shutting down. Re-subscribing is free when it is the former; when it
		// is the latter, ctx ends and the loop exits.
		select {
		case <-ctx.Done():
			return
		case <-time.After(carrierResubscribeDelay):
		}
	}
}

// runCarrierLoop is the ctrlproto TUI's event pump: a reliable subscription to
// the CURRENT session's stream, feeding every event through
// handleCarrierEvent. It replaces the legacy path's synchronous per-turn sink.
// The loop is a supervisor: a session switch cancels just the subscription
// (carrierPumpCancel) and the loop re-subscribes to the new current session;
// only ctx ending (or an in-process subscribe failure) exits the pump itself.
//
// Attached (a [ReconnectingCarrier]), the same supervisor is the resync
// engine: a dropped connection closes the subscription channel, the loop
// re-subscribes — retrying with backoff while the transport reconnects — and
// the fresh snapshot that leads every subscription repaints the session.
func (i *Interactive) runCarrierLoop(ctx context.Context) {
	wasDown := false
	for ctx.Err() == nil {
		subCtx, cancel := context.WithCancel(ctx)
		i.mu.Lock()
		i.carrierPumpCancel = cancel
		sess := i.cfg.CarrierSession
		i.mu.Unlock()
		if sess == "" {
			// Credential-less boot: no session to subscribe to yet. Idle
			// until the post-login switch commits a binding and kicks the
			// pump (finishCarrierLogin → SwitchCarrierSession).
			<-subCtx.Done()
			cancel()
			continue
		}
		ch, transient, err := subscribeCarrier(subCtx, i.cfg.Carrier, sess)
		if err != nil {
			cancel()
			// A reconnecting carrier (terva attach) fails transiently while
			// its transport is down: show the outage, back off, retry. An
			// in-process carrier error is a real bug — keep the fail-stop.
			if transient {
				wasDown = true
				i.setStatusErr(i18n.T("connection lost — reconnecting…"))
				i.invalidate()
				select {
				case <-ctx.Done():
				case <-time.After(carrierResubscribeDelay):
				}
				continue
			}
			i.setStatusErr(i18n.T("control-plane subscribe failed: %s", err.Error()))
			i.invalidate()
			return
		}
		if wasDown {
			wasDown = false
			i.setStatusOK(i18n.T("reconnected — session resynced"))
			i.invalidate()
		}
		for ev := range ch {
			if i.carrierSession() != sess {
				// A switch was committed while events were still buffered on
				// the old subscription: the channel drains to EOF, but its
				// tail belongs to the previous binding — don't paint it into
				// the fresh session's view.
				continue
			}
			i.handleCarrierEvent(ev)
			i.invalidate()
		}
		cancel()
	}
}

// carrierCancel returns the cancel func a carrier-mode turn slot stores: it
// routes the existing esc/ctrl+c plumbing (cancelActive) to the service's
// Cancel verb instead of a local turn context. The session is captured NOW so
// a later switch can't misdirect the cancel.
func (i *Interactive) carrierCancel() context.CancelFunc {
	c, sess := i.cfg.Carrier, i.carrierSession()
	return func() { _ = c.Cancel(context.Background(), sess) }
}

// SwitchCarrierSession re-points the TUI at another workspace session: the
// session-group half of the migration (tui-on-ctrlproto.md Stage 2). It
// materializes the target through the service, drops state owned by the old
// session (pending dialog round-trips, the local turn slot — the old session's
// turn keeps running daemon-side; this TUI just stops watching it), commits the
// new binding, and kicks the pump so it re-subscribes. The new binding's FIRST
// snapshot then refills the transcript and the queue, decides the first-paint
// tail cap, and seeds the cost and context gauges. Nothing is read off an agent
// — the TUI holds none (plan 4.1).
func (i *Interactive) SwitchCarrierSession(id string) error {
	c := i.cfg.Carrier
	if c == nil {
		return errors.New("not running on a ctrlproto carrier")
	}
	info, err := c.ResumeSession(context.Background(), id)
	if err != nil {
		return err
	}
	// info.ID is the canonical resolved session id (ResumeSession materialized
	// it). The TUI holds no agent to swap — the daemon owns it — so binding to
	// the session is committing the id and re-subscribing the pump.
	id = info.ID
	// The draft belongs to the conversation being LEFT, and this is the last
	// moment it can be written under that session's id. Synchronous and before
	// the lock: the mirror is about to be dropped, and a goroutine racing that
	// drop would save an empty draft over a real one. Reads the mirror, never
	// the editor — this runs on the caller's goroutine.
	if old := i.carrierSession(); old != "" && old != id {
		i.flushComposerDraft(old)
		i.dropComposerDraftMirror()
	}
	// Old-session teardown: refuse pending dialogs (their forward goroutines
	// answer the OLD session — captured at enqueue — where first-answer-wins
	// makes a late refusal harmless) and release the local slot.
	i.confirmDialog.CancelAll("session switched")
	i.questionDialog.CancelAll()
	i.turns.releaseCarrier()
	// The offer belonged to the conversation being left, and goes with it — but
	// NOT from here. The editor is main-loop-only state and this runs on the
	// caller's goroutine, so the retract waits for the new binding's first
	// snapshot and happens on the main loop: see retractOfferOnBind, armed by
	// armCarrierBind below.
	i.mu.Lock()
	i.carrierPerm = map[string]*dialogs.ConfirmRequest{}
	i.carrierAsk = map[string]*dialogs.QuestionRequest{}
	i.cfg.CarrierSession = id
	// Drop the old session's transcript and queue now; the new binding's
	// snapshot refills both (a beat of empty beats a beat of foreign
	// history), and decides that snapshot's first-paint tail cap.
	i.carrierMessages = nil
	i.carrierMessagesRev++
	i.carrierQueued, i.carrierQueuedSources = nil, nil
	// The recall log joins to THIS thread's tail (inputHistory counts its
	// in-thread entries off the transcript). Against another session's
	// transcript that count is meaningless and would hide the tail of the
	// new session's own prompts, so the log goes with the thread.
	i.inputLog = nil
	i.carrierUsage = ctrlproto.UsageInfo{}
	i.carrierChat = ctrlproto.ChatView{}
	// Drop the old session's task board now so the /tasks panel and status glance
	// don't flash the previous session's tasks; the new binding's refresh
	// (surface_updated("taskboard") or the resync) refills it under the new id.
	i.carrierTaskBoard = nil
	i.carrierTaskBoardSession = id
	i.carrierGoal = nil
	i.carrierMemory = nil
	i.carrierMemorySession = id
	// Session-scoped command, status, and skill caches go with the thread too;
	// bumping their generations rejects any in-flight refresh from the old
	// binding that completes after the new session's snapshot has landed.
	i.carrierCommands = nil
	i.carrierCommandsGen++
	i.carrierStatusSegments = nil
	i.carrierStatusGen++
	i.carrierSkillCompletions = nil
	i.carrierSkillsGen++
	// Shared-file previews go with the thread too: a share id resolves only
	// inside the session that published it, so carrying the old session's bytes
	// across a switch would at best draw a picture belonging to another
	// conversation. Dropping `fetched` with them re-arms the fetch for whatever
	// the new binding's transcript turns out to contain.
	i.sharedPreviews = nil
	i.sharedPreviewsFetched = nil
	i.sharedPreviewsSession = id
	// The paths go with the bytes, for the same reason.
	i.sharedPaths = nil
	i.sharedPathsAsked = nil
	i.sharedPathsSession = id
	i.sharedCardRev++
	i.armCarrierBind()
	if info.Provider != "" {
		i.cfg.Provider = info.Provider
	}
	if info.Model != "" {
		i.cfg.Model = info.Model
	}
	i.noteSessionMetaLocked(info)
	kick := i.carrierPumpCancel
	// Binding to a session that resolved means prompting is possible again,
	// even if a /logout had closed the gate on the old one.
	i.setReadyLocked(true)
	i.mu.Unlock()
	if kick != nil {
		kick() // the supervisor re-subscribes to the new binding
	}
	return nil
}

// handleCarrierEvent applies one stream event: turn lifecycle and control
// events are handled here; everything else is a conversation event and falls
// through to handleWireEvent (the rendering twin of handleEvent).
func (i *Interactive) handleCarrierEvent(ev ctrlproto.Event) {
	switch ev.Type {
	case "turn_start":
		// A turn this client didn't dispatch (a daemon queue restart, another
		// device): claim the local slot and reset the per-turn UI, the same
		// state our own dispatch path arms. Per-step turn_starts of a running
		// turn no-op inside reclaimCarrier. The claim happens here (the engine
		// has its own lock) but the UI reset is marshalled: this handler runs
		// on the pump goroutine, and resetTurnUI clears main-loop-only render
		// state (view.TailLimit, scroll offsets) the render path reads
		// without i.mu.
		if i.turns.reclaimCarrier(i.carrierCancel()) {
			i.runOnMain(i.resetTurnUI)
		}
		// A new turn: whatever the last one did to the idle offer is over.
		i.freshNextStepTurn()
	case "done":
		// The workspace's guaranteed turn-over signal (every path, including
		// errors and cancels; duplicates possible — releaseCarrier is
		// idempotent). Status/queue/persistence are daemon-side or handled by
		// the accompanying error/turn_end events.
		i.turns.releaseCarrier()
		// The reply has landed: start the silence that may end in an offer.
		// Refused inside if this turn was cancelled or failed.
		i.armNextStep()
		// A turn may have moved the provider's plan windows (codex reports them
		// in response headers). Cached read, no network.
		i.refreshUsageAsync(false)
	case "user_message":
		// The daemon transcript grew: mirror it into the pump transcript
		// (synthetic host injections included — they're transcript rows too).
		i.appendCarrierMessage(ev.Message)
		// Track the running turn's prompt for the rescue picker — covers
		// turns this client didn't dispatch (daemon queue restarts, another
		// device). A different text than the local stash means a foreign
		// turn; its images ride the event too when the carrier delivers the
		// full wire form (in-process always; serialized ones per the
		// image-data feature), so a rescue retry keeps the attachments.
		if ev.Message != nil && !ev.Message.Synthetic {
			if text := wireBlocksText(ev.Message.Content); text != "" {
				i.mu.Lock()
				if text != i.carrierLastPrompt {
					i.carrierLastPrompt = text
					i.carrierLastImages = wireImageBlocks(ev.Message.Content)
				}
				i.mu.Unlock()
			}
		}
	case "user_message_withdrawn":
		// The turn was interrupted before the model said anything, so the
		// daemon took the prompt back out of the transcript. It has already
		// vanished from the screen; hand the text back rather than making the
		// user retype what they only just sent.
		//
		// Marshalled: this runs on the pump goroutine and the editor is
		// main-loop-only state.
		text := ev.Text
		i.runOnMain(func() { i.restoreWithdrawnPrompt(text) })
	case "user_message_rejected":
		// An extension's intercept (BeforeUserMessage) refused the prompt:
		// it never reached the model or the transcript, so without this
		// banner the message would simply vanish — including a QUEUED one
		// rejected at drain time, long after it was sent. Quote a stub of
		// what was blocked; the reason alone stops meaning anything once the
		// exact words are forgotten.
		if quote := clipQuote(ev.Rejected, 80); quote != "" {
			i.setStatusErr(i18n.T("message blocked: %s — “%s”", ev.Text, quote))
		} else {
			i.setStatusErr(i18n.T("message blocked: %s", ev.Text))
		}
	case "error":
		// The turn failed (broadcast before the trailing done). Recoverable
		// provider failures open the rescue picker — model-switch-and-retry,
		// reconstructed from the wire error text (ClassifyRecoverable's prose
		// heuristics) — everything else lands on the status banner.
		// A failed turn has no reply to build on, and the trailing "done" must
		// not arm an offer off the back of it.
		i.spoilNextStep()
		err := errors.New(ev.Error)
		if ok, reason := core.ClassifyRecoverable(err); ok {
			i.mu.Lock()
			prompt, images := i.carrierLastPrompt, i.carrierLastImages
			prov, model := i.cfg.Provider, i.cfg.Model
			// Suppress the red banner — the rescue dialog surfaces the failure.
			i.statusErr = ""
			i.mu.Unlock()
			fprov := core.ExtractFailedProvider(err)
			if fprov == "" {
				fprov = prov
			}
			i.openRescueDialog(prov, fprov, model, reason, prompt, images)
			return
		}
		i.mu.Lock()
		i.statusErr = ev.Error
		i.statusOK = ""
		i.mu.Unlock()
	case "compact_start":
		// A daemon-side policy compaction (pre-turn threshold or a 413 retry;
		// PromptWithPolicy). Fires while our dispatch holds the local slot.
		i.turns.markCompacting(true)
		note, done := noteCondensingBeforeSend, i18n.T("context auto-compacted; sending your last message")
		if strings.Contains(ev.Text, "too large") {
			note, done = noteCondensingBeforeRetry, i18n.T("context auto-compacted; retrying your last message")
		}
		i.mu.Lock()
		i.spin.StartFixed(i18n.T("condensing history"))
		i.statusErr = ""
		i.extNotes = append(i.extNotes, autoCompactNoteLine(i.cfg.Theme, i18n.T(note)))
		i.pendingPostCompactNote = done
		i.mu.Unlock()
	case "compact_end":
		i.turns.markCompacting(false)
		i.mu.Lock()
		// Unconditional: the heads-up note announces work IN PROGRESS, and the
		// compaction is over whichever way it ended. Stripping it only on
		// success left a failed compaction rendering "condensing history before
		// sending..." directly under "compaction failed", where it sat until
		// the next SUCCESSFUL compaction, a /clear, or the notes-clearing key.
		i.extNotes = stripAutoCompactNotes(i.extNotes)
		if ev.Error != "" {
			i.statusErr = i18n.T("compaction failed: %s", ev.Error)
			i.statusOK = ""
		} else {
			// The transcript was replaced under the renderer: drop the tool
			// overlay + caches like the legacy post-compact cleanup.
			//
			// The context gauge is NOT zeroed here. A compacted transcript is
			// smaller, not empty, and the daemon has already re-baselined the
			// real figure (compact.go's SetLastTurn on the post-compaction
			// estimate). Zeroing reported an empty context for a conversation
			// that still had one, until the next turn happened to land usage.
			// The snapshot that accompanies a replaced transcript carries the
			// daemon's number, and a mid-turn auto-compact that broadcasts none
			// is corrected by the very next usage event.
			i.statusErr = ""
			i.statusOK = i.pendingPostCompactNote
			i.toolCalls = map[string]*tui.ToolCallView{}
			i.toolOrder = nil
			i.turns.ResetGates()
			// Marshalled: this handler runs on the pump goroutine and the
			// render cache is main-loop-only. A one-frame delay is safe —
			// entries are keyed by content hash, so the drop is memory
			// hygiene after the transcript swap, not a correctness barrier.
			i.runOnMain(i.view.InvalidateRenderCache)
		}
		i.pendingPostCompactNote = ""
		i.spin.Start() // back to the normal spinner for the turn that follows
		i.mu.Unlock()
	case "stall":
		// The detector caught a repeating model. Rungs 1–2 are things terva SAID
		// to it and rungs 3–4 are things terva DID, so they get their own glyphs
		// and their own coalescing: a run of nudges and a run of refusals are two
		// different facts, and reading "nudged 9×" while calls were being blocked
		// would understate what happened. The turn continues on the same model in
		// every case except rung 4, which ended it.
		if ev.Stall == nil {
			break
		}
		th := i.cfg.Theme
		i.mu.Lock()
		switch {
		case ev.Stall.Rung >= 4:
			// Terminal, once per turn: never coalesced, and it carries the reason
			// core wrote so the user is not left guessing why the turn stopped.
			line := hatchNoteLine(th, th.Error, stallStopGlyph, ev.Stall.Detail)
			if !slices.Contains(i.extNotes, line) {
				i.extNotes = append(i.extNotes, line)
			}
		case ev.Stall.Rung == 3:
			i.stallRefusals = coalesceHatchNote(&i.extNotes, stallRefuseGlyph, i.stallRefusals)
			msg := i18n.T("loop not breaking — refused to run %s %d× this turn (the call was not dispatched)", orDash(ev.Stall.Tool), i.stallRefusals)
			i.extNotes = append(i.extNotes, hatchNoteLine(th, th.Error, stallRefuseGlyph, msg))
		default:
			i.stallNudges = coalesceHatchNote(&i.extNotes, stallNudgeGlyph, i.stallNudges)
			msg := i18n.T("loop detected — nudged the model %d× this turn to break out (latest tool: %s)", i.stallNudges, orDash(ev.Stall.Tool))
			i.extNotes = append(i.extNotes, hatchNoteLine(th, th.Warning, stallNudgeGlyph, msg))
		}
		i.mu.Unlock()
	case "escalation":
		// Rung 3: the harness swapped (or tried to) to a stronger model. Word the
		// note by disposition so a switch, a decline, and a failed swap read
		// distinctly; a switch also changes the model shown in the header, and
		// this says why. Rare (once per turn), so dedup identical rather than
		// coalesce — distinct dispositions stay as their own lines.
		if ev.Escalation == nil {
			break
		}
		th := i.cfg.Theme
		e := ev.Escalation
		var line string
		switch e.Disposition {
		case "switched":
			line = hatchNoteLine(th, th.Accent, "⇗", i18n.T("escalated to %s (%s) to break the loop", orDash(e.ToModel), e.ToProvider))
		case "failed":
			line = hatchNoteLine(th, th.Error, "⚠", i18n.T("escalation to %s failed: %s", orDash(e.ToModel), e.Detail))
		default: // declined | stopped: the user chose not to swap (they saw the ask)
			line = hatchNoteLine(th, th.Muted, "•", i18n.T("escalation declined — staying on %s", orDash(e.FromModel)))
		}
		i.mu.Lock()
		dup := false
		for _, note := range i.extNotes {
			if note == line {
				dup = true
				break
			}
		}
		if !dup {
			i.extNotes = append(i.extNotes, line)
		}
		i.mu.Unlock()
	case "retry":
		// A transient provider failure; the agent is waiting before trying
		// again. This note is the whole point of the event: the backoff always
		// ran, but silently, so a working retry was indistinguishable from an
		// immediate death — a ~20s pause and then the provider's raw sentence.
		//
		// Coalesced like the stall nudges: six retries are one fact with a
		// rising count, not six lines. The count comes from the event rather
		// than a local tally so it stays right across a reconnect, and the line
		// is phrased to read correctly AFTER the fact too — it stays in the
		// transcript once the turn recovers, where "retry 3 of 6" is the useful
		// record and "waiting 8s" would be a stale claim.
		if ev.Retry == nil {
			break
		}
		th := i.cfg.Theme
		r := ev.Retry
		// A bare transport failure carries no provider name, and orDash's em
		// dash would read as "— failed — retry 1 of 6" — two dashes and no
		// subject. Name the thing that failed instead.
		subject := r.Provider
		if subject == "" {
			subject = i18n.T("the request")
		}
		msg := i18n.T("%s failed — retry %d of %d in %s",
			subject, r.Attempt, r.Max, shortDuration(time.Duration(r.DelayMS)*time.Millisecond))
		if detail := clampNote(r.Error, 72); detail != "" {
			msg += " · " + detail
		}
		i.mu.Lock()
		coalesceHatchNote(&i.extNotes, retryGlyph, 0)
		i.extNotes = append(i.extNotes, hatchNoteLine(th, th.Warning, retryGlyph, msg))
		i.mu.Unlock()
	case ctrlproto.EventPermissionRequest:
		if ev.Permission != nil {
			i.enqueueCarrierPermission(*ev.Permission)
		}
	case ctrlproto.EventPermissionResolved:
		if ev.Resolved != nil && !i.walkCarrierPermission(*ev.Resolved) {
			i.dismissCarrierPermission(ev.Resolved.CallID)
		}
	case ctrlproto.EventAskRequest:
		if ev.Ask != nil {
			i.enqueueCarrierAsk(*ev.Ask)
		}
	case ctrlproto.EventAskResolved:
		if ev.Resolved != nil && !i.walkCarrierAsk(*ev.Resolved) {
			i.dismissCarrierAsk(ev.Resolved.AskID)
		}
	case ctrlproto.EventGoal:
		i.applyGoal(i.carrierSession(), ev.Goal, true)
	case ctrlproto.EventReplayState:
		// A replay session's transport changed (position/playing/speed).
		// Stash it for the transport keys and the status-bar scrubber.
		if ev.Replay != nil {
			i.mu.Lock()
			i.replayState = *ev.Replay
			i.mu.Unlock()
			i.invalidate()
		}
	case ctrlproto.EventSnapshot:
		// First event on every (re)subscribe, and the daemon re-broadcasts
		// one whenever the transcript is replaced under every client
		// (compact, auto-compact, clear). It is the transcript's
		// authoritative resync point — replace the pump copy wholesale —
		// plus the live-turn restore: the busy slot and any round-trips
		// parked mid-turn, which matters when switching to a busy session.
		if ev.Snapshot == nil {
			return
		}
		i.setCarrierTranscript(ev.Snapshot.Messages)
		i.setCarrierQueue(ev.Snapshot.Queued, ev.Snapshot.QueuedSources)
		i.seedSessionMeters(ev.Snapshot.Session)
		i.noteSessionMeta(ev.Snapshot.Session)
		// The transcript was replaced, so the context gauge describing the OLD
		// one is void — and this event is the only signal that says so for every
		// way it can happen. seedSessionMeters is bind-armed and will not do it
		// (it must not re-baseline the $/hr clock on every resync), and
		// noteSessionMeta deliberately takes only the window and the plan.
		i.adoptContextTokens(ev.Snapshot.Session.ContextTokens)
		// A fresh binding means a different conversation, so a standing offer is
		// no longer about what is on screen. One-shot per binding: a compact or a
		// clear sends a snapshot too, and the offer survives those.
		i.retractOfferOnBind()
		// Reads the transcript setCarrierTranscript stored just above, so it must
		// stay after it.
		i.hintResumeOnBind()
		// ...and the draft this conversation was left with comes back. The
		// mirror image of the retract, armed by the same one-shot: what the
		// user typed here and did not send is theirs to find again.
		i.restoreComposerDraft()
		i.seedCarrierChat()
		// The usage picture belongs to the provider client, not the session, so
		// it does not ride the snapshot. Pull the cached one for this binding.
		i.refreshUsageAsync(false)
		if ev.Snapshot.Busy {
			i.turns.reclaimCarrier(i.carrierCancel())
		}
		for _, p := range ev.Snapshot.Permissions {
			i.enqueueCarrierPermission(p)
		}
		for _, a := range ev.Snapshot.Asks {
			i.enqueueCarrierAsk(a)
		}
		i.refreshCarrierApprovalMode()
		// Resync the task-board cache so the status glance is populated on
		// (re)subscribe/resume/session-switch without waiting for the next turn.
		go i.refreshCarrierTaskBoard()
		go i.refreshCarrierMemory()
		go i.refreshCarrierGoal()
		// Same for the worktree cache — its only other fill points are the
		// /worktree panel's open and refresh (no push event exists for it).
		go i.refreshCarrierWorktrees()
		// Mirror daemon-owned sandbox state, extension commands/status, and
		// skill completions so local TUI and `terva attach` render identically.
		go i.refreshCarrierPermissions()
		go i.refreshCarrierCommands()
		go i.refreshCarrierStatusSegments()
		go i.refreshCarrierSkills()
	case ctrlproto.EventNotice:
		if ev.Notice == nil {
			return
		}
		i.mu.Lock()
		if ev.Notice.Level == "error" {
			i.statusErr = ev.Notice.Text
			i.statusOK = ""
		} else {
			i.statusOK = ev.Notice.Text
			i.statusErr = ""
		}
		i.mu.Unlock()
	case ctrlproto.EventSessionUpdated:
		// The session's metadata moved (a model switch from another client, a
		// settled auto-title): keep the status bar's provider/model truthful.
		if ev.Info == nil || ev.Info.ID != i.carrierSession() {
			return
		}
		i.mu.Lock()
		if ev.Info.Provider != "" {
			i.cfg.Provider = ev.Info.Provider
		}
		if ev.Info.Model != "" {
			i.cfg.Model = ev.Info.Model
		}
		i.noteSessionMetaLocked(*ev.Info)
		i.mu.Unlock()
	case ctrlproto.EventAuthState:
		// A provider login moved — possibly one this TUI did not start, and
		// possibly finished in a browser on another device entirely.
		if ev.Auth != nil {
			i.handleAuthState(*ev.Auth)
		}
	case ctrlproto.EventSurfaceUpdated:
		// The settings surface carries the approval-mode badge; the tasks
		// surface backs the /swarm dashboard's cached snapshot (and the
		// status bar's swarm segment); other panes re-fetch on open (no
		// pinned pane in the TUI yet).
		switch {
		case ev.SurfaceID == "settings":
			i.refreshCarrierApprovalMode()
		case ev.SurfaceID == "permissions":
			go i.refreshCarrierPermissions()
		case ev.SurfaceID == "commands":
			go i.refreshCarrierCommands()
		case ev.SurfaceID == "status":
			go i.refreshCarrierStatusSegments()
		case ev.SurfaceID == "models":
			// A refresh or a models.json edit, possibly by another client. An
			// attached TUI keeps its own catalog, so it re-reads it.
			i.reloadCatalogAfterRemoteChange()
		case ev.SurfaceID == "tasks":
			i.invalidateCarrierTasks()
		case ev.SurfaceID == "taskboard":
			// The per-session task board changed (once per turn end). Refresh the
			// cache off the pump so the status glance and an open /tasks panel
			// re-render — but never auto-open the panel.
			go i.refreshCarrierTaskBoard()
		case ev.SurfaceID == "memory":
			// A fact was saved, pruned, or reloaded — by this client, another, or
			// the model. Refresh off the pump so the glance and an open /memory
			// panel re-render; never auto-open the panel.
			go i.refreshCarrierMemory()
		case ev.SurfaceID == "chat":
			// connect/disconnect/rebind, from this client or another.
			go i.fetchCarrierChat()
		case strings.HasPrefix(ev.SurfaceID, carrierExtPanelPrefix):
			// An extension opened/updated a panel proactively (host-hook, not a
			// command result): mirror it into the TUI overlay — the carrier twin
			// of the legacy interactiveExtHooks OpenPanel/UpdatePanel path.
			i.syncCarrierExtPanel(ev.SurfaceID)
		}
	case ctrlproto.EventSurfacesChanged:
		// A surface appeared or disappeared. If a proactively-opened extension
		// panel is mirrored in the overlay, it may have been the one removed
		// (paneClose broadcasts only this event) — re-check and close if so.
		i.checkCarrierExtPanelClosed()
		go i.refreshCarrierCommands()
		go i.refreshCarrierStatusSegments()
	case ctrlproto.EventSessionsChanged:
		// The session SET changed on the daemon — another client created,
		// renamed, or deleted one, or a cold session materialized. If the
		// /sessions picker is open, re-list it live so it never shows a stale
		// set. Dialog state isn't mutex-guarded, so mutate it on the main loop.
		i.runOnMain(func() {
			if !i.sessionDialog.Active() {
				return
			}
			i.sessionDialog.List = i.cfg.ListSessions
			i.sessionDialog.ListArchived = i.cfg.ListArchivedSessions
			i.sessionDialog.Refresh(i.cfg.TervaHome, i.cfg.CWD)
			i.invalidate()
		})
	case ctrlproto.EventQueueUpdated:
		// The daemon broadcasts the whole list after every mutation — its own
		// enqueue at a turn boundary, the post-turn shift, a drop on failure,
		// and any client's SetQueue. Mirror it; the pump's invalidate repaints
		// the "sliding in" chips.
		i.setCarrierQueue(ev.Queued, ev.QueuedSources)
	case ctrlproto.EventLocaleChanged:
		// A Stage-3 consumer. The pump's invalidate already repaints.
	default:
		i.handleWireEvent(ev)
	}
}

// startTurnCarrier dispatches a prompt through the WorkspaceService. The
// wsSession is the busy arbiter; the local slot is claimed for UI state
// (spinner, input gating, stream arming) and released by the stream's "done".
// Queueing goes through the service so every client's queued view converges.
func (i *Interactive) startTurnCarrier(parent context.Context, prompt string, images []provider.ImageBlock) {
	c, sess := i.cfg.Carrier, i.carrierSession()
	if !i.turns.claimCarrier(i.carrierCancel()) {
		if err := c.Queue(parent, sess, ctrlproto.QueueParams{Text: prompt}); err != nil {
			i.setStatusErr(err.Error())
		}
		i.invalidate()
		return
	}
	i.mu.Lock()
	i.carrierLastPrompt = prompt
	i.carrierLastImages = images
	i.mu.Unlock()
	i.resetTurnUI()
	go func() {
		if err := c.Prompt(parent, sess, ctrlproto.PromptParams{Text: prompt, Images: toCtrlImages(images)}); err != nil {
			// The daemon refused the dispatch (lost a busy race to another
			// producer, or an internal failure). Release the never-started
			// local slot; on busy, queue instead so the text isn't lost.
			i.turns.releaseCarrier()
			var ce *ctrlproto.Error
			if errors.As(err, &ce) && ce.Code == ctrlproto.CodeBusy {
				_ = c.Queue(parent, sess, ctrlproto.QueueParams{Text: prompt})
			} else {
				i.setStatusErr(err.Error())
			}
			i.invalidate()
		}
	}()
}

// runCarrierResume asks the service to run the loop again for a session whose
// last turn died without producing a reply: the /continue command. It is
// startTurnCarrier without a prompt, claiming the same local slot for UI state
// (spinner, input gating, stream arming) and released by the stream's "done" in
// exactly the same way, because what comes back is an ordinary streamed reply.
//
// The busy path is the one deliberate difference. A prompt that loses the race
// gets queued so the user's words are not lost; resume has no words to keep, and
// a turn already running is itself proof the session is not stuck. So it says so
// and stops.
func (i *Interactive) runCarrierResume(parent context.Context) {
	c, sess := i.cfg.Carrier, i.carrierSession()
	if !i.turns.claimCarrier(i.carrierCancel()) {
		i.setStatusErr(i18n.T("a turn is already running"))
		i.invalidate()
		return
	}
	i.resetTurnUI()
	go func() {
		// Epoch 0 means "do not check staleness": the TUI tracks no transcript
		// revision, and resume names no index for a stale one to misplace. See
		// ctrlproto.TurnResumeParams.
		if err := c.ResumeTurn(parent, sess, ctrlproto.TurnResumeParams{}); err != nil {
			// Nothing started, so give the local slot straight back. The daemon
			// refuses here when the session is not stuck or the provider cannot
			// continue a cut-short reply, and both messages are worth showing as
			// they are.
			i.turns.releaseCarrier()
			i.setStatusErr(err.Error())
			i.invalidate()
		}
	}()
}

// runCarrierCompact routes a manual /compact through the service. The local
// slot is claimed so the spinner shows and new prompts queue while the daemon
// summarizes; esc cancels through the compact context. The success/no-op
// detail arrives as the service's notice event via the pump.
func (i *Interactive) runCarrierCompact(parent context.Context) {
	c, sess := i.cfg.Carrier, i.carrierSession()
	ctx, cancel := context.WithCancel(parent)
	if !i.turns.claimSlot(cancel) {
		cancel()
		i.setStatusErr(i18n.T("a turn is already running"))
		i.invalidate()
		return
	}
	i.mu.Lock()
	i.spin.StartFixed(i18n.T("compacting"))
	i.statusErr = ""
	i.statusOK = ""
	i.scrollOffset = 0
	i.helpBlock = nil
	i.mu.Unlock()
	i.invalidate()
	go func() {
		err := c.Compact(ctx, sess)
		cancel()
		i.turns.releaseCarrier()
		i.mu.Lock()
		switch {
		case err != nil && ctx.Err() != nil:
			i.statusErr = ""
			i.statusOK = i18n.T("compaction cancelled")
		case err != nil:
			i.statusErr = i18n.T("compaction failed: %s", err.Error())
			i.statusOK = ""
		default:
			// The transcript was replaced under the renderer (the crutch
			// renders from the same agent): the legacy post-compact cleanup.
			// The gauge is left to the snapshot the daemon broadcasts from
			// wsSession.compact — see the compact_end twin above for why zero
			// was the wrong answer.
			i.toolCalls = map[string]*tui.ToolCallView{}
			i.toolOrder = nil
			i.turns.ResetGates()
			// Marshalled: this completion closure is the compact's own
			// goroutine and the render cache is main-loop-only (see the
			// pump's compact_end twin for why the delay is safe).
			i.runOnMain(i.view.InvalidateRenderCache)
		}
		i.mu.Unlock()
		i.invalidate()
	}()
}

// swapModelCarrier routes a /model (or rescue) selection through the
// service's SwitchModel. The workspace hot-swaps the session agent in place,
// persists the session meta, and broadcasts session_updated. Synchronous like
// the legacy swapModel — the rescue path re-fires the failed prompt right
// after, which must not race the swap (the in-process call does the same
// Resolve work legacy did here).
func (i *Interactive) swapModelCarrier(prov, model string, rescue bool) {
	c, sess := i.cfg.Carrier, i.carrierSession()
	if err := c.SwitchModel(context.Background(), sess, prov, model); err != nil {
		i.setStatusErr(err.Error())
		i.invalidate()
		return
	}
	// Read the authoritative post-swap identity from the service rather than
	// racing the pump's session_updated handling.
	info, ierr := c.ResumeSession(context.Background(), sess)
	i.mu.Lock()
	if ierr == nil {
		if info.Provider != "" {
			i.cfg.Provider = info.Provider
		}
		if info.Model != "" {
			i.cfg.Model = info.Model
		}
	}
	p, m := i.cfg.Provider, i.cfg.Model
	if rescue {
		i.statusOK = i18n.T("rescue retry: switched to %s / %s (ignored --api-key / --base-url)", p, m)
	} else {
		i.statusOK = i18n.T("switched to %s / %s", p, m)
	}
	i.statusErr = ""
	i.mu.Unlock()
	i.invalidate()
}

// enqueueCarrierPermission drives the existing confirm dialog from a wire
// permission request: the Confirmer inversion. The webConfirmer parks the turn
// goroutine daemon-side; the user's decision resolves it via Approve. First
// answer wins; a late answer for a settled call is ignored by the daemon.
func (i *Interactive) enqueueCarrierPermission(req ctrlproto.PermissionRequest) {
	sess := i.carrierSession() // capture: the answer must reach the session that asked
	resp := make(chan permission.ConfirmDecision, 1)
	cr := &dialogs.ConfirmRequest{
		ToolName: req.Tool,
		Preview:  req.Preview,
		Scopes:   ctrlproto.CoreGrantScopes(req.Scopes),
		Resp:     resp,
	}
	i.mu.Lock()
	i.carrierPerm[req.CallID] = cr
	i.mu.Unlock()
	i.confirmDialog.Enqueue(cr)
	i.invalidate()
	go func() {
		d := <-resp
		i.mu.Lock()
		delete(i.carrierPerm, req.CallID)
		i.mu.Unlock()
		_ = i.cfg.Carrier.Approve(context.Background(), sess, req.CallID, d)
		i.invalidate()
	}()
}

// dismissCarrierPermission drops a still-pending dialog entry for a request
// the daemon reports resolved (another client answered; the turn's
// cancellation failed it closed). A no-op when it was answered locally.
func (i *Interactive) dismissCarrierPermission(callID string) {
	i.mu.Lock()
	cr := i.carrierPerm[callID]
	delete(i.carrierPerm, callID)
	i.mu.Unlock()
	if cr != nil {
		i.confirmDialog.Remove(cr)
	}
}

// enqueueCarrierAsk mirrors enqueueCarrierPermission for the Asker seam.
func (i *Interactive) enqueueCarrierAsk(req ctrlproto.AskRequest) {
	sess := i.carrierSession() // capture: the answer must reach the session that asked
	resp := make(chan []core.UserAnswer, 1)
	// Set() falls back to the singular mirror fields, so an ask from a
	// daemon built before question sets still arrives as one question.
	qr := &dialogs.QuestionRequest{Questions: req.Set(), Resp: resp}
	i.mu.Lock()
	i.carrierAsk[req.AskID] = qr
	i.mu.Unlock()
	i.questionDialog.Enqueue(qr)
	i.invalidate()
	go func() {
		a := <-resp
		i.mu.Lock()
		delete(i.carrierAsk, req.AskID)
		i.mu.Unlock()
		_ = i.cfg.Carrier.Answer(context.Background(), sess, req.AskID, a)
		i.invalidate()
	}()
}

// dismissCarrierAsk mirrors dismissCarrierPermission.
func (i *Interactive) dismissCarrierAsk(askID string) {
	i.mu.Lock()
	qr := i.carrierAsk[askID]
	delete(i.carrierAsk, askID)
	i.mu.Unlock()
	if qr != nil {
		i.questionDialog.Remove(qr)
	}
}

// refreshCarrierApprovalMode re-reads the daemon-side gate's mode off the
// settings surface into the status-bar cache — and, for a REMOTE carrier,
// the daemon's reasoning level too (in-process, cfg.Reasoning was seeded
// from the resolved runtime, which a --reasoning flag may have set; the
// surface only knows the config value, so adopting it there would stomp the
// override the agent actually runs with). Async — called from the pump on
// snapshot and on surface_updated("settings").
func (i *Interactive) refreshCarrierApprovalMode() {
	c, sess := i.cfg.Carrier, i.carrierSession()
	adoptReasoning := i.cfg.CarrierRemote
	go func() {
		sf, err := c.Surface(context.Background(), sess, "settings")
		if err != nil || sf.Settings == nil {
			return
		}
		changed := false
		// The advisor item is present only while the session holds the tool,
		// so an absent item must clear the badge.
		advisor, tierProviders, posture := "", "", ""
		i.mu.Lock()
		for _, it := range sf.Settings.Items {
			switch it.Key {
			case "advisor":
				advisor = it.Value
			case "tier_providers":
				tierProviders = it.Value
			case "swarm_posture":
				posture = it.Value
			case "approval":
				changed = changed || i.carrierApprovalMode != it.Value
				i.carrierApprovalMode = it.Value
			case "classifier":
				changed = changed || i.carrierClassifierMode != it.Value
				i.carrierClassifierMode = it.Value
			case "reasoning":
				if adoptReasoning {
					changed = changed || i.cfg.Reasoning != it.Value
					i.cfg.Reasoning = it.Value
				}
			case "next_step":
				// No `changed` bump, same as shell_result_context below: this
				// paints nothing on its own, it only decides whether an offer is
				// ever asked for.
				i.nextStepEnabled = it.Value == "true"
			case "shell_result_context":
				// No `changed` bump: this one paints nothing, it only decides
				// whether a "!" result is offered. Flagging a redraw for it would
				// repaint the screen every time the settings surface moves.
				i.shellResultContext = it.Value == "true"
			}
		}
		changed = changed || i.carrierAdvisor != advisor || i.carrierTierProviders != tierProviders || i.carrierSwarmPosture != posture
		i.carrierAdvisor = advisor
		i.carrierTierProviders = tierProviders
		i.carrierSwarmPosture = posture
		i.mu.Unlock()
		if changed {
			i.invalidate()
		}
	}()
}

// renderTrustPosture is the Workspace Trust block of the /permissions
// inspector: whether this directory may load project-supplied extensions,
// skills, and context, and where to change it.
//
// The pane listed approval rules and said nothing about trust, which reads as a
// complete answer to "what may this session do" when it is half of one. An
// empty CWD means a daemon that predates the field — render nothing rather
// than assert an untrusted workspace on missing data.
func renderTrustPosture(th tui.Theme, pv ctrlproto.PermissionsView) []string {
	if pv.CWD == "" {
		return nil
	}
	state := th.FG256(th.Warning, i18n.T("restricted"))
	hint := i18n.T("project extensions, skills, and context files are NOT loaded here. /trust to load them.")
	if pv.Trusted {
		state = th.FG256(th.Accent, i18n.T("trusted"))
		hint = i18n.T("project extensions, skills, and context files load here. /untrust to stop.")
	}
	out := []string{
		"",
		th.FG256(th.Accent, tui.Bold(i18n.T("workspace trust"))) + "  " + state + th.FG256(th.Muted, "  "+pv.CWD),
		th.FG256(th.Muted, "  "+hint),
	}
	if len(pv.WritableRoots) > 1 {
		out = append(out, th.FG256(th.Accent, i18n.T("workspace write roots")))
		for _, root := range pv.WritableRoots {
			out = append(out, th.FG256(th.Muted, "  "+root))
		}
	}
	return out
}

// renderPermissionsWireView paints the /permissions inspector from the wire
// PermissionsView — the ctrlproto twin of the legacy gate-reading renderer,
// producing the same info lines + selectable grants.
func renderPermissionsWireView(th tui.Theme, pv ctrlproto.PermissionsView) (info []string, grants []dialogs.PermGrant) {
	if pv.Mode == "yolo" && len(pv.Rules) == 0 && !pv.AllowAll && len(pv.Grants) == 0 {
		// Even with no gate there is still a trust verdict, and it is the only
		// thing left holding a cloned repo back — so it is the one line worth
		// printing here rather than a bare "nothing to inspect".
		return append([]string{th.FG256(th.Muted, i18n.T("no permission gate (yolo): every tool runs without asking."))},
			renderTrustPosture(th, pv)...), nil
	}
	var out []string
	out = append(out, th.FG256(th.Accent, tui.Bold(i18n.T("approval mode")))+"  "+pv.Mode)
	out = append(out, th.FG256(th.Muted, "  "+i18n.T("change it in /settings; flags --approval / --no-yolo set the startup default.")))
	out = append(out, renderTrustPosture(th, pv)...)
	out = append(out, "")

	decColor := func(d string) string {
		switch d {
		case string(permission.RuleAllow):
			return th.FG256(th.Accent, d)
		case string(permission.RuleDeny):
			return th.FG256(th.Error, d)
		default:
			return th.FG256(th.Warning, d)
		}
	}
	if len(pv.Rules) == 0 {
		out = append(out, th.FG256(th.Muted, i18n.T("no permission rules in effect.")))
	} else {
		out = append(out, th.FG256(th.Accent, tui.Bold(i18n.T("rules")))+th.FG256(th.Muted, "  "+i18n.T("(first match wins; user → project → extension)")))
		lastSrc := ""
		for _, r := range pv.Rules {
			if r.Source != lastSrc {
				out = append(out, th.FG256(th.Muted, "  ["+r.Source+"]"))
				lastSrc = r.Source
			}
			line := "    " + decColor(r.Decision) + "  " + r.Tool
			if r.Args != "" {
				line += th.FG256(th.Muted, "  args~/"+r.Args+"/")
			}
			if r.Reason != "" {
				line += th.FG256(th.Muted, "  — "+r.Reason)
			}
			out = append(out, line)
		}
	}
	out = append(out, "")

	out = append(out, th.FG256(th.Accent, tui.Bold(i18n.T("this session"))))
	if pv.AllowAll {
		grants = append(grants, dialogs.PermGrant{AllowAll: true})
	}
	for _, t := range pv.Grants {
		grants = append(grants, dialogs.PermGrant{Tool: t})
	}
	if len(grants) == 0 {
		out = append(out, "  "+th.FG256(th.Muted, i18n.T("no session grants yet.")))
	}
	return out, grants
}

// carrierPermissionRevoke resolves one inspector revoke through the surface
// action vocabulary.
func (i *Interactive) carrierPermissionRevoke(g dialogs.PermGrant) {
	c, sess := i.cfg.Carrier, i.carrierSession()
	if c == nil {
		return
	}
	if g.AllowAll {
		_ = c.SurfaceAction(context.Background(), sess, "permissions", "revoke_all", nil)
		return
	}
	_ = c.SurfaceAction(context.Background(), sess, "permissions", "revoke", map[string]string{"tool": g.Tool})
}

// carrierPermissionsReset composes the inspector's clear-all (legacy
// gate.Reset: blanket allow + every per-tool grant) from the wire verbs.
func (i *Interactive) carrierPermissionsReset() {
	c, sess := i.cfg.Carrier, i.carrierSession()
	if c == nil {
		return
	}
	sf, err := c.Surface(context.Background(), sess, "permissions")
	if err != nil || sf.Permissions == nil {
		return
	}
	if sf.Permissions.AllowAll {
		_ = c.SurfaceAction(context.Background(), sess, "permissions", "revoke_all", nil)
	}
	for _, t := range sf.Permissions.Grants {
		_ = c.SurfaceAction(context.Background(), sess, "permissions", "revoke", map[string]string{"tool": t})
	}
}

// carrierListExtensions fetches the extensions surface and inverts the wire
// rollup back into the dialog's ExtInfo shape. Running/gated derive from
// Status (the rollup is exact: running wins, so status "running" ⇔ Running);
// the log/config affordance flags ride the wire, and their dialogs work when
// the host wired the closures (the in-process entry does — logs and the form
// are local reads; applying a saved config rides the surface's config action).
func (i *Interactive) carrierListExtensions() []ExtInfo {
	sf, err := i.cfg.Carrier.Surface(context.Background(), i.carrierSession(), "extensions")
	if err != nil || sf.Extensions == nil {
		return nil
	}
	out := make([]ExtInfo, 0, len(sf.Extensions.Extensions))
	for _, e := range sf.Extensions.Extensions {
		out = append(out, ExtInfo{
			Name:               e.Name,
			Version:            e.Version,
			Language:           e.Language,
			Description:        e.Description,
			Scope:              e.Scope,
			GlobalEnabled:      e.GlobalEnabled,
			ProjectDisabled:    e.ProjectDisabled,
			UserConfigDisabled: e.UserConfigDisabled,
			ProjectGated:       e.Status == "gated",
			Effective:          e.Enabled,
			Running:            e.Status == "running",
			Tools:              e.Tools,
			Commands:           e.Commands,
			LastLog:            e.Note,
			HasConfig:          e.HasConfig,
			HasLog:             e.HasLog,
		})
	}
	return out
}

// carrierExtConfigFields pulls one extension's config form off the extensions
// surface.
//
// The form used to be built here from local disk, which is correct only when
// the terminal and the daemon are the same process. Attached to a remote
// daemon it read THIS machine's manifests and THIS machine's config.json —
// the wrong filesystem, answering about the wrong extensions — so the hooks
// were simply left unwired and the form was unavailable. Now the host builds
// it and this renders what it is handed, which is the same thing the browser
// gets.
func (i *Interactive) carrierExtConfigFields(name string) []dialogs.ConfigField {
	sf, err := i.cfg.Carrier.Surface(context.Background(), i.carrierSession(), "extensions")
	if err != nil || sf.Extensions == nil {
		return nil
	}
	for _, e := range sf.Extensions.Extensions {
		if e.Name != name {
			continue
		}
		out := make([]dialogs.ConfigField, 0, len(e.Config))
		for _, f := range e.Config {
			out = append(out, dialogs.ConfigField{
				Key:         f.Key,
				Label:       f.Label,
				Type:        f.Type,
				Description: f.Description,
				Required:    f.Required,
				Secret:      f.Secret,
				Options:     f.Options,
				Saved:       f.Saved,
				Default:     f.Default,
				HasSaved:    f.HasSaved,
			})
		}
		return out
	}
	return nil
}

// applyCarrierExtConfig submits a form through the extensions surface. The
// daemon types the values against the schema and persists them, then pushes
// them to the running extension — one write, by the process that owns the file.
func (i *Interactive) applyCarrierExtConfig(name string, values map[string]string) error {
	raw, err := json.Marshal(values)
	if err != nil {
		return err
	}
	return i.cfg.Carrier.SurfaceAction(context.Background(), i.carrierSession(), "extensions", "set_config",
		map[string]string{"name": name, "values": string(raw)})
}

// applyCarrierExtensionToggle persists + applies an extension toggle through
// the extensions surface (scope global = manifest, project = config disable
// list; the daemon starts/stops the subprocess and rebuilds the tool set).
func (i *Interactive) applyCarrierExtensionToggle(act dialogs.ExtensionsAction) {
	scope := "project"
	if act.ToggleGlobal {
		scope = "global"
	}
	err := i.cfg.Carrier.SurfaceAction(context.Background(), i.carrierSession(), "extensions", "toggle",
		map[string]string{"name": act.Name, "enabled": strconv.FormatBool(act.On), "scope": scope})
	if err != nil {
		i.setStatusErr(err.Error())
	} else {
		where := "globally"
		if scope == "project" {
			where = "for this project"
		}
		state := "enabled"
		if !act.On {
			state = "disabled"
		}
		i.setStatusOK(act.Name + " " + state + " " + where)
	}
	if i.extensionsDialog != nil {
		i.extensionsDialog.SetItems(i.carrierListExtensions())
	}
	i.invalidate()
}

// carrierListMCP mirrors carrierListExtensions for the MCP pane.
func (i *Interactive) carrierListMCP() []MCPInfo {
	sf, err := i.cfg.Carrier.Surface(context.Background(), i.carrierSession(), "mcp")
	if err != nil || sf.MCP == nil {
		return nil
	}
	out := make([]MCPInfo, 0, len(sf.MCP.Servers))
	for _, m := range sf.MCP.Servers {
		out = append(out, MCPInfo{
			Name:            m.Name,
			Scope:           m.Scope,
			Description:     m.Description,
			UserDisabled:    m.UserDisabled,
			ProjectDisabled: m.ProjectDisabled,
			ProjectGated:    m.Status == "gated",
			Effective:       m.Enabled,
			Connected:       m.Connected,
			Tools:           m.Tools,
			StartupError:    m.Note,
		})
	}
	return out
}

// applyCarrierMCPToggle persists + applies an MCP toggle through the mcp
// surface (the daemon serializes StartOne/StopOne and rebuilds every live
// session's tools — servers are workspace-global).
func (i *Interactive) applyCarrierMCPToggle(act dialogs.MCPAction) {
	scope := "global"
	if act.ToggleProject {
		scope = "project"
	}
	err := i.cfg.Carrier.SurfaceAction(context.Background(), i.carrierSession(), "mcp", "toggle",
		map[string]string{"name": act.Name, "enabled": strconv.FormatBool(act.On), "scope": scope})
	if err != nil {
		i.setStatusErr(err.Error())
	} else {
		where := "globally"
		if scope == "project" {
			where = "for this project"
		}
		state := "enabled"
		if !act.On {
			state = "disabled"
		}
		i.setStatusOK(act.Name + " " + state + " " + where)
	}
	if i.mcpDialog != nil {
		i.mcpDialog.SetItems(i.carrierListMCP())
	}
	i.invalidate()
}

// carrierTaskSnapshot serves the /swarm dashboard's per-frame snapshot reads
// from the cached tasks surface, fetching only when the daemon signalled a
// change (surface_updated "tasks") or the cache was invalidated (dialog open,
// after an action). The dialog consumes swarm.AgentSnapshot, so the wire view
// maps back onto it — one renderer, two data sources, like /context.
func (i *Interactive) carrierTaskSnapshot() []swarm.AgentSnapshot {
	i.mu.Lock()
	stale := i.carrierTasksStale || i.carrierTaskRows == nil
	rows := i.carrierTaskRows
	i.mu.Unlock()
	if stale {
		// Fill off the render path: the status bar's swarm glance and the
		// open dashboard read this per frame, and on an attached carrier the
		// surface read is a network round-trip a frame must not block on.
		// The fill's invalidate repaints with the fresh rows.
		go i.fetchCarrierTasks()
	}
	return rows
}

// fetchCarrierTasks fills the tasks cache from the surface; at most one fill
// runs at a time (concurrent calls no-op). On failure the cache settles on
// the last good view — or an empty (non-nil) one, so a daemon that doesn't
// serve the surface isn't re-fetched every frame; the next change signal or
// dialog open marks the cache stale and retries.
func (i *Interactive) fetchCarrierTasks() {
	i.mu.Lock()
	if i.carrierTasksFetching {
		i.mu.Unlock()
		return
	}
	i.carrierTasksFetching = true
	i.mu.Unlock()

	sf, err := i.cfg.Carrier.Surface(context.Background(), i.carrierSession(), "tasks")
	fetched := err == nil && sf.Tasks != nil
	fresh := []swarm.AgentSnapshot{}
	if fetched {
		for _, t := range sf.Tasks.Tasks {
			fresh = append(fresh, taskInfoSnapshot(t))
		}
	}
	i.mu.Lock()
	i.carrierTasksFetching = false
	i.carrierTasksStale = false
	if fetched || i.carrierTaskRows == nil {
		i.carrierTaskRows = fresh
	}
	i.mu.Unlock()
	if fetched {
		i.invalidate()
	}
}

// taskInfoSnapshot maps the wire task view back onto the dialog's native row
// type. Times ride RFC 3339; a parse failure leaves the zero time, which the
// dialog renders as "no age" rather than a wrong one.
func taskInfoSnapshot(t ctrlproto.TaskInfo) swarm.AgentSnapshot {
	started, _ := time.Parse(time.RFC3339, t.Started)
	finished, _ := time.Parse(time.RFC3339, t.Finished)
	lastEvent, _ := time.Parse(time.RFC3339, t.LastEvent)
	return swarm.AgentSnapshot{
		ID:        t.ID,
		Task:      t.Task,
		Dir:       t.Dir,
		Status:    swarm.Status(t.Status),
		Activity:  t.Activity,
		Turns:     t.Turns,
		ToolCalls: t.ToolCalls,
		LastEvent: lastEvent,
		Working:   (t.Status == string(swarm.StatusPending) || t.Status == string(swarm.StatusRunning)) && !t.Idle,
		Started:   started,
		Finished:  finished,
		Err:       t.Err,
		Tail:      t.Tail,
		Lines:     t.Lines,
		Model:     t.Model,
		Provider:  t.Provider,
		Reasoning: t.Reasoning,
		Persona:   t.Persona,
		// Reconstruct the worker-shaped fields too, or an ATTACHED /swarm dialog
		// lies by omission relative to a local one: the dialog already renders
		// cost, and backend is what tells a Claude worker apart from a native
		// child. Both ride the wire (TaskInfo) — dropping them here was the
		// attach-fidelity gap the reverse mapping must not reopen.
		Backend: t.Backend,
		CostUSD: t.CostUSD,
	}
}

// invalidateCarrierTasks marks the tasks cache stale; the next snapshot read
// re-fetches from the surface.
func (i *Interactive) invalidateCarrierTasks() {
	i.mu.Lock()
	i.carrierTasksStale = true
	i.mu.Unlock()
}

// carrierTaskAction routes one /swarm verb (spawn/stop/remove/send/resume)
// through the tasks surface.
func (i *Interactive) carrierTaskAction(action string, args map[string]string) error {
	err := i.cfg.Carrier.SurfaceAction(context.Background(), i.carrierSession(), "tasks", action, args)
	if err == nil {
		i.invalidateCarrierTasks()
		return nil
	}
	// The wire flattens error values to text; recover the one sentinel the
	// dialog branches on (swarm.ErrNotReady → the "press R to resume" hint).
	if strings.Contains(err.Error(), swarm.ErrNotReady.Error()) {
		return swarm.ErrNotReady
	}
	return err
}

// carrierExtPanelPrefix is the surface-id namespace the daemon uses for
// extension-opened panels (workspace_surfaces.go panelSurfaceID: "ext:<ext>:<id>").
const carrierExtPanelPrefix = "ext:"

// syncCarrierExtPanel mirrors a daemon-side extension panel surface into the
// TUI's single panel overlay. Async (called off the pump) because it fetches
// the panel content; opens the overlay, or updates it in place when it is
// already the active panel so a fast-updating panel doesn't reset scroll.
// carrierPanelSurface records the mirrored surface id so the close check knows
// this overlay is daemon-backed (vs a command-result panel, which has none).
func (i *Interactive) syncCarrierExtPanel(sid string) {
	c, sess := i.cfg.Carrier, i.carrierSession()
	go func() {
		sf, err := c.Surface(context.Background(), sess, sid)
		if err != nil || sf.Panel == nil {
			return
		}
		ext := sf.Panel.Ext
		id := strings.TrimPrefix(sid, carrierExtPanelPrefix+ext+":")
		i.mu.Lock()
		if i.extPanel.Active() && i.extPanel.Ext() == ext && i.extPanel.ID() == id {
			i.extPanel.Update(sf.Title, sf.Panel.Lines, sf.Panel.Footer)
		} else {
			i.extPanel.Open(ext, id, sf.Title, sf.Panel.Lines, sf.Panel.Footer)
		}
		i.carrierPanelSurface = sid
		i.mu.Unlock()
		i.invalidate()
	}()
}

// checkCarrierExtPanelClosed closes the overlay when the daemon removed the
// extension panel it mirrors — paneClose broadcasts only surfaces_changed, no
// per-panel event. A no-op unless the overlay is showing a daemon-backed panel
// (carrierPanelSurface set); command-result panels have no surface and are left
// alone. Async (re-lists surfaces).
func (i *Interactive) checkCarrierExtPanelClosed() {
	i.mu.Lock()
	sid := i.carrierPanelSurface
	i.mu.Unlock()
	if sid == "" {
		return
	}
	c, sess := i.cfg.Carrier, i.carrierSession()
	go func() {
		metas, err := c.Surfaces(context.Background(), sess)
		if err != nil {
			return
		}
		for _, m := range metas {
			if m.ID == sid {
				return // still open
			}
		}
		// The extension closed it daemon-side; drop the overlay (no SendPanelClose
		// — the ext already closed it). Guard against a racing re-open.
		i.mu.Lock()
		if i.carrierPanelSurface == sid {
			i.extPanel.Close()
			i.carrierPanelSurface = ""
		}
		i.mu.Unlock()
		i.invalidate()
	}()
}

// --- pump-owned transcript (Stage 4: rendering without the crutch) ---

// setCarrierTranscript replaces the pump transcript from a snapshot — the
// wire's authoritative resync points (every subscribe; the daemon re-
// broadcasts one after compact, auto-compact, and clear).
func (i *Interactive) setCarrierTranscript(msgs []core.WireMessage) {
	out := make([]provider.Message, 0, len(msgs))
	for _, m := range msgs {
		out = append(out, core.MessageFromWire(m))
	}
	i.mu.Lock()
	i.carrierMessages = out
	i.carrierMessagesRev++
	// Re-validate the history the user paged in behind the compaction divider. A
	// snapshot lands at the end of EVERY turn, not just on open, so without this a
	// user would reveal an hour of scrollback, send one message, and watch it go.
	// Kept when the divider is still the same checkpoint; dropped when it is not,
	// because auto-compact fires at turn end — exactly when a snapshot arrives.
	i.resetRevealForTranscript(out)
	// This binding's first snapshot resolves the tail cap: a resumed
	// multi-thousand-message session must not block the first paint on
	// rendering every prior turn. Only the first — a later snapshot
	// (compact, clear, a reconnect's resubscribe) must not re-cap a
	// transcript the user has since scrolled open.
	if i.carrierTailArmed {
		i.carrierTailArmed = false
		i.carrierTailPending = 0
		if len(out) > initialResumeTailLimit {
			i.carrierTailPending = initialResumeTailLimit
		}
	}
	i.mu.Unlock()
}

// armCarrierBind arms everything a fresh binding's FIRST snapshot must decide:
// the first-paint tail cap, and the seed for the cost/context meters. Later
// snapshots (compact, clear, a reconnect's resubscribe) must do neither — one
// would collapse a transcript the user scrolled open, the other would re-anchor
// the $/hr epoch mid-session. Caller holds i.mu.
func (i *Interactive) armCarrierBind() {
	i.carrierTailArmed = true
	i.carrierTailPending = -1
	i.carrierSeedArmed = true
	i.carrierChatArmed = true
	i.carrierGhostArmed = true
	i.carrierDraftArmed = true
	i.carrierResumeArmed = true
}

// retractOfferOnBind drops a standing idle offer when a fresh binding's first
// snapshot lands, and does nothing on every later one (see carrierGhostArmed).
//
// The editor is MAIN-LOOP-ONLY state: Editor.Render reads it on the main loop
// without a lock, and the Editor has none of its own. This runs on the pump
// goroutine, so the retract is marshalled with runOnMain — the same treatment
// restoreWithdrawnPrompt gets, for the same reason.
//
// 🪤 This used to live in SwitchCarrierSession, writing the editor straight from
// whichever goroutine asked for the switch (cli_ctrlproto's resume and
// new-session paths, interactive_auth). That is a data race against the
// renderer, and it is a quiet one: a full local `go test -race ./...` was green
// twice and CI still caught it, because the write sits between two locks that
// order it against the renderer in almost every interleaving.
func (i *Interactive) retractOfferOnBind() {
	i.mu.Lock()
	armed := i.carrierGhostArmed
	i.carrierGhostArmed = false
	i.mu.Unlock()
	if !armed {
		return
	}
	i.runOnMain(func() { i.ed.SetGhost("") })
}

// hintResumeOnBind says so, once per binding, when the transcript a fresh
// binding just loaded is waiting on the model rather than on the user. It is the
// discoverability half of /continue, and it exists because the moment you need
// that command is the moment you cannot go looking for it: the session shows
// your message, nothing is running, and nothing says why.
//
// It only ever writes a status line. Nothing is sent and nothing is spent, which
// was the deliberate choice: a resume costs tokens, so it stays the user's to
// make. See carrierResumeArmed for why this is per binding and not per snapshot.
func (i *Interactive) hintResumeOnBind() {
	i.mu.Lock()
	armed := i.carrierResumeArmed
	i.carrierResumeArmed = false
	msgs := i.carrierMessages
	i.mu.Unlock()
	if !armed {
		return
	}
	switch core.ResumeStateOf(msgs) {
	case core.ResumeAfterCutShort:
		i.setStatusOK(i18n.T("the last reply stopped partway. type /continue to finish it"))
	case core.ResumeAfterUser, core.ResumeAfterTools:
		i.setStatusOK(i18n.T("the last turn ended without a reply. type /continue to ask for it again"))
	}
}

// noteSessionMeta captures the per-frame session metadata off a full
// SessionInfo (see the carrierSessPath field group). Unlike seedSessionMeters
// it is NOT bind-armed: every snapshot and session_updated refreshes it, so a
// model switch or rename that happened while this client was disconnected
// lands with the resubscribe's snapshot.
func (i *Interactive) noteSessionMeta(info ctrlproto.SessionInfo) {
	i.mu.Lock()
	i.noteSessionMetaLocked(info)
	i.mu.Unlock()
}

// noteSessionMetaLocked is noteSessionMeta for callers already holding i.mu.
// Every producer broadcasts the whole s.info(), never a partial — adopt
// unconditionally (ContextWindow 0 means the daemon doesn't know the model;
// the render falls back to the local catalog).
func (i *Interactive) noteSessionMetaLocked(info ctrlproto.SessionInfo) {
	if info.Path != "" {
		i.carrierSessPath = info.Path
	}
	i.carrierCtxWindow = info.ContextWindow
	i.carrierSubscription = info.Subscription
	// Adopted here rather than only where /thinking writes it, so an override
	// set from another surface (the web panel, another attached client) reaches
	// this status bar on the next snapshot instead of never.
	i.carrierReasoning = info.Reasoning
}

// CarrierSessionPath is the bound session's transcript path as the wire last
// reported it — the attach entry point's CurrentSessionPath reads this cache
// instead of a resume round-trip per status-bar frame.
func (i *Interactive) CarrierSessionPath() string {
	i.mu.Lock()
	defer i.mu.Unlock()
	return i.carrierSessPath
}

// SetCarrierJailed mirrors the daemon's sandbox lock into the status bar's
// jailed badge. Called by the attach entry point from each server hello, so a
// daemon restarted with a different jail flag re-seeds on reconnect.
func (i *Interactive) SetCarrierJailed(v bool) {
	i.mu.Lock()
	i.carrierPermGen++
	changed := i.carrierJailed != v
	i.carrierJailed = v
	i.mu.Unlock()
	if changed {
		i.invalidate()
	}
}

// beginCarrierPermMutation invalidates any in-flight permissions fetches that
// started before a local /jail or /unjail RPC.
func (i *Interactive) beginCarrierPermMutation() uint64 {
	i.mu.Lock()
	i.carrierPermGen++
	gen := i.carrierPermGen
	i.mu.Unlock()
	return gen
}

// commitCarrierPermMutation records the daemon's result from a local /jail or
// /unjail RPC and bumps the generation so any fetch that started before or
// during the RPC cannot later overwrite it with pre-mutation state. If another
// fetch or update began while the RPC was in flight (for example from a sibling
// client), it also kicks a post-mutation refresh to converge to the daemon's
// final state.
func (i *Interactive) commitCarrierPermMutation(beforeGen uint64, jailed bool, roots []string) {
	i.mu.Lock()
	raced := i.carrierPermGen != beforeGen
	i.carrierPermGen++
	i.carrierJailed = jailed
	if jailed {
		i.carrierSandboxRoots = append([]string(nil), roots...)
	} else {
		i.carrierSandboxRoots = nil
	}
	i.mu.Unlock()
	if raced {
		go i.refreshCarrierPermissions()
	}
}

// openLoginDialog opens the /login picker with provider credential status read
// from the daemon's AuthProviders verb (so remote attach reflects the daemon's
// credentials rather than local client disk).
func (i *Interactive) openLoginDialog() {
	i.dialog.OpenWithStatus(i.carrierAuthStatus())
}

func (i *Interactive) carrierAuthStatus() map[string]string {
	c := i.cfg.Carrier
	if c == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	pv, err := c.AuthProviders(ctx)
	if err != nil {
		return nil
	}
	status := make(map[string]string, len(pv.Providers))
	for _, p := range pv.Providers {
		if p.Method != "" {
			status[p.ID] = p.Method
		}
	}
	return status
}

// refreshCarrierPermissions fetches the permissions surface to keep the
// mirrored sandbox lock and writable roots current across /jail, /unjail,
// reconnects, and sibling clients. A generation check discards any response
// overtaken by a newer refresh or local sandbox mutation.
func (i *Interactive) refreshCarrierPermissions() {
	c, sess := i.cfg.Carrier, i.carrierSession()
	if c == nil {
		return
	}
	i.mu.Lock()
	i.carrierPermGen++
	gen := i.carrierPermGen
	i.mu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	sf, err := c.Surface(ctx, sess, "permissions")
	if err != nil || sf.Permissions == nil {
		return
	}
	roots := append([]string(nil), sf.Permissions.WritableRoots...)
	i.mu.Lock()
	if i.carrierPermGen != gen {
		i.mu.Unlock()
		return
	}
	changed := i.carrierJailed != sf.Permissions.Jailed || !slices.Equal(i.carrierSandboxRoots, roots)
	i.carrierJailed = sf.Permissions.Jailed
	i.carrierSandboxRoots = roots
	i.mu.Unlock()
	if changed {
		i.invalidate()
	}
}

// refreshCarrierCommands fetches the "commands" surface so slash autocomplete
// and extension command dispatch see the daemon's live extension command set.
// Responses from an earlier session binding or an overtaken fetch are discarded.
func (i *Interactive) refreshCarrierCommands() {
	c := i.cfg.Carrier
	if c == nil {
		return
	}
	i.mu.Lock()
	sess := i.cfg.CarrierSession
	i.carrierCommandsGen++
	gen := i.carrierCommandsGen
	i.mu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	sf, err := c.Surface(ctx, sess, "commands")
	var cmds []ctrlproto.CommandEntry
	if err == nil && sf.Commands != nil {
		cmds = append([]ctrlproto.CommandEntry(nil), sf.Commands.Commands...)
	}
	i.mu.Lock()
	if i.carrierCommandsGen != gen || i.cfg.CarrierSession != sess {
		i.mu.Unlock()
		return
	}
	changed := !slices.Equal(i.carrierCommands, cmds)
	i.carrierCommands = cmds
	i.mu.Unlock()
	if changed {
		i.invalidate()
	}
}

// refreshCarrierStatusSegments fetches the "status" surface so the status bar
// renders extension-contributed segments identically in local and attach modes.
// Responses from an earlier session binding or an overtaken fetch are discarded.
func (i *Interactive) refreshCarrierStatusSegments() {
	c := i.cfg.Carrier
	if c == nil {
		return
	}
	i.mu.Lock()
	sess := i.cfg.CarrierSession
	i.carrierStatusGen++
	gen := i.carrierStatusGen
	i.mu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	sf, err := c.Surface(ctx, sess, "status")
	var segs []string
	if err == nil && sf.Panel != nil {
		segs = append([]string(nil), sf.Panel.Lines...)
	}
	i.mu.Lock()
	if i.carrierStatusGen != gen || i.cfg.CarrierSession != sess {
		i.mu.Unlock()
		return
	}
	changed := !slices.Equal(i.carrierStatusSegments, segs)
	i.carrierStatusSegments = segs
	i.mu.Unlock()
	if changed {
		i.invalidate()
	}
}

// beginCarrierSkillsFetch atomically captures the bound session and allocates a
// generation token for a skill-catalog RPC so stale or cross-session responses
// are discarded by setCarrierSkillCompletionsFor.
func (i *Interactive) beginCarrierSkillsFetch() (string, uint64) {
	i.mu.Lock()
	sess := i.cfg.CarrierSession
	i.carrierSkillsGen++
	gen := i.carrierSkillsGen
	i.mu.Unlock()
	return sess, gen
}

// refreshCarrierSkills fetches the session's live in-memory skill catalog so
// `/skill <tab>` completions stay populated without per-render RPCs.
func (i *Interactive) refreshCarrierSkills() {
	c := i.cfg.Carrier
	if c == nil {
		return
	}
	sc, ok := c.(ctrlproto.SkillsController)
	if !ok {
		return
	}
	sess, gen := i.beginCarrierSkillsFetch()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	res, err := sc.ListSkills(ctx, sess)
	if err != nil {
		return
	}
	i.setCarrierSkillCompletionsFor(sess, gen, skillCompletionsFromCatalog(fromWireSkills(res.Skills)))
}

func (i *Interactive) setCarrierSkillCompletionsFor(sess string, gen uint64, comps []SkillCompletion) {
	i.mu.Lock()
	if i.carrierSkillsGen != gen || i.cfg.CarrierSession != sess {
		i.mu.Unlock()
		return
	}
	changed := !slices.Equal(i.carrierSkillCompletions, comps)
	i.carrierSkillCompletions = comps
	i.mu.Unlock()
	if changed {
		i.invalidate()
	}
}

func (i *Interactive) carrierCommandsSnapshot() []ctrlproto.CommandEntry {
	i.mu.Lock()
	defer i.mu.Unlock()
	return append([]ctrlproto.CommandEntry(nil), i.carrierCommands...)
}

func (i *Interactive) carrierSkillCompletionsSnapshot() []SkillCompletion {
	i.mu.Lock()
	defer i.mu.Unlock()
	return append([]SkillCompletion(nil), i.carrierSkillCompletions...)
}

func (i *Interactive) hasExtensionCommand(name string) bool {
	if name == "" {
		return false
	}
	i.mu.Lock()
	cmds := i.carrierCommands
	i.mu.Unlock()
	for _, c := range cmds {
		if c.Name == name {
			return true
		}
	}
	// If the async snapshot fill hasn't landed yet (or a command was just
	// registered), refresh once synchronously before rejecting as unknown.
	if len(cmds) == 0 && i.cfg.Carrier != nil {
		i.refreshCarrierCommands()
		i.mu.Lock()
		cmds = i.carrierCommands
		i.mu.Unlock()
		for _, c := range cmds {
			if c.Name == name {
				return true
			}
		}
	}
	return false
}

// seedSessionMeters hydrates the cumulative-cost and context-token gauges from
// the binding's first snapshot. Both used to be read off the crutch agent
// (Cost(), LastTurnUsage()) at construction and on session load; the wire has
// carried them on SessionInfo all along, and the TUI discarded it. Per-turn
// updates already ride the usage events.
func (i *Interactive) seedSessionMeters(info ctrlproto.SessionInfo) {
	i.mu.Lock()
	defer i.mu.Unlock()
	if !i.carrierSeedArmed {
		return
	}
	i.carrierSeedArmed = false
	i.cumUsage = usageFromWire(&info.Usage)
	i.lastCtxInput = info.ContextTokens
	// The bound session's historical cost is the new burn-rate base; only
	// spend from this instant counts toward $/hr.
	i.costBase = i.cumUsage.CostUSD
	i.costBaseAt = time.Now()
}

// adoptContextTokens re-seeds the context gauge alone from a snapshot's
// SessionInfo. The bind-armed half of seedSessionMeters, split out because the
// two have different lifetimes: the cost baseline may be taken ONCE per
// binding (re-taking it restarts the $/hr clock and hides the session's spend),
// while the context figure must be re-taken every time the transcript is
// replaced under the client.
//
// n is adopted verbatim, zero included. Zero is a real answer here — it is what
// an emptied conversation reports — and a "only if non-zero" guard would make
// /clear the one case the gauge could never follow.
func (i *Interactive) adoptContextTokens(n int) {
	i.mu.Lock()
	i.lastCtxInput = n
	i.mu.Unlock()
}

// ---- prompt-readiness gate ----

// ready reports whether the bound session can accept a prompt.
func (i *Interactive) ready() bool {
	i.mu.Lock()
	defer i.mu.Unlock()
	return i.carrierReady
}

// setReady opens or closes the prompt gate (login, logout, session switch).
func (i *Interactive) setReady(v bool) {
	i.mu.Lock()
	i.carrierReady = v
	i.mu.Unlock()
}

// setReadyLocked is setReady for callers already holding i.mu.
func (i *Interactive) setReadyLocked(v bool) { i.carrierReady = v }

// ---- queue mirror ----
//
// The daemon owns the pending queue and broadcasts the whole list on every
// mutation (queue_updated) and in every snapshot, so the TUI mirrors rather
// than tracks. Mutations go back through SetQueue and return as a broadcast.

// setCarrierQueue replaces the mirrored queue from a snapshot or a
// queue_updated event.
//
// sources names the writer of each text by position. A list of another length
// is not this queue's list, so the mirror then reads every entry as typed.
func (i *Interactive) setCarrierQueue(texts, sources []string) {
	if len(sources) != len(texts) {
		sources = nil
	}
	i.mu.Lock()
	i.carrierQueued = append([]string(nil), texts...)
	i.carrierQueuedSources = append([]string(nil), sources...)
	i.mu.Unlock()
}

// queuedChip is one mirrored queue entry for the render pass. source is empty
// for a text that a person typed.
type queuedChip struct {
	text   string
	source string
}

// carrierQueuedList copies the mirrored queue for the render pass.
func (i *Interactive) carrierQueuedList() []queuedChip {
	i.mu.Lock()
	defer i.mu.Unlock()
	out := make([]queuedChip, len(i.carrierQueued))
	for n, text := range i.carrierQueued {
		out[n].text = text
		if n < len(i.carrierQueuedSources) {
			out[n].source = i.carrierQueuedSources[n]
		}
	}
	return out
}

// carrierQueuedCount reports how many prompts wait for a turn slot.
func (i *Interactive) carrierQueuedCount() int {
	i.mu.Lock()
	defer i.mu.Unlock()
	return len(i.carrierQueued)
}

// clearCarrierQueue drops every queued prompt (ctrl+c on an idle session).
// The daemon's broadcast is what updates the mirror.
func (i *Interactive) clearCarrierQueue() {
	if i.carrierQueuedCount() == 0 {
		return
	}
	if err := i.cfg.Carrier.SetQueue(context.Background(), i.carrierSession(), ctrlproto.QueueSetParams{}); err != nil {
		i.setStatusErr(err.Error())
	}
}

// popCarrierQueue peels the most recently queued prompt off the tail and
// returns it, so alt+up can put it back in the editor. The mirror gives the
// text; SetQueue commits the shortened list, and its broadcast reconciles.
//
// It takes the newest text that a person typed. A text that terva queued is
// not the person's draft, so it stays in the queue, in its place.
func (i *Interactive) popCarrierQueue() (string, bool) {
	i.mu.Lock()
	at := -1
	for n := len(i.carrierQueued) - 1; n >= 0; n-- {
		if n >= len(i.carrierQueuedSources) || i.carrierQueuedSources[n] == "" {
			at = n
			break
		}
	}
	if at < 0 {
		i.mu.Unlock()
		return "", false
	}
	text := i.carrierQueued[at]
	// 🔑 The sources go back with the texts. They say which entries stay, so
	// that a recap whose text equals the popped one keeps its writer.
	var rest ctrlproto.QueueSetParams
	for n, queued := range i.carrierQueued {
		if n == at {
			continue
		}
		source := ""
		if n < len(i.carrierQueuedSources) {
			source = i.carrierQueuedSources[n]
		}
		rest.Texts = append(rest.Texts, queued)
		rest.Sources = append(rest.Sources, source)
	}
	i.mu.Unlock()

	if err := i.cfg.Carrier.SetQueue(context.Background(), i.carrierSession(), rest); err != nil {
		i.setStatusErr(err.Error())
		return "", false
	}
	return text, true
}

// sendCarrierQueued asks the daemon to deliver queued entries now, ahead of
// the running turn. n counts the chips from one, as the screen numbers them,
// and zero names the whole queue. It reports whether the daemon took the
// request, and the daemon's broadcast is what updates the mirror.
//
// The call names the text beside the index. The mirror can be one broadcast
// behind the queue, and the daemon then refuses with no harm done.
func (i *Interactive) sendCarrierQueued(n int) bool {
	i.mu.Lock()
	count := len(i.carrierQueued)
	p := ctrlproto.QueueSendParams{All: n == 0}
	if n >= 1 && n <= count {
		p.Index, p.Text = n-1, i.carrierQueued[n-1]
	}
	i.mu.Unlock()
	switch {
	case count == 0:
		i.setStatusErr(i18n.T("no message is queued"))
		return false
	case n < 0 || n > count:
		i.setStatusErr(i18n.T("no queued message has the number %d", n))
		return false
	}
	if err := i.cfg.Carrier.SendQueued(context.Background(), i.carrierSession(), p); err != nil {
		i.setStatusErr(err.Error())
		return false
	}
	// The daemon stops the turn for the send. A dialog that waits on that
	// turn must close, as it does for esc, or the turn cannot end.
	i.confirmDialog.CancelAll("turn cancelled")
	i.questionDialog.CancelAll()
	return true
}

// takeCarrierTailLimit hands the resolved tail cap to the render pass, once.
// i.view belongs to the main goroutine; the pump only ever computes the value.
func (i *Interactive) takeCarrierTailLimit() (limit int, ok bool) {
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.carrierTailPending < 0 {
		return 0, false
	}
	limit, i.carrierTailPending = i.carrierTailPending, -1
	return limit, true
}

// appendCarrierMessage appends one full transcript message (the user_message
// event carries the whole WireMessage). Takes i.mu — for handleCarrierEvent
// call sites; handleWireEvent (which holds i.mu for its body) uses the Locked
// variant directly.
func (i *Interactive) appendCarrierMessage(w *core.WireMessage) {
	if w == nil {
		return
	}
	m := core.MessageFromWire(*w)
	i.mu.Lock()
	i.appendCarrierMessageLocked(m)
	i.mu.Unlock()
}

// appendCarrierMessageLocked appends one transcript message. Caller holds i.mu.
func (i *Interactive) appendCarrierMessageLocked(m provider.Message) {
	i.carrierMessages = append(i.carrierMessages, m)
	i.carrierMessagesRev++
}

// appendCarrierToolResultLocked folds one tool_result event into the trailing
// RoleTool message, reproducing core.Agent's per-step batching (executeTools
// appends ONE tool-results message per step): consecutive results extend the
// trailing RoleTool message; the first result after an assistant message
// starts a fresh one, and any message append seals it. Caller holds i.mu
// (handleWireEvent).
func (i *Interactive) appendCarrierToolResultLocked(ev ctrlproto.Event) {
	block := provider.ToolResultBlock{
		CallID:  ev.ID,
		IsError: ev.IsError,
		Content: core.ContentFromWire(ev.Result),
	}
	if n := len(i.carrierMessages); n > 0 && i.carrierMessages[n-1].Role == provider.RoleTool {
		i.carrierMessages[n-1].Content = append(i.carrierMessages[n-1].Content, block)
	} else {
		i.carrierMessages = append(i.carrierMessages, provider.Message{
			Role:    provider.RoleTool,
			Content: []provider.Content{block},
		})
	}
	appendSharesLocked(&i.carrierMessages[len(i.carrierMessages)-1], ev.Shared)
	i.carrierMessagesRev++
}

// appendSharesLocked records the files this tool_result published onto the
// tool-role message it folded into, in the Meta key the agent loop uses on the
// server side (core.MetaShared). The renderer reads the message, not the event,
// because the live tool-call overlay is suppressed the moment a result reaches
// the transcript — a card hung off the overlay would flash and vanish.
//
// It MERGES rather than assigns: one tool-role message batches a whole step's
// results, so the second share of a step would otherwise erase the first. Each
// record carries its own CallID (stamped by the loop), which is what lets the
// renderer put each card under the row that produced it.
//
// A message that shared nothing keeps its nil Meta, matching executeTools: an
// empty bag is a claim about the turn that isn't true.
func appendSharesLocked(m *provider.Message, shared []core.SharedFile) {
	if len(shared) == 0 {
		return
	}
	var have []core.SharedFile
	if raw := m.Meta[core.MetaShared]; raw != "" {
		// A record we cannot re-read is one we drop rather than one we fail the
		// transcript over; the same trade core.messageToWire makes.
		_ = json.Unmarshal([]byte(raw), &have)
	}
	raw, err := json.Marshal(append(have, shared...))
	if err != nil {
		return
	}
	if m.Meta == nil {
		m.Meta = map[string]string{}
	}
	m.Meta[core.MetaShared] = string(raw)
}

// carrierTranscript returns the pump transcript for the render pass. The
// message headers are copied under the lock because the tool-result fold
// mutates the trailing message's Content field in place — a frame must hold
// its own struct copies, same contract as the legacy path's agent.Messages().
func (i *Interactive) carrierTranscript() []provider.Message {
	i.mu.Lock()
	defer i.mu.Unlock()
	return i.carrierTranscriptLocked()
}

// carrierTranscriptLocked is carrierTranscript for callers already holding
// i.mu — the session-swap paths mirror the transcript into the view under the
// same hold that resets the rest of the per-session state.
func (i *Interactive) carrierTranscriptLocked() []provider.Message {
	return append([]provider.Message(nil), i.carrierMessages...)
}

// carrierTranscriptRev returns just the transcript revision (the render
// cache key reads it every frame; no copy needed).
func (i *Interactive) carrierTranscriptRev() int {
	i.mu.Lock()
	defer i.mu.Unlock()
	return i.carrierMessagesRev
}

// toCtrlImages converts attached images to the wire's inbound form (the
// inverse of the workspace's toImageBlocks).
func toCtrlImages(imgs []provider.ImageBlock) []ctrlproto.Image {
	if len(imgs) == 0 {
		return nil
	}
	out := make([]ctrlproto.Image, 0, len(imgs))
	for _, im := range imgs {
		out = append(out, ctrlproto.Image{MimeType: im.MimeType, Data: im.Data})
	}
	return out
}

// handleWireEvent applies one ctrlproto event to the TUI's live render state,
// mirroring handleEvent. Conversation events (streaming, tool display, usage,
// turn boundaries) are handled here; handleCarrierEvent routes lifecycle and
// control events before falling through to this switch.
func (i *Interactive) handleWireEvent(ev ctrlproto.Event) {
	i.mu.Lock()
	defer i.mu.Unlock()
	switch ev.Type {
	case "assistant_start":
		// Fires at the top of every turn (incl. follow-ups after tool use):
		// arm the typewriter and clear the live tool overlay, whose tools are
		// now folded into the finalized transcript.
		i.turns.BeginAssistant()
		i.toolCalls = map[string]*tui.ToolCallView{}
		i.toolOrder = nil
		i.reasoning = ""
	case "text_delta":
		i.turns.AppendDelta(ev.Delta)
	case "reasoning_delta":
		// Ephemeral by construction: accumulated here and rendered from here,
		// never handed to i.turns. Nothing about it can reach scrollback.
		i.reasoning += ev.Delta
	case "assistant_message":
		// The daemon transcript gained the finalized reply (with its tool_use
		// and reasoning blocks): mirror it into the pump transcript — the
		// same instant the legacy path's agent promotes it, so the pacer's
		// hide-the-last-message logic keeps its semantics. Persistence and the
		// chat mirror are both Workspace-owned.
		if ev.Message != nil {
			i.appendCarrierMessageLocked(core.MessageFromWire(*ev.Message))
		}
		if i.turns.FinishMessage() {
			return
		}
	case "tool_use_start":
		if _, exists := i.toolCalls[ev.ID]; !exists {
			i.toolCalls[ev.ID] = &tui.ToolCallView{ID: ev.ID, Name: ev.Name, Streaming: true}
			i.toolOrder = append(i.toolOrder, ev.ID)
			i.turns.GateTool(ev.ID)
		}
	case "tool_use_args":
		if tc, ok := i.toolCalls[ev.ID]; ok {
			tc.RawJSONBuf += ev.Delta
			if p, pok, _ := tui.ExtractPartialStringField(tc.RawJSONBuf, "path"); pok {
				tc.LivePath = p
			} else if p, pok, _ := tui.ExtractPartialStringField(tc.RawJSONBuf, "file_path"); pok {
				tc.LivePath = p
			}
		}
	case "tool_use_end":
		if tc, ok := i.toolCalls[ev.ID]; ok {
			tc.Streaming = false
		}
	case "tool_call":
		if tc, ok := i.toolCalls[ev.ID]; ok {
			tc.Args = tui.ShortArgs(ev.Name, ev.Args)
			// Non-streaming path (a full tool_call with no prior arg deltas):
			// seed RawJSONBuf so the live body preview (e.g. the bash command)
			// has the args to render.
			if tc.RawJSONBuf == "" {
				tc.RawJSONBuf = string(ev.Args)
			}
			tc.Streaming = false
		} else {
			i.toolCalls[ev.ID] = &tui.ToolCallView{ID: ev.ID, Name: ev.Name, Args: tui.ShortArgs(ev.Name, ev.Args), RawJSONBuf: string(ev.Args)}
			i.toolOrder = append(i.toolOrder, ev.ID)
			i.turns.GateTool(ev.ID)
		}
	case "tool_result":
		// Fold into the pump transcript's per-step RoleTool message —
		// unconditionally, even when the live overlay never saw the call
		// (a mid-turn subscribe): the transcript row must exist either way.
		i.appendCarrierToolResultLocked(ev)
		if tc, ok := i.toolCalls[ev.ID]; ok {
			tc.Done = true
			tc.Error = ev.IsError
			tc.Result = wireBlocksText(ev.Result)
			// Tally the agent's line changes for the status bar's Δ segment —
			// the counts are first-class on the wire (lines_added/removed).
			if !ev.IsError {
				i.editsAdded += ev.LinesAdded
				i.editsRemoved += ev.LinesRemoved
			}
		}
	case "tool_progress":
		if tc, ok := i.toolCalls[ev.ID]; ok {
			tc.Progress = ev.Text
		}
	case "usage":
		if ev.Cumulative != nil {
			i.cumUsage = usageFromWire(ev.Cumulative)
		}
		if ev.Usage != nil && ev.Usage.Input > 0 {
			i.lastCtxInput = ev.Usage.Input + ev.Usage.CacheRead + ev.Usage.CacheWrite
		}
		// The provider client re-captures its subscription windows on every
		// call inside the turn; pull them so the meters appear while a long
		// turn streams instead of only at its end.
		i.refreshUsageThrottledLocked()
	case "user_message_rejected":
		// The rejection reason rides Text on the wire (Stage 0 enrichment).
		reason := ev.Text
		if reason == "" {
			reason = i18n.T("message blocked by extension")
		}
		i.statusErr = reason
		i.statusOK = ""
	case "turn_end":
		i.pokeGitProber()
		i.pokeStatusScripts()
		// The work it described is finished; leaving the last thought on screen
		// would read as a step still in progress.
		i.reasoning = ""
		switch ev.Stop {
		case string(provider.StopAborted):
			i.turns.ResetStream()
			i.statusErr = ""
			i.statusOK = i18n.T("cancelled")
			// The user pressed Esc. Answering that with "here is what to do
			// next" is the wrong read of the room. Locked variant: this
			// function holds i.mu across its whole body.
			i.spoilNextStepLocked()
		case string(provider.StopLength):
			i.statusErr = i18n.T("response hit the model's output-token limit and was cut off, ask it to continue")
			i.statusOK = ""
		}
	}
}

// wireBlocksText concatenates the text of every text block, newline-joined —
// the wire twin of the TextBlock loop the typed handlers run.
func wireBlocksText(blocks []core.WireBlock) string {
	var sb strings.Builder
	for _, c := range blocks {
		if c.Type != "text" {
			continue
		}
		if sb.Len() > 0 {
			sb.WriteString("\n")
		}
		sb.WriteString(c.Text)
	}
	return sb.String()
}

// clipQuote flattens a quoted stub to one line and caps it at max runes,
// with an ellipsis when it cut anything — for banners that quote what a
// guard refused without letting a pasted file take over the status line.
func clipQuote(s string, max int) string {
	s = strings.Join(strings.Fields(s), " ")
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max]) + "…"
}

// wireImageBlocks extracts the image attachments a full-form wire message
// carries (for the rescue picker's retry stash). A lean carrier delivers
// size-only image blocks — those are skipped, so the result is nil and the
// retry simply goes without attachments, as before.
func wireImageBlocks(blocks []core.WireBlock) []provider.ImageBlock {
	var out []provider.ImageBlock
	for _, c := range blocks {
		if c.Type == "image" && len(c.Data) > 0 {
			out = append(out, provider.ImageBlock{MimeType: c.MimeType, Data: c.Data})
		}
	}
	return out
}

// usageFromWire reconstructs provider.Usage from the wire form (the inverse of
// core's UsageToWire), so the status bar's usage picture is fed off the stream.
//
// Every field, including the ones nothing renders yet. It carried five of nine
// and called itself the inverse, which is the shape that turns a later addition
// into a silent wrong number: ImageOutputTokens is a SUBSET of OutputTokens
// billed at its own rate, 10-20x the text one, so a surface that reconstructed
// a Usage here and re-priced it would under-report an image turn by that
// factor. Nothing does today. The field is carried so that nothing has to
// notice before it can.
//
// TestTheUsageWireRoundTripCarriesEveryField enrolls new fields by itself
// rather than by anyone remembering to extend a fixture.
func usageFromWire(w *core.WireUsage) provider.Usage { return core.UsageFromWire(*w) }
