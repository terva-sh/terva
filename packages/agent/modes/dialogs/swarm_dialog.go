package dialogs

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"terva.sh/terva/packages/agent/modes/widgets"
	"terva.sh/terva/packages/agent/swarm"
	"terva.sh/terva/packages/i18n"
	"terva.sh/terva/packages/tui"
)

// SwarmDialog is the dashboard shown by /swarm (no argument) and
// /swarm list. It's a read-only window onto a *swarm.Swarm; the
// caller passes a snapshotter so the dialog never holds the swarm
// pointer or its lock.
//
// Keys (list view):
//
//	n          spawn a new agent (inline task prompt)
//	p          send a follow-up prompt to the selected agent
//	R          resume (restart) a detached / finished agent
//	m          move the selected agent to another model (model picker)
//	↑/↓        move cursor
//	enter      show transcript tail for the selected agent
//	k          kill (Stop) the selected running agent
//	r          remove a terminated agent (clears its state)
//	esc / q    close
//
// Keys (transcript view):
//
//	p          send a follow-up prompt to this agent (inline editor)
//	↑/↓/PgUp/PgDn/Home/End  scroll
//	esc / q    return to the list
type SwarmDialog struct {
	active   bool
	snapshot func() []swarm.AgentSnapshot
	stop     func(id string) error
	remove   func(id string) error
	// archive is installed by SetArchive rather than taken as an Open
	// parameter: Open and OpenViewing already carry seven positional callbacks
	// between them across ~40 call sites, and an optional one that no-ops when
	// nil reads better than an eighth every caller has to pass. Nil means the
	// key is simply not offered, which is right for a host with no swarm.
	archive func(id string) error
	// sweep runs the retention sweep on demand. Installed by SetSweep, for
	// SetArchive's reason. Nil means the key is not offered.
	//
	// It takes no id: the sweep decides its own scope from the configured
	// retention, and a per-row variant would just be 'a' with extra steps.
	//
	// It reports no count, because it cannot. The only live backend is the
	// carrier, whose surface actions carry no result payload (the same reason
	// a spawn's new id does not ride back). The list refetching with fewer
	// rows is the report.
	sweep func() error
	// spawn accepts an optional model + provider override (empty
	// strings mean "let the child resolve its own default"). The cli
	// adapter forwards these to swarm.Swarm.SpawnReq.
	spawn func(task, model, provider string) error
	// send delivers a follow-up user turn to a running agent's inbox.
	// Wired by Open(); when nil the inline 'p' shortcut is disabled.
	send func(id, text string) error
	// resume restarts a detached or terminated agent on its existing
	// session. Wired by Open(); when nil the inline 'R' shortcut is
	// disabled.
	resume func(id string) error
	// remodel restarts an agent on another model. Installed by SetRemodel,
	// for SetArchive's reason. Nil means the 'm' key is not offered.
	remodel func(id, model, provider string) error

	rows    []swarm.AgentSnapshot
	cursor  int
	viewing bool // when true, show full transcript of the selected row

	// transcriptSpin animates the busy hint shown above the inline
	// editor while the agent is mid-turn (status running, activity
	// anything other than idle). Same shape as the /btw spinner and
	// the main chat's busy line, so the user gets a consistent
	// "something's happening" signal. Lazily created on first
	// busy frame; reset by Open / Close.
	transcriptSpin *widgets.Spinner

	// spawning toggles the inline "enter task" editor. While true the
	// dialog captures keys into a real tui.Editor so swarm-new has the
	// same editing, paste, drag-drop file chips, and visual style as
	// the default input and /btw input.
	spawning    bool
	newTaskEd   *tui.Editor
	fileSuggest *widgets.FileSuggester
	cwd         string

	// pendingModel / pendingProvider are the model + provider every
	// freshly-spawned agent will be pinned to. They're seeded from
	// the host's currently-active model (via SetCurrentModel) at the
	// moment the user opens the dashboard, so swarm agents inherit
	// whatever the user last picked via /model. Empty means "don't
	// pin a model; let the child resolve its own default".
	pendingModel    string
	pendingProvider string

	// pickingModel + modelPicker drive the in-spawn-editor /model
	// command: while typing a task into the spawn editor, the user
	// can submit just "/model" to pop the same picker /model uses
	// globally, choose a different model for this spawn, and resume
	// the editor with the new pending model captured. Empty when
	// the picker isn't on screen.
	pickingModel        bool
	modelPicker         *ModelDialog
	modelPickerLoggedIn []string
	modelPickerHidden   []string

	// spawnDraft remembers the editor buffer when we suspend it to
	// show the model picker, so the user doesn't lose half-typed
	// task text just because they wanted to switch models. Restored
	// when the picker closes (whether by select or Esc).
	spawnDraft string

	// remodelTargetID is the agent the model picker chooses for, captured
	// when the user pressed 'm'. Empty means the picker serves the spawn
	// editor. The id is pinned for promptTargetID's reason.
	remodelTargetID string

	// prompting toggles the inline "send prompt to selected agent"
	// editor. Distinct from `spawning` so we don't accidentally
	// route a follow-up into Swarm.Spawn. The editor and its
	// file-suggest live in their own fields so opening the prompt
	// editor while a spawn editor is half-typed doesn't clobber it
	// (the dialog enforces one-at-a-time, but the separate state
	// keeps the lifecycle obvious).
	prompting     bool
	promptEd      *tui.Editor
	promptSuggest *widgets.FileSuggester
	// promptTargetID is the agent id captured the moment the user
	// pressed 'p'. We pin it here so the prompt routes to the same
	// agent even if the user's cursor moves (or rows reorder) while
	// they're typing.
	promptTargetID string
}

func NewSwarmDialog() *SwarmDialog { return &SwarmDialog{} }

// SetCurrentModel pins the model + provider every fresh spawn will
// inherit. The host wires this to the same Model / Provider the rest
// of terva is currently using, so agents started from the dashboard
// run on whatever the user last picked via /model. Pass empty
// strings to clear the override (the child then resolves its own
// default the same way a bare `terva` invocation does).
func (d *SwarmDialog) SetCurrentModel(model, providerID string) {
	d.pendingModel = model
	d.pendingProvider = providerID
}

// SetLoggedInProviders supplies the list of providers the user has
// active credentials for. Forwarded to the embedded modelDialog when
// the user invokes /model inside the spawn editor so the picker can
// filter out unauthenticated providers, matching the global /model
// behaviour.
func (d *SwarmDialog) SetLoggedInProviders(provs []string) {
	d.modelPickerLoggedIn = provs
}

// SetHiddenModels supplies the "provider/id" keys the user's visibility rules
// keep out of the pickers. Forwarded to the embedded modelDialog for the same
// reason SetLoggedInProviders is: this IS a model picker, and a model the user
// has hidden should not be offered here just because it is reached through the
// swarm editor rather than through /model.
func (d *SwarmDialog) SetHiddenModels(keys []string) {
	d.modelPickerHidden = keys
}

// Open binds the dialog to a swarm via the provided callbacks. The
// dialog refreshes the snapshot every Render so the dashboard reads
// live state without needing a goroutine. spawn / send are optional;
// when nil the corresponding inline shortcut ('n' / 'p') is disabled.
func (d *SwarmDialog) Open(
	snapshot func() []swarm.AgentSnapshot,
	stop func(id string) error,
	remove func(id string) error,
	spawn func(task, model, provider string) error,
	send func(id, text string) error,
	resume func(id string) error,
	cwd string,
) {
	d.snapshot = snapshot
	d.stop = stop
	d.remove = remove
	d.spawn = spawn
	d.send = send
	d.resume = resume
	d.active = true
	d.cursor = 0
	d.viewing = false
	d.spawning = false
	d.newTaskEd = nil
	d.fileSuggest = nil
	d.prompting = false
	d.promptEd = nil
	d.promptSuggest = nil
	d.promptTargetID = ""
	// pendingModel / pendingProvider are NOT cleared here: the host
	// sets them via SetCurrentModel just before opening the dialog
	// so the spawn flow inherits whatever /model selected. Resetting
	// here would undo that.
	d.pickingModel = false
	d.modelPicker = nil
	d.remodelTargetID = ""
	d.spawnDraft = ""
	d.transcriptSpin = nil
	d.cwd = cwd
	d.refresh()
}

// SetSweep installs the on-demand retention sweep (swarm.SweepRetention:
// archive every finished agent past the retention age). Optional, and a dialog
// without one does not offer the key at all, rather than offering it and
// failing.
func (d *SwarmDialog) SetSweep(fn func() error) { d.sweep = fn }

// SetArchive installs the one-way archive callback (swarm.Archive: compress the
// record, move it out of the live tree, forget it). Optional, and a dialog
// without one does not offer the key at all, rather than offering it and
// failing.
func (d *SwarmDialog) SetArchive(fn func(id string) error) { d.archive = fn }

// SetRemodel installs the callback behind the 'm' key, which moves the
// selected agent to another model. Nil hides the key. The callback may
// return before the restart ends and report the outcome itself.
func (d *SwarmDialog) SetRemodel(fn func(id, model, provider string) error) { d.remodel = fn }

// PickModelFor opens the model picker for agent id, as the 'm' key does. It
// reports false when no row matches id or no remodel callback is installed.
func (d *SwarmDialog) PickModelFor(id string) bool {
	if d.remodel == nil {
		return false
	}
	d.refresh()
	for i, r := range d.rows {
		if r.ID == id {
			d.cursor = i
			d.openRemodelPicker(r)
			return true
		}
	}
	return false
}

// CursorPos returns the row/col for the terminal cursor while an
// inline editor (spawn or prompt) is active so the caret blinks in
// the right spot. Returns -1, -1 when no input is being captured.
func (d *SwarmDialog) CursorPos(width int) (row, col int) {
	if !d.Active() {
		return -1, -1
	}
	// Spawn editor (list view): rendered directly under the frame
	// header, optionally preceded by the model banner row (when a
	// model was picked) and the @ file-suggest popup, with one
	// breathing-room blank row inserted just above the editor. The
	// constants below must mirror the spawn-editor render path.
	if d.spawning && d.newTaskEd != nil {
		modelBannerRows := 0
		if d.pendingModel != "" {
			modelBannerRows = 1
		}
		popupRows := 0
		if d.fileSuggest != nil && d.fileSuggest.Active(d.newTaskEd.Value()) {
			popupRows = len(d.fileSuggest.Render(d.newTaskEd.Value(), tui.Theme{}, width))
		}
		_, eRow, eCol := d.newTaskEd.Render(width - 2)
		const headerRows = 1
		const editorBlankRow = 1
		padAfterHeaderRows := 0
		if modelBannerRows > 0 {
			// interactive.Render wraps dialog output with padDialogFrame,
			// which inserts a blank row after the frame header when the
			// first body row is non-empty. The model banner is that first
			// body row in the spawn editor, so mirror the extra row here.
			padAfterHeaderRows = 1
		}
		return headerRows + padAfterHeaderRows + modelBannerRows + popupRows + editorBlankRow + eRow, eCol + 2
	}
	// Prompt editor cursor placement. Two flavours:
	//   1. List-view modal (`p` from the dashboard list): renderPromptEditor
	//      draws frame header + "send to <id>:" hint + popup + editor.
	//   2. Transcript view (always-on editor, /btw-style): the editor
	//      lives at the bottom of renderTranscript's output, after the
	//      metadata block, the "── transcript ──" rule, the transcript
	//      body itself, optional "↑/↓ N more" rows and the @-popup.
	//
	// Both flavours funnel through here. The math must mirror the
	// corresponding render path exactly.
	if d.prompting && d.promptEd != nil {
		popupRows := 0
		if d.promptSuggest != nil && d.promptSuggest.Active(d.promptEd.Value()) {
			popupRows = len(d.promptSuggest.Render(d.promptEd.Value(), tui.Theme{}, width))
		}
		_, eRow, eCol := d.promptEd.Render(width - 2)

		if d.viewing {
			return d.transcriptEditorCursorRow(width, popupRows, eRow), eCol + 2
		}

		// List-view modal layout after interactive.Render applies
		// padDialogFrame: frame header + inserted pad row + "send to
		// <id>:" hint + popup + blank + editor.
		const headerRows = 1
		const padAfterHeaderRows = 1
		const sendToHintRow = 1
		const editorBlankRow = 1
		return headerRows + padAfterHeaderRows + sendToHintRow + popupRows + editorBlankRow + eRow, eCol + 2
	}
	return -1, -1
}

// transcriptEditorCursorRow computes the visual row the caret
// belongs on when the always-on editor sits at the bottom of the
// transcript view. Mirrors renderTranscript's row layout so the
// terminal cursor stays glued to the editor as the body grows.
func (d *SwarmDialog) transcriptEditorCursorRow(width, popupRows, editorRowOffset int) int {
	a := d.selected()
	if a == nil {
		return -1
	}
	row := 1 // frame header
	row++    // padDialogFrame blank row after header (next row is task metadata)
	row += 3 // task / dir / status (mirrors renderTranscript's fixed header rows)
	row += len(transcriptHomeLines(a))
	if a.Model != "" {
		row++
	}
	if a.Err != "" {
		row++
	}
	row += 3 // blank + "── transcript ──" + trailing blank

	// Replay transcript body sizing (no-transcript-yet path vs.
	// real body path) so the editor row count matches what render
	// actually emitted.
	raw := a.Lines
	if len(raw) == 0 && a.Tail != "" {
		raw = strings.Split(a.Tail, "\n")
	}
	if len(raw) == 0 {
		row++ // "(no transcript yet)" line
	} else {
		// Full body, no scroll window — the host's outer scrollback
		// owns overflow now. Cursor row math just counts every
		// rendered line.
		body := renderSwarmTranscriptBlocks(raw, tui.Theme{}, width)
		row += len(body)
	}

	row += popupRows // @-file-suggest popup, if active
	if agentIsBusy(a) {
		row += 2 // blank + spinner row inserted above the editor
	}
	row++ // blank above editor (appendTranscriptEditor)
	return row + editorRowOffset
}

func (d *SwarmDialog) Active() bool { return d != nil && d.active }
func (d *SwarmDialog) Close()       { d.active = false }

// Rows returns the agent snapshots the dashboard is currently showing,
// in display order. The host reads them back to confirm a snapshot fetch
// landed; the slice is the dialog's own, so treat it as read-only.
func (d *SwarmDialog) Rows() []swarm.AgentSnapshot {
	if d == nil {
		return nil
	}
	return d.rows
}

// NeedsTickRefresh reports whether the host's animation tick should
// repaint the screen while this dialog is open. True when the
// dashboard's list/transcript view is on (rows / activity / age and
// the transcript itself are background-driven and need a periodic
// redraw — essential for streaming agent replies to actually appear
// on screen). False only while a modal editor (spawn, list-view
// prompt, model picker) has the dialog to itself; those need the
// terminal's cursor blink, which a full-frame redraw cancels.
//
// Note: the transcript view's always-on editor does NOT suppress
// tick refresh. The cursor blink still works because the tick rate
// is well below the terminal's blink rate, and we need the redraws
// for streaming output. /btw makes the same trade-off.
func (d *SwarmDialog) NeedsTickRefresh() bool {
	if d == nil || !d.active {
		return false
	}
	if d.spawning || d.pickingModel {
		return false
	}
	// The list-view `p` modal (prompting without viewing) suppresses
	// tick like the other modal editors. The transcript-view
	// always-on editor (viewing && prompting) does not — streaming
	// agent output needs periodic redraws to render.
	if d.prompting && !d.viewing {
		return false
	}
	return true
}

// OpenViewing opens the dashboard and jumps straight to the
// transcript view for the agent with id agentID. Used by /swarm logs
// <id>. If no such agent is found the dashboard opens normally so
// the user can see why (and pick from the list).
func (d *SwarmDialog) OpenViewing(
	agentID string,
	snapshot func() []swarm.AgentSnapshot,
	stop func(id string) error,
	remove func(id string) error,
	spawn func(task, model, provider string) error,
	send func(id, text string) error,
	resume func(id string) error,
	cwd string,
) bool {
	d.Open(snapshot, stop, remove, spawn, send, resume, cwd)
	rows := d.snapshot()
	for i, r := range rows {
		if r.ID == agentID || strings.HasPrefix(r.ID, agentID) {
			d.cursor = i
			d.viewing = true
			// Auto-open the inline editor for running agents so
			// /swarm logs <id> drops the user straight into a
			// /btw-style send-ready prompt.
			if r.Status == swarm.StatusRunning && d.send != nil {
				d.openPromptEditor(tui.Theme{}, r.ID)
			}
			return true
		}
	}
	return false
}

// OpenForResume opens the dashboard and parks the cursor on the first
// resumable agent (any non-running status), so the user can press R
// to resume without typing an id. Returns the count of resumable
// agents found — callers surface that as "3 resumable, press R" or,
// when zero, "no agents available to resume".
//
// The dialog still shows the full list (live + detached + terminated)
// so the user has context: pressing ↑/↓ they can still walk through
// running agents, and the R key is a no-op there (Resume rejects
// non-terminal agents with a clear error).
func (d *SwarmDialog) OpenForResume(
	snapshot func() []swarm.AgentSnapshot,
	stop func(id string) error,
	remove func(id string) error,
	spawn func(task, model, provider string) error,
	send func(id, text string) error,
	resume func(id string) error,
	cwd string,
) (resumable int) {
	d.Open(snapshot, stop, remove, spawn, send, resume, cwd)
	// d.rows was populated by Open's refresh(); walk it for the
	// first resumable row and count the total in one pass.
	for i, r := range d.rows {
		if isResumable(r.Status) {
			if resumable == 0 {
				d.cursor = i
			}
			resumable++
		}
	}
	return resumable
}

// isResumable reports whether a Status is eligible for Resume. Mirror
// of the precondition inside Swarm.Resume; centralised so the dialog
// and the slash handler agree on what "resumable" means.
func isResumable(s swarm.Status) bool {
	switch s {
	case swarm.StatusDetached,
		swarm.StatusDone,
		swarm.StatusFailed,
		swarm.StatusKilled:
		return true
	}
	return false
}

// promptDisabledHint returns the status-bar message shown when the
// user presses 'p' on an agent that can't receive input. We branch on
// status so the hint points at the right next step: resume for the
// states Swarm.Resume accepts; nothing useful otherwise.
func promptDisabledHint(s swarm.Status) string {
	// A failed agent often failed on its model, such as a rate limit, so
	// the hint offers the model change beside the plain resume.
	if s == swarm.StatusFailed {
		return i18n.T("prompt: agent failed; press R to resume, or m to resume on another model")
	}
	if isResumable(s) {
		return i18n.T("prompt: agent is %s; press R to resume first", string(s))
	}
	return i18n.T("prompt: agent is %s and can't receive input", string(s))
}

// killDisabledHint mirrors promptDisabledHint for the 'k' shortcut.
// Kill only makes sense on running / pending agents; on detached and
// terminal ones it's a no-op and the user usually wants 'r' (remove)
// to clear out the agent's state instead.
func killDisabledHint(s swarm.Status) string {
	return i18n.T("kill: agent is %s; nothing to stop (a archives it, r removes it)", string(s))
}

// FriendlySendErr turns a raw send error into a status-bar message
// the user can act on. The most common failure mode — dialling an
// agent whose previous subprocess exited — surfaces as
// swarm.ErrNotReady; we rewrite it to mention resume instead of
// leaking the unix-socket path. Other errors fall through verbatim
// because they're rare and almost always indicate a real bug.
func FriendlySendErr(id string, err error) string {
	if errors.Is(err, swarm.ErrNotReady) {
		return i18n.T("send: agent %s isn't accepting input (press R to resume)", id)
	}
	return i18n.T("send: %s", err)
}

func (d *SwarmDialog) refresh() {
	if d.snapshot == nil {
		d.rows = nil
		return
	}
	d.rows = d.snapshot()
	if d.cursor >= len(d.rows) {
		d.cursor = len(d.rows) - 1
	}
	if d.cursor < 0 {
		d.cursor = 0
	}
}

// HandleKey advances state. Returns (closed, statusMsg, statusErr).
// statusMsg / statusErr surface in the host's status bar so the user
// gets feedback on kill/remove without writing to the chat.
func (d *SwarmDialog) HandleKey(k tui.Key) (closed bool, msg, errMsg string) {
	if !d.Active() {
		return false, "", ""
	}
	d.refresh()

	// Inline editors own key handling. They run before the other
	// modes so the user's typed letters aren't interpreted as 'k'
	// (kill), 'p' (prompt), etc.
	//
	// Transcript view is a special case: the editor is always on,
	// but we still need transcript-level keys (PageUp/PageDown/
	// Home/End scroll, Esc close) to take precedence over the
	// editor. handleViewingKey owns that routing and delegates
	// editor input to handlePromptKey itself.
	if d.viewing {
		return d.handleViewingKey(k)
	}
	if d.prompting {
		return d.handlePromptKey(k)
	}
	if d.pickingModel {
		return d.handleModelPickerKey(k)
	}
	if d.spawning {
		return d.handleSpawnKey(k)
	}

	switch k.Kind {
	case tui.KeyEsc:
		d.Close()
		return true, "", ""
	case tui.KeyUp:
		if d.cursor > 0 {
			d.cursor--
		}
	case tui.KeyDown:
		if d.cursor < len(d.rows)-1 {
			d.cursor++
		}
	case tui.KeyEnter:
		if len(d.rows) > 0 {
			d.viewing = true
			// Auto-open the inline editor (à la /btw) so the user
			// can start typing immediately. Skipped for non-running
			// agents; their inbox isn't listening, so an editor
			// would just frustrate them with bounced sends.
			if a := d.selected(); a != nil && a.Status == swarm.StatusRunning && d.send != nil {
				d.openPromptEditor(tui.Theme{}, a.ID)
			}
		}
	case tui.KeyRune:
		switch k.Rune {
		case 'q':
			d.Close()
			return true, "", ""
		case 'n':
			if d.spawn != nil {
				// Open the task editor directly. The model the new
				// agent will run against was already captured via
				// SetCurrentModel from the host's /model selection;
				// the user changes models the normal way (/model)
				// before opening /swarm.
				d.openSpawnEditor(tui.Theme{})
			}
		case 'p':
			if a := d.selected(); a != nil && d.send != nil {
				// Only running agents have a live inbox listener;
				// dialling the unix socket on a detached / done /
				// failed / killed agent fails with a long ECONNREFUSED
				// or ENOENT trail that's not actionable. Tell the user
				// what to do instead.
				if a.Status != swarm.StatusRunning {
					return false, "", promptDisabledHint(a.Status)
				}
				d.openPromptEditor(tui.Theme{}, a.ID)
			}
		case 'R':
			// Capital R for resume; lowercase r is already taken by
			// remove. Using a different keystroke avoids a confirm
			// modal for an action that's already destructive (resume
			// is reversible, so we don't need the shift-as-guard
			// dance lowercase r has historically warranted).
			if a := d.selected(); a != nil && d.resume != nil {
				if err := d.resume(a.ID); err != nil {
					return false, "", i18n.T("resume: %s", err)
				}
				return false, i18n.T("resumed %s", a.ID), ""
			}
		case 'm':
			if a := d.selected(); a != nil && d.remodel != nil {
				d.openRemodelPicker(*a)
			}
		case 'k':
			if a := d.selected(); a != nil && d.stop != nil {
				// Only running / pending agents have something to
				// cancel. Detached and already-terminal agents would
				// be silent no-ops at the Swarm layer; surface a hint
				// so the user knows kill did nothing and what to do
				// instead (remove via 'r').
				if a.Status != swarm.StatusRunning && a.Status != swarm.StatusPending {
					return false, "", killDisabledHint(a.Status)
				}
				if err := d.stop(a.ID); err != nil {
					return false, "", i18n.T("stop: %s", err)
				}
				return false, i18n.T("stopped %s", a.ID), ""
			}
		case 'r':
			if a := d.selected(); a != nil && d.remove != nil {
				if err := d.remove(a.ID); err != nil {
					return false, "", i18n.T("remove: %s", err)
				}
				return false, i18n.T("removed %s", a.ID), ""
			}
		case 'a':
			if a := d.selected(); a != nil && d.archive != nil {
				if err := d.archive(a.ID); err != nil {
					return false, "", i18n.T("archive: %s", err)
				}
				// Name the destination. "Archived" on its own reads as a gentler
				// delete; the transcript being on disk and readable without
				// terva is the whole difference from 'r'.
				return false, i18n.T("archived %s — compressed under swarm/archive/", a.ID), ""
			}
		case 's':
			if d.sweep != nil {
				if err := d.sweep(); err != nil {
					return false, "", i18n.T("sweep: %s", err)
				}
				// Name the destination, as 'a' does. The rows that leave the
				// list are not deleted, and that is the whole difference from
				// 'r'.
				return false, i18n.T("swept finished agents past the retention — compressed under swarm/archive/"), ""
			}
		}
	}
	return false, "", ""
}

// handleViewingKey routes one keystroke while the transcript view
// is on screen. The transcript view runs /btw-style: an inline
// editor is always pinned at the bottom, the transcript flows in
// full above it, and the host's outer scrollback handles overflow.
// There is no internal scroll, so this handler is small:
//
//   - Esc closes the transcript view (back to the dashboard list).
//     If the user was in the middle of an @-file-pick we let the
//     editor handler eat the Esc first so it just cancels the popup.
//
// Every other key is forwarded to handlePromptKey, which owns the
// editor itself (typed runes, Enter to submit, Backspace, file
// suggest, arrow keys for caret movement, etc.). Submits stay in
// the view and clear the editor for the next message instead of
// closing it — see handlePromptKey for the always-on behaviour.
func (d *SwarmDialog) handleViewingKey(k tui.Key) (closed bool, msg, errMsg string) {
	a := d.selected()

	// Lazy-open the editor on first key into the transcript view, so
	// re-entering an agent after switching away picks up cleanly.
	// Skipped for non-running agents (their inbox isn't listening;
	// sending would just bounce).
	if a != nil && a.Status == swarm.StatusRunning && d.send != nil && !d.prompting {
		d.openPromptEditor(tui.Theme{}, a.ID)
	}

	// Esc closes the transcript view, regardless of whether the
	// editor is open. Handled here (not in the editor handler) so
	// the user gets a consistent "esc backs out one level" feel.
	// The file-suggest popup, if active, gets to eat the Esc first
	// inside handlePromptKey — we route there and check whether the
	// editor consumed it.
	if k.Kind == tui.KeyEsc {
		if d.prompting && d.promptSuggest != nil && d.promptEd != nil && d.promptSuggest.Active(d.promptEd.Value()) {
			// Let the editor's @-suggest popup handle the Esc to
			// dismiss itself instead of collapsing the whole view.
			return d.handlePromptKey(k)
		}
		d.viewing = false
		d.closePromptEditor()
		return false, "", ""
	}

	// Everything else — typed runes, Enter, Backspace, arrow keys
	// for caret movement, @-file picker — is editor input. If the
	// agent isn't running there's no live editor; surface a hint.
	if a == nil || a.Status != swarm.StatusRunning || d.send == nil {
		if k.Kind == tui.KeyRune && a != nil {
			return false, "", promptDisabledHint(a.Status)
		}
		return false, "", ""
	}
	return d.handlePromptKey(k)
}

// openSpawnEditor enters the inline new-agent prompt. It deliberately
// uses tui.Editor (not a one-line string) so swarm-new supports the same
// editing model as the normal input: multiline paste collapse, drag-drop
// file/dir chips, cursor movement, and the same accent-bar prompt style.
func (d *SwarmDialog) openSpawnEditor(th tui.Theme) {
	d.spawning = true
	d.newTaskEd = tui.NewEditor(th.AccentBar(th.Accent))
	d.fileSuggest = widgets.NewFileSuggester()
	d.fileSuggest.SetCWD(d.cwd)
	if d.spawnDraft != "" {
		d.newTaskEd.SetValue(d.spawnDraft)
	}
}

// openModelPicker suspends the spawn editor and shows the same
// model dialog the global /model uses. Triggered when the user
// submits "/model" from inside the spawn editor; on select we
// capture the new pendingModel/Provider and reopen the spawn
// editor with the previously-typed task buffer restored.
func (d *SwarmDialog) openModelPicker() {
	d.spawning = false
	d.newTaskEd = nil
	d.fileSuggest = nil
	d.pickingModel = true
	d.modelPicker = NewModelDialog()
	// Favorites aren't threaded into the swarm sub-picker; two-level
	// provider navigation still applies. Hidden models ARE threaded: a
	// favourite left out only costs a little convenience, whereas a hidden
	// model shown here would contradict the setting outright.
	d.modelPicker.Open(d.pendingModel, d.modelPickerLoggedIn, nil, d.modelPickerHidden)
}

// openRemodelPicker shows the model picker for agent a. A selection restarts
// a on the chosen model. The picker opens on the provider list rather than
// on a's provider, because a rate limit usually sends the user elsewhere.
func (d *SwarmDialog) openRemodelPicker(a swarm.AgentSnapshot) {
	d.remodelTargetID = a.ID
	d.pickingModel = true
	d.modelPicker = NewModelDialog()
	d.modelPicker.Open(a.Model, d.modelPickerLoggedIn, nil, d.modelPickerHidden)
}

// handleModelPickerKey forwards one keystroke to the embedded model
// picker and, on select or close, reopens the spawn editor so the
// user can continue composing the task. A selection captures the new
// pendingModel + pendingProvider; Esc leaves them unchanged (the
// user gets to keep whatever was inherited before they invoked
// /model).
func (d *SwarmDialog) handleModelPickerKey(k tui.Key) (closed bool, msg, errMsg string) {
	if d.modelPicker == nil {
		d.openModelPicker()
	}
	act := d.modelPicker.HandleKey(k)
	if id := d.remodelTargetID; id != "" {
		// The picker serves a model change, so it returns to the list, not
		// to the spawn editor.
		if !act.Select && !act.Close {
			return false, "", ""
		}
		d.pickingModel = false
		d.modelPicker = nil
		d.remodelTargetID = ""
		if act.Close {
			return false, "", ""
		}
		if err := d.remodel(id, act.Model, act.Provider); err != nil {
			return false, "", i18n.T("model: %s", err)
		}
		return false, i18n.T("restarting %s on %s", id, act.Model), ""
	}
	switch {
	case act.Select:
		d.pendingModel = act.Model
		d.pendingProvider = act.Provider
		d.pickingModel = false
		d.modelPicker = nil
		d.openSpawnEditor(tui.Theme{})
		return false, i18n.T("model: %s", act.Model), ""
	case act.Close:
		d.pickingModel = false
		d.modelPicker = nil
		d.openSpawnEditor(tui.Theme{})
		return false, "", ""
	}
	return false, "", ""
}

// containsSlashModelLine reports whether any line in buf has trimmed
// content of "/model" (with optional trailing args). Used to decide
// whether to treat a spawn-editor submit as a model-picker command
// vs. as a task description.
func containsSlashModelLine(buf string) bool {
	for _, ln := range strings.Split(buf, "\n") {
		t := strings.TrimSpace(ln)
		if t == "/model" || strings.HasPrefix(t, "/model ") {
			return true
		}
	}
	return false
}

// stripSlashModelLine removes the line containing "/model" (with
// optional trailing args) from the spawn-editor buffer so the
// remainder can be restored after the picker closes. The /model line
// is always exactly one full line in practice — the user typed
// /model<Enter> — but we tolerate inline placement at the start of
// a line just in case.
func stripSlashModelLine(buf string) string {
	lines := strings.Split(buf, "\n")
	out := lines[:0]
	for _, ln := range lines {
		t := strings.TrimSpace(ln)
		if t == "/model" || strings.HasPrefix(t, "/model ") {
			continue
		}
		out = append(out, ln)
	}
	return strings.TrimRight(strings.Join(out, "\n"), "\n")
}

// openPromptEditor enters the inline "send a follow-up prompt" editor
// for the agent with id targetID. Mirrors openSpawnEditor so the
// editing experience (paste, @-picker, drop chips) is identical.
func (d *SwarmDialog) openPromptEditor(th tui.Theme, targetID string) {
	d.prompting = true
	d.promptEd = tui.NewEditor(th.AccentBar(th.Accent))
	d.promptSuggest = widgets.NewFileSuggester()
	d.promptSuggest.SetCWD(d.cwd)
	d.promptTargetID = targetID
}

// handlePromptKey owns the keystrokes while the inline prompt editor
// is open. It mirrors handleSpawnKey but, on submit, invokes d.send
// with the captured target id instead of d.spawn. Esc cancels and
// returns the user to whichever view (list or transcript) was active
// when 'p' was pressed.
func (d *SwarmDialog) handlePromptKey(k tui.Key) (closed bool, msg, errMsg string) {
	if d.promptEd == nil {
		d.openPromptEditor(tui.Theme{}, d.promptTargetID)
	}
	ed := d.promptEd
	fs := d.promptSuggest
	if fs != nil {
		fs.SetCWD(d.cwd)
	}

	// File suggestions: same keys and chip shape as the default input.
	if fs != nil && fs.Active(ed.Value()) {
		switch k.Kind {
		case tui.KeyUp:
			fs.Up()
			return false, "", ""
		case tui.KeyDown:
			fs.Down()
			return false, "", ""
		case tui.KeyRight:
			fs.Right()
			return false, "", ""
		case tui.KeyLeft:
			fs.Left()
			return false, "", ""
		case tui.KeyEnter:
			if entry, ok := fs.SelectedEntry(ed.Value()); ok {
				chip := "[file:" + entry.Rel + "]"
				if entry.IsDir {
					chip = "[dir:" + entry.Rel + "/]"
				}
				val := ed.Value()
				if idx := strings.LastIndex(val, "@"); idx >= 0 {
					val = val[:idx]
				}
				ed.SetValue(val + chip + " ")
				fs.Reset()
			}
			return false, "", ""
		case tui.KeyEsc:
			val := ed.Value()
			if idx := strings.LastIndex(val, "@"); idx >= 0 {
				ed.SetValue(val[:idx])
			}
			fs.Reset()
			return false, "", ""
		}
	}

	// Esc cancels the prompt editor when the file picker isn't active.
	if k.Kind == tui.KeyEsc {
		d.closePromptEditor()
		return false, "", ""
	}

	// Tab-complete a path-like token before the editor sees the key,
	// matching the main editor's behaviour. Skipped above by the
	// @-picker branch when its popup is active.
	if k.Kind == tui.KeyTab {
		if widgets.TryPathTabCompleteEditor(ed, d.cwd) {
			return false, "", ""
		}
	}

	if submitted := ed.HandleKey(k); submitted {
		text := strings.TrimRight(ed.SubmitValue(), "\n")
		text = widgets.ExpandFileChips(text, d.cwd)
		text = strings.TrimSpace(text)
		targetID := d.promptTargetID

		// Empty submit: nothing to send. If we're in transcript
		// view (always-on editor), just clear and stay; otherwise
		// (list-view-p flow) close the modal.
		if text == "" {
			if d.viewing {
				ed.Clear()
				return false, "", ""
			}
			d.closePromptEditor()
			return false, "", ""
		}
		if d.send == nil {
			if !d.viewing {
				d.closePromptEditor()
			}
			return false, "", i18n.T("send not wired")
		}
		if targetID == "" {
			if !d.viewing {
				d.closePromptEditor()
			}
			return false, "", i18n.T("send: no target agent")
		}
		if err := d.send(targetID, text); err != nil {
			if !d.viewing {
				d.closePromptEditor()
			}
			return false, "", FriendlySendErr(targetID, err)
		}

		// In transcript view (always-on editor) keep the editor
		// mounted and clear the buffer for the next message; in the
		// list-view modal flow, close it so the user returns to the
		// list. Either way, snap the transcript to the tail so the
		// user sees their just-sent message and the agent's reply.
		if d.viewing {
			ed.Clear()
		} else {
			d.closePromptEditor()
		}
		return false, i18n.T("sent to %s", targetID), ""
	}
	return false, "", ""
}

// closePromptEditor resets all prompt-editor state. Called on Esc and
// after submit so a subsequent 'p' starts from a clean slate.
func (d *SwarmDialog) closePromptEditor() {
	d.prompting = false
	d.promptEd = nil
	d.promptSuggest = nil
	d.promptTargetID = ""
}

// handleSpawnKey owns the keystrokes while the inline new-agent editor
// is open. It mirrors the normal input's @ file-picker path and submit
// expansion, then asks the host to spawn.
func (d *SwarmDialog) handleSpawnKey(k tui.Key) (closed bool, msg, errMsg string) {
	if d.newTaskEd == nil {
		d.openSpawnEditor(tui.Theme{})
	}
	ed := d.newTaskEd
	fs := d.fileSuggest
	if fs != nil {
		fs.SetCWD(d.cwd)
	}

	// File suggestions: same keys and chip shape as the default input.
	if fs != nil && fs.Active(ed.Value()) {
		switch k.Kind {
		case tui.KeyUp:
			fs.Up()
			return false, "", ""
		case tui.KeyDown:
			fs.Down()
			return false, "", ""
		case tui.KeyRight:
			fs.Right()
			return false, "", ""
		case tui.KeyLeft:
			fs.Left()
			return false, "", ""
		case tui.KeyEnter:
			if entry, ok := fs.SelectedEntry(ed.Value()); ok {
				chip := "[file:" + entry.Rel + "]"
				if entry.IsDir {
					chip = "[dir:" + entry.Rel + "/]"
				}
				val := ed.Value()
				if idx := strings.LastIndex(val, "@"); idx >= 0 {
					val = val[:idx]
				}
				ed.SetValue(val + chip + " ")
				fs.Reset()
			}
			return false, "", ""
		case tui.KeyEsc:
			val := ed.Value()
			if idx := strings.LastIndex(val, "@"); idx >= 0 {
				ed.SetValue(val[:idx])
			}
			fs.Reset()
			return false, "", ""
		}
	}

	// Esc cancels the spawn prompt when the file picker isn't active.
	if k.Kind == tui.KeyEsc {
		d.spawning = false
		d.newTaskEd = nil
		d.fileSuggest = nil
		return false, "", ""
	}

	// Tab-complete a path-like token before the editor sees the key,
	// matching the main editor's behaviour. Skipped above by the
	// @-picker branch when its popup is active.
	if k.Kind == tui.KeyTab {
		if widgets.TryPathTabCompleteEditor(ed, d.cwd) {
			return false, "", ""
		}
	}

	if submitted := ed.HandleKey(k); submitted {
		raw := strings.TrimRight(ed.SubmitValue(), "\n")

		// In-editor /model command: when the buffer contains a line
		// whose trimmed content is "/model" (anywhere — typically on
		// its own line, but a trailing /model after a task works
		// too), pop the same picker the global /model uses, drop the
		// /model line, and preserve the rest of the buffer so the
		// user can keep composing once they've picked.
		if containsSlashModelLine(raw) {
			d.spawnDraft = stripSlashModelLine(raw)
			d.openModelPicker()
			return false, "", ""
		}

		task := widgets.ExpandFileChips(raw, d.cwd)
		task = strings.TrimSpace(task)
		model := d.pendingModel
		provider := d.pendingProvider
		d.spawning = false
		d.newTaskEd = nil
		d.fileSuggest = nil
		d.spawnDraft = ""
		d.pendingModel = ""
		d.pendingProvider = ""
		if task == "" {
			return false, "", ""
		}
		if d.spawn == nil {
			return false, "", i18n.T("spawn not wired")
		}
		if err := d.spawn(task, model, provider); err != nil {
			return false, "", i18n.T("spawn: %s", err)
		}
		if model != "" {
			return false, i18n.T("spawned (model %s)", model), ""
		}
		return false, i18n.T("spawned"), ""
	}
	return false, "", ""
}

func (d *SwarmDialog) selected() *swarm.AgentSnapshot {
	if d.cursor < 0 || d.cursor >= len(d.rows) {
		return nil
	}
	r := d.rows[d.cursor]
	return &r
}

// Render returns the dialog lines. Re-reads the snapshot each call so
// the dashboard updates as agents make progress.
func (d *SwarmDialog) Render(th tui.Theme, width int) []string {
	if !d.Active() {
		return nil
	}
	d.refresh()

	if d.viewing {
		return d.renderTranscript(th, width)
	}

	out := []string{FrameHeader(th, i18n.T("swarm (n new, p prompt, R resume, m model, ↑/↓ move, enter view, k kill, a archive, s sweep, r remove, esc close)"), width)}
	if d.prompting {
		return d.renderPromptEditor(th, width, out)
	}
	if d.pickingModel {
		// modelDialog renders its own frame; replace ours so the
		// picker takes the dashboard cleanly. Trailing hint reminds
		// the user Esc returns to the spawn editor.
		if d.modelPicker == nil {
			d.openModelPicker()
		}
		out = d.modelPicker.Render(th, width)
		hint := i18n.T("select model for next spawn, esc to cancel")
		if d.remodelTargetID != "" {
			hint = i18n.T("select a model for %s (it restarts on its session), esc to cancel", d.remodelTargetID)
		}
		out = append(out, "  "+th.FG256(th.Muted, hint))
		return out
	}
	if d.spawning {
		if d.newTaskEd == nil {
			d.openSpawnEditor(th)
		}
		if d.newTaskEd != nil {
			d.newTaskEd.Prompt = th.AccentBar(th.Accent)
		}
		// One-line banner reminding the user which model the
		// agent-to-be will run against. Skipped when no model was
		// picked so the layout matches the historical look.
		if d.pendingModel != "" {
			label := i18n.T("model: %s", d.pendingModel)
			if d.pendingProvider != "" {
				label += " (" + d.pendingProvider + ")"
			}
			out = append(out, "  "+th.FG256(th.Accent, label))
		}
		if d.fileSuggest != nil {
			d.fileSuggest.SetCWD(d.cwd)
			if popup := d.fileSuggest.Render(d.newTaskEd.Value(), th, width); len(popup) > 0 {
				out = append(out, popup...)
			}
		}
		// Breathing-room blank row above the editor so the input
		// doesn't sit flush against the frame header.
		out = append(out, "")
		if d.newTaskEd != nil {
			edLines, _, _ := d.newTaskEd.Render(width - 2)
			for _, l := range edLines {
				out = append(out, "  "+l)
			}
		}
		// Matching blank row below before the hint, mirroring the
		// main input's editor breathing room.
		out = append(out, "")
		out = append(out, "  "+th.FG256(th.Muted, i18n.T("enter spawn, /model pick model, @ file/dir picker, paste/drop paths become [file:] / [dir:] chips, esc cancel")))
		out = append(out, FrameRule(th, width))
		return out
	}
	if len(d.rows) == 0 {
		out = append(out, "  "+th.FG256(th.Muted, i18n.T("no agents — press n to spawn one (or /swarm new <task>)")))
		out = append(out, FrameRule(th, width))
		return out
	}

	// Column header for readability. Built from the same width the rows get
	// so it never advertises a column they dropped.
	out = append(out, th.FG256(th.Muted, swarmListHeader(width-2)))

	for i, r := range d.rows {
		row := formatSwarmRow(r, width-2)
		if i == d.cursor {
			out = append(out, th.PadHighlight("  "+row, width))
		} else {
			out = append(out, "  "+th.FG256(th.FG, row))
		}
	}
	out = append(out, FrameRule(th, width))
	return out
}

func (d *SwarmDialog) renderTranscript(th tui.Theme, width int) []string {
	a := d.selected()
	if a == nil {
		d.viewing = false
		return d.Render(th, width)
	}
	// Cost rides the always-present status line rather than its own row, so a
	// worker whose spend is known but whose per-agent model override is empty
	// still shows it — and the transcript cursor-row math (which counts fixed
	// header rows) needs no change.
	statusLine := i18n.T("status: %s, %s", a.Status, a.Activity)
	// Same progress figures as the list row. Worth repeating here because
	// this is the view a user opens when they suspect an agent is stuck, and
	// a transcript that has not moved looks identical either way.
	if q := quietFor(*a); q != "" {
		statusLine += i18n.T(" (quiet %s)", q)
	}
	statusLine += i18n.T(" · %d turns, %d tools", a.Turns, a.ToolCalls)
	if a.CostUSD > 0 {
		statusLine += fmt.Sprintf(" · $%.4f", a.CostUSD)
	}
	header := []string{
		FrameHeader(th, i18n.T("swarm: %s  (type to send, esc back)", a.ID), width),
		"  " + th.FG256(th.Muted, i18n.T("task: %s", a.Task)),
		"  " + th.FG256(th.Muted, i18n.T("dir: %s", a.Dir)),
	}
	for _, line := range transcriptHomeLines(a) {
		header = append(header, "  "+th.FG256(th.Muted, line))
	}
	header = append(header, "  "+th.FG256(th.Muted, statusLine))
	if a.Model != "" {
		modelLine := i18n.T("model: %s", a.Model)
		if a.Provider != "" {
			modelLine += " (" + a.Provider + ")"
		}
		header = append(header, "  "+th.FG256(th.Muted, modelLine))
	}
	if a.Err != "" {
		header = append(header, "  "+th.FG256(th.Muted, i18n.T("error: %s", a.Err)))
	}
	header = append(header,
		"",
		"  "+th.FG256(th.Muted, i18n.T("── transcript ──")),
		"",
	)

	// Body: prefer the full Lines slice when present, fall back to
	// the Tail string for snapshots that only filled the summary.
	raw := a.Lines
	if len(raw) == 0 && a.Tail != "" {
		raw = strings.Split(a.Tail, "\n")
	}
	if len(raw) == 0 {
		header = append(header, "  "+th.FG256(th.Muted, i18n.T("(no transcript yet)")))
		header = d.appendTranscriptEditor(header, th, width, a)
		header = append(header, FrameRule(th, width))
		return header
	}

	// Re-render the flat log into proper chat blocks: user-bubble
	// rows for echoes, markdown-rendered prose for assistant turns,
	// tinted prefixes for stderr / errors. The result is a single
	// pre-styled, pre-indented []string of display rows ready to
	// hand to the host.
	//
	// We deliberately do NOT clip into a fixed-height viewport with
	// internal scroll — the transcript flows in full, /btw-style,
	// and the host's outer scrollback handles overflow naturally.
	// That gives the user the chat UX they expect (transcript grows
	// with the window, arrow keys belong to the editor, no "↑ N
	// more above" cliff).
	body := renderSwarmTranscriptBlocks(raw, th, width)

	out := header
	out = append(out, body...)

	// /btw-style inline editor pinned to the bottom of the transcript.
	// Rendered after the body so the editor sits flush above the
	// frame rule. Only shown for running agents (others have no live
	// inbox listener — we surface a hint instead).
	out = d.appendTranscriptEditor(out, th, width, a)

	out = append(out, FrameRule(th, width))
	return out
}

// appendTranscriptEditor adds the always-on inline composer to the
// transcript view, mimicking the /btw side-chat layout: a breathing
// row, the editor itself, another breathing row, and a single muted
// hint. For non-running agents we render a short "can't send while
// X" note instead so the user knows why typing is disabled.
func (d *SwarmDialog) appendTranscriptEditor(out []string, th tui.Theme, width int, a *swarm.AgentSnapshot) []string {
	if a == nil {
		return out
	}
	if a.Status != swarm.StatusRunning || d.send == nil {
		out = append(out, "")
		out = append(out, "  "+th.FG256(th.Muted, promptDisabledHint(a.Status)))
		return out
	}
	// Lazy-init the editor here too so the very first render of the
	// transcript view (before the user has pressed any key) already
	// shows the composer. Mirrors openPromptEditor's setup but uses
	// the live theme so the accent bar matches.
	if d.promptEd == nil {
		d.openPromptEditor(th, a.ID)
	}
	if d.promptEd != nil {
		d.promptEd.Prompt = th.AccentBar(th.Accent)
	}
	if d.promptSuggest != nil {
		d.promptSuggest.SetCWD(d.cwd)
		if popup := d.promptSuggest.Render(d.promptEd.Value(), th, width); len(popup) > 0 {
			out = append(out, popup...)
		}
	}

	// Busy-spinner row, /btw-style. Shown whenever the agent's
	// current activity isn't "idle" — so "thinking", "tool: foo",
	// "starting", etc. all animate. The spinner is stopped (and the
	// row hidden) once the agent reports idle, mirroring the main
	// chat's busy line.
	if agentIsBusy(a) {
		if d.transcriptSpin == nil {
			d.transcriptSpin = widgets.NewSpinner(th)
			d.transcriptSpin.Start()
		} else {
			d.transcriptSpin.Configure(th)
		}
		out = append(out, "")
		prefix := fmt.Sprintf("%s %s, %s",
			th.FG256(th.Assistant, d.transcriptSpin.Frame()),
			th.FG256(th.Assistant, a.Activity),
			th.FG256(th.Muted, d.transcriptSpin.Elapsed().String()),
		)
		out = append(out, "  "+prefix)
	} else {
		// Reset so the next busy phase starts fresh (rotating
		// funny-line cycles back to the start, elapsed restarts).
		d.transcriptSpin = nil
	}

	out = append(out, "")
	edLines, _, _ := d.promptEd.Render(width - 2)
	for _, l := range edLines {
		out = append(out, "  "+l)
	}
	out = append(out, "")
	out = append(out, "  "+th.FG256(th.Muted, i18n.T("enter send, @ file/dir picker, esc back")))
	return out
}

// transcriptHomeLines names where an agent's files are, beyond the dir line.
//
// dir alone misleads in two ways. For a leased agent it is the worktree, and
// the project the agent belongs to is somewhere else. For a reloaded agent it
// is the reader's own cwd: buildDetachedAgent overwrote it so a resume would
// not continue editing a stale checkout, and Swarm.Reload walks one root for
// every project, so that agent may have come from another one entirely.
//
// The lines come back unstyled so renderTranscript can colour them and
// transcriptEditorCursorRow can count them. Those two mirrored each other by
// hand before this helper existed, and a header row that only one of them knows
// about is how a caret drifts off its editor.
func transcriptHomeLines(a *swarm.AgentSnapshot) []string {
	if a == nil {
		return nil
	}
	var out []string
	if origin := strings.TrimSpace(a.Origin); origin != "" && origin != strings.TrimSpace(a.Dir) {
		out = append(out, i18n.T("project: %s", origin))
	}
	if a.Leased && a.Status == swarm.StatusDetached {
		out = append(out, i18n.T("this agent lost its own worktree, so dir is the host tree now"))
	}
	return out
}

// agentIsBusy reports whether the agent is currently mid-turn and
// should render a spinner. Conservative: only known idle markers
// suppress the spinner so transient / unfamiliar activity strings
// still animate. Detached / done / failed / killed never animate —
// they aren't actively producing output.
func agentIsBusy(a *swarm.AgentSnapshot) bool {
	if a == nil {
		return false
	}
	if a.Status != swarm.StatusRunning && a.Status != swarm.StatusPending {
		return false
	}
	switch strings.TrimSpace(a.Activity) {
	case "", "idle":
		return false
	}
	return true
}

// renderSwarmTranscriptBlocks converts the agent's flat transcript
// log into a slice of display rows styled like the main chat: user
// echoes in bubble rows, assistant prose through tui.RenderMarkdown,
// stderr / error chatter tinted. Each output row is fully indented
// and ready for the caller to slice into a scroll window.
//
// The flat log mixes role markers and raw text, so we group adjacent
// lines of the same role into one logical "block" and render the
// whole block together — essential for markdown, which needs the
// full message body in one piece to detect fenced code spans,
// bullet lists, and so on.
func renderSwarmTranscriptBlocks(lines []string, th tui.Theme, width int) []string {
	type blockKind int
	const (
		kindAssistant blockKind = iota
		kindUser
		kindStderr
		kindError
	)
	type block struct {
		kind blockKind
		body []string // raw lines, role prefix already stripped
	}

	// classify maps one raw line to its role and the stripped body.
	//
	// 🪤 These prefixes are PARSED, not displayed, so they stay English. They
	// match text another layer wrote, and a translated prefix would match
	// nothing: every line would fall through to kindAssistant with no error.
	classify := func(s string) (blockKind, string) {
		switch {
		case strings.HasPrefix(s, "user: "):
			return kindUser, strings.TrimPrefix(s, "user: ")
		case strings.HasPrefix(s, "stderr: "):
			return kindStderr, strings.TrimPrefix(s, "stderr: ")
		case strings.HasPrefix(s, "error: "):
			return kindError, strings.TrimPrefix(s, "error: ")
		default:
			return kindAssistant, s
		}
	}

	// Coalesce consecutive same-kind lines into blocks. Empty lines
	// keep the kind of the previous block so blank lines inside an
	// assistant message stay attached for markdown rendering (an
	// empty line between paragraphs is significant in markdown).
	var blocks []block
	for _, ln := range lines {
		if ln == "" {
			// Empty lines stay attached to the previous block so
			// markdown sees paragraph breaks inside an assistant
			// turn. Standalone empties before any block are dropped
			// (nothing meaningful to attach them to).
			if len(blocks) > 0 {
				blocks[len(blocks)-1].body = append(blocks[len(blocks)-1].body, "")
			}
			continue
		}
		k, stripped := classify(ln)
		if len(blocks) == 0 || blocks[len(blocks)-1].kind != k {
			blocks = append(blocks, block{kind: k})
		}
		blocks[len(blocks)-1].body = append(blocks[len(blocks)-1].body, stripped)
	}

	// Render each block. Width budget mirrors the btw dialog: the
	// transcript text sits inside two leading frame cells, so the
	// inner width is width-4 for markdown and width-2 for the
	// user-bubble (the bubble already pads itself).
	var out []string
	innerMD := width - 4
	if innerMD < 20 {
		innerMD = 20
	}
	bubbleWidth := width - 2
	if bubbleWidth < 10 {
		bubbleWidth = 10
	}

	for i, b := range blocks {
		if i > 0 {
			out = append(out, "") // breathing room between turns
		}
		switch b.kind {
		case kindUser:
			text := strings.Join(b.body, "\n")
			out = append(out, btwUserBubbleRows(th, text, bubbleWidth)...)
		case kindAssistant:
			text := strings.Join(b.body, "\n")
			md := tui.RenderMarkdown(strings.TrimLeft(text, "\n"), th, innerMD)
			for _, line := range strings.Split(md, "\n") {
				if len(line) > 0 && line[0] == tui.FlushLeftSentinel {
					line = line[1:]
				}
				out = append(out, "    "+line)
			}
		case kindStderr:
			for _, line := range b.body {
				out = append(out, "    "+th.FG256(th.Muted, i18n.T("stderr %s", line)))
			}
		case kindError:
			for _, line := range b.body {
				out = append(out, "    "+th.FG256(th.Error, "✖ "+line))
			}
		}
	}
	return out
}

// renderPromptEditor draws the inline "send a follow-up prompt"
// composer. Reuses the editor + file-suggest popup styling of the
// spawn editor so the two flows are visually consistent. `out` is
// the pre-built header (frame header for list view, or the agent
// metadata block for transcript view); we append onto it and close
// with the standard frame rule.
func (d *SwarmDialog) renderPromptEditor(th tui.Theme, width int, out []string) []string {
	if d.promptEd == nil {
		d.openPromptEditor(th, d.promptTargetID)
	}
	if d.promptEd != nil {
		d.promptEd.Prompt = th.AccentBar(th.Accent)
	}
	target := d.promptTargetID
	if target == "" {
		target = "<unknown>"
	}
	out = append(out, "  "+th.FG256(th.Muted, i18n.T("send to %s:", target)))
	if d.promptSuggest != nil {
		d.promptSuggest.SetCWD(d.cwd)
		if popup := d.promptSuggest.Render(d.promptEd.Value(), th, width); len(popup) > 0 {
			out = append(out, popup...)
		}
	}
	// Breathing-room blank row above the editor.
	out = append(out, "")
	if d.promptEd != nil {
		edLines, _, _ := d.promptEd.Render(width - 2)
		for _, l := range edLines {
			out = append(out, "  "+l)
		}
	}
	// Matching blank row below before the hint.
	out = append(out, "")
	out = append(out, "  "+th.FG256(th.Muted, i18n.T("enter send, @ file/dir picker, esc cancel")))
	out = append(out, FrameRule(th, width))
	return out
}

// swarmRowFixedWidth is what STATUS + ID + AGE and their gutters cost,
// swarmProgressWidth what TURNS + TOOLS add, and swarmHomeWidth what HOME
// adds. Metadata uses fixed cells so the header and rows stay aligned while
// long provider and model names truncate.
//
// The ID cell is 18 rather than the 26 it carried until HOME arrived. An agent
// id is a task slug plus an entropy suffix, so 26 columns bought a reader eight
// more characters of a number that distinguishes two agents and describes
// neither. HOME spends the same width on the tree the worker edits.
const (
	swarmIDWidth                = 18
	swarmRowFixedWidth          = 9 + 2 + swarmIDWidth + 2 + 8 + 2
	swarmProgressWidth          = 5 + 2 + 5 + 2
	swarmHomeCellWidth          = 18
	swarmHomeWidth              = swarmHomeCellWidth + 2
	swarmMetadataProviderWidth  = 12
	swarmMetadataModelWidth     = 24
	swarmMetadataReasoningWidth = 10
	swarmMetadataWidth          = swarmMetadataProviderWidth + 2 + swarmMetadataModelWidth + 2 + swarmMetadataReasoningWidth + 2
	swarmMinActivityCol         = 16
)

// swarmLayout chooses the optional columns in descending order of value. A
// wide terminal carries execution metadata, the home tree, and the progress
// counters. The counters yield first because they only ever climb and the
// activity cell already carries the quiet timer. HOME yields next. Metadata
// outlives both because it answers which worker is running at all. Narrow
// terminals keep the original status, id, age, and activity view.
func swarmLayout(maxWidth int) (metadata, home, progress bool) {
	switch {
	case maxWidth >= swarmRowFixedWidth+swarmMetadataWidth+swarmHomeWidth+swarmProgressWidth+swarmMinActivityCol:
		return true, true, true
	case maxWidth >= swarmRowFixedWidth+swarmMetadataWidth+swarmHomeWidth+swarmMinActivityCol:
		return true, true, false
	case maxWidth >= swarmRowFixedWidth+swarmMetadataWidth+swarmMinActivityCol:
		return true, false, false
	case maxWidth >= swarmRowFixedWidth+swarmProgressWidth+swarmMinActivityCol:
		return false, false, true
	}
	return false, false, false
}

// swarmProgressFits reports whether the dashboard is wide enough to carry the
// progress columns AND leave the activity column readable. Metadata takes
// precedence when both optional layouts would fit.
func swarmProgressFits(maxWidth int) bool {
	_, _, progress := swarmLayout(maxWidth)
	return progress
}

func swarmMetadataFits(maxWidth int) bool {
	metadata, _, _ := swarmLayout(maxWidth)
	return metadata
}

func swarmHomeFits(maxWidth int) bool {
	_, home, _ := swarmLayout(maxWidth)
	return home
}

// swarmListHeader is the column header, matched to whatever formatSwarmRow
// will emit at this width.
func swarmListHeader(maxWidth int) string {
	metadata, home, progress := swarmLayout(maxWidth)
	header := fmt.Sprintf("  %-9s  %-*s  %-8s  ",
		i18n.T("STATUS"), swarmIDWidth, i18n.T("ID"), i18n.T("AGE"))
	if metadata {
		header += fmt.Sprintf("%-12s  %-24s  %-10s  ",
			i18n.T("PROVIDER"), i18n.T("MODEL"), i18n.T("REASONING"))
	}
	if home {
		header += fmt.Sprintf("%-*s  ", swarmHomeCellWidth, i18n.T("HOME"))
	}
	if progress {
		header += fmt.Sprintf("%5s  %5s  ", i18n.T("TURNS"), i18n.T("TOOLS"))
	}
	return header + i18n.T("ACTIVITY")
}

// quietFor is how long since this agent last emitted anything — the heartbeat
// that separates "idle between two tool calls" from "wedged twenty minutes
// ago". Activity cannot tell those apart: it reads "idle" for both.
//
// Empty for a terminal agent, where nothing is expected to arrive and a
// counter climbing forever would read as a fault, and empty before the first
// event, where there is genuinely nothing to report yet.
func quietFor(r swarm.AgentSnapshot) string {
	if r.Status != swarm.StatusRunning && r.Status != swarm.StatusPending {
		return ""
	}
	if r.LastEvent.IsZero() {
		return ""
	}
	return formatAge(r.LastEvent)
}

// formatSwarmRow is the one-line summary shown per agent.
//
// Layout (fixed-width columns, then free-form activity):
//
//	STATUS    ID                  AGE       PROVIDER      MODEL                     REASONING   HOME                 TURNS  TOOLS  ACTIVITY
//	● run     fix-login-12345     3m        anthropic     claude-sonnet-4-5         medium      *~/w/g/terva-fixes      14     62  editing main.go · 4s
//	✓ done    write-tests-67890   1h        default       default                   default      ~/src/terva             9     31  done
//
// The optional columns yield one group at a time as the terminal narrows: the
// counters first, then HOME, then metadata. TURNS and TOOLS only ever climb,
// and the "· 4s" is time since the agent's last event.
func formatSwarmRow(r swarm.AgentSnapshot, maxWidth int) string {
	status := statusLabel(r.Status)
	age := formatAge(r.Started)
	metadata, home, progress := swarmLayout(maxWidth)
	left := fmt.Sprintf("%-9s  %-*s  %-8s  ", status, swarmIDWidth, truncateLineSafe(r.ID, swarmIDWidth), age)
	if metadata {
		left += fmt.Sprintf("%-12s  %-24s  %-10s  ",
			swarmMetadataCell(r.Provider, swarmMetadataProviderWidth),
			swarmMetadataCell(r.Model, swarmMetadataModelWidth),
			swarmMetadataCell(r.Reasoning, swarmMetadataReasoningWidth))
	}
	if home {
		left += fmt.Sprintf("%-*s  ", swarmHomeCellWidth, swarmHomeCell(r, swarmHomeCellWidth))
	}
	if progress {
		left += fmt.Sprintf("%5d  %5d  ", r.Turns, r.ToolCalls)
	}
	room := maxWidth - len([]rune(left))
	if room < 10 {
		room = 10
	}
	act := strings.ReplaceAll(r.Activity, "\n", " ")
	if act == "" {
		act = r.Task
	}
	// Quiet time rides the activity cell rather than taking a column of its
	// own: it qualifies the activity ("idle, and has been for 6m") and is
	// meaningless without it.
	if q := quietFor(r); q != "" {
		act += " · " + q
	}
	if len([]rune(act)) > room {
		act = string([]rune(act)[:room-3]) + "..."
	}
	row := left + act
	rowRunes := []rune(row)
	if len(rowRunes) > maxWidth {
		if maxWidth <= 3 {
			row = strings.Repeat(".", maxWidth)
		} else {
			row = string(rowRunes[:maxWidth-3]) + "..."
		}
	}
	return row
}

// swarmHomeCell names the tree a worker is homed in.
//
// It reads Origin, the project the agent belongs to, and falls back to Dir only
// for a record written before Origin existed. It never prefers Dir, because
// buildDetachedAgent overwrites Dir with the reader's own cwd for every
// reloaded agent, whichever project that agent came from. A column built on Dir
// would report a whole dashboard of other projects' agents as living here.
//
// A leading "*" marks a leased agent. Two workers of one project differ only in
// whether one holds its own checkout, so that is the fact the marker has to
// carry. The leased directory's own name would carry nothing: build.SlugAgent
// derives it from the agent id the ID column already prints.
func swarmHomeCell(r swarm.AgentSnapshot, width int) string {
	home := strings.TrimSpace(r.Origin)
	if home == "" {
		home = strings.TrimSpace(r.Dir)
	}
	if home == "" {
		return "-"
	}
	if r.Leased {
		return "*" + shortenPath(home, width-1)
	}
	return shortenPath(home, width)
}

// swarmMetadataCell gives inherited settings an explicit value instead of an
// empty cell. That keeps an unset reasoning override distinct from a missing
// column or an accidentally dropped field.
func swarmMetadataCell(value string, width int) string {
	value = strings.TrimSpace(value)
	if value == "" {
		value = "default"
	}
	return fmt.Sprintf("%-*s", width, truncateLineSafe(value, width))
}

// statusLabel returns a short, padded status badge. Kept stable across
// runs (no colours embedded) so tests can match it deterministically.
func statusLabel(s swarm.Status) string {
	switch s {
	case swarm.StatusPending:
		return i18n.T("● pend")
	case swarm.StatusRunning:
		return i18n.T("● run")
	case swarm.StatusDone:
		return i18n.T("✓ done")
	case swarm.StatusFailed:
		return i18n.T("✗ fail")
	case swarm.StatusKilled:
		return i18n.T("■ kill")
	case swarm.StatusDetached:
		return i18n.T("○ detach")
	}
	return string(s)
}

func formatAge(t time.Time) string {
	if t.IsZero() {
		return "-"
	}
	d := time.Since(t)
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	default:
		return fmt.Sprintf("%dd", int(d.Hours()/24))
	}
}
