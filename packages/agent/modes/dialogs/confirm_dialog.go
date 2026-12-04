package dialogs

import (
	"fmt"
	"strings"
	"sync"
	"time"

	"terva.sh/terva/packages/core/permission"
	"terva.sh/terva/packages/i18n"
	"terva.sh/terva/packages/tui"
)

// ConfirmRequest is one pending confirmation. The agent goroutine
// writes it onto the interactive's queue, the TUI renders the
// dialog, and the user's answer goes back through `resp`.
type ConfirmRequest struct {
	ToolName string
	Preview  string
	// Scopes are the gate's derived narrow-grant options (bash only
	// today). When non-empty the dialog offers a sixth option: persist
	// an allow rule scoped to these commands instead of the whole tool.
	Scopes []permission.GrantScope
	Resp   chan permission.ConfirmDecision
}

// ConfirmDialog is the inline prompt shown before every tool call
// when --no-yolo is on. It presents four options and routes the
// answer back through the pending request's response channel.
type ConfirmDialog struct {
	mu      sync.Mutex
	pending []*ConfirmRequest
	cursor  int
	// activeSince timestamps when the current request started
	// showing. Used only for debug/future UX (e.g. flashing the
	// dialog border after N seconds of no answer).
	activeSince time.Time
}

func NewConfirmDialog() *ConfirmDialog { return &ConfirmDialog{} }

// Enqueue adds a pending request. Multiple requests can queue up
// if the agent produces tool calls in parallel (via extensions);
// the TUI shows them one at a time, in order.
func (d *ConfirmDialog) Enqueue(req *ConfirmRequest) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.pending = append(d.pending, req)
	if len(d.pending) == 1 {
		d.cursor = 0
		d.activeSince = time.Now()
	}
}

// Active reports whether the dialog is consuming input (there's at
// least one pending request).
func (d *ConfirmDialog) Active() bool {
	if d == nil {
		return false
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	return len(d.pending) > 0
}

// CancelAll refuses every pending request (used when the user
// cancels the active turn or closes the session while the dialog
// is open). Safe to call when idle.
func (d *ConfirmDialog) CancelAll(reason string) {
	d.mu.Lock()
	pending := d.pending
	d.pending = nil
	d.mu.Unlock()
	for _, req := range pending {
		select {
		case req.Resp <- permission.ConfirmDecision{Allow: false, Reason: reason}:
		default:
		}
	}
}

// Remove drops a specific pending request without answering it. The carrier
// path uses it when the daemon reports the request already resolved (another
// client answered, or the turn's cancellation failed it closed) — the dialog
// must not stay up for, or double-answer, a settled request. A no-op when the
// request isn't pending (already answered locally).
func (d *ConfirmDialog) Remove(req *ConfirmRequest) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for idx, p := range d.pending {
		if p != req {
			continue
		}
		d.pending = append(d.pending[:idx], d.pending[idx+1:]...)
		if idx == 0 && len(d.pending) > 0 {
			d.cursor = 0
			d.activeSince = time.Now()
		}
		return
	}
}

// IsShowing reports whether req is the request on screen, as opposed to one
// queued behind it. A replay walks the cursor only on the one a viewer can see.
func (d *ConfirmDialog) IsShowing(req *ConfirmRequest) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return len(d.pending) > 0 && d.pending[0] == req
}

// AllowAllPending approves every pending request and drains the
// queue. Used by /yolo so any confirmation dialog already on screen
// resolves immediately as "yes".
func (d *ConfirmDialog) AllowAllPending() {
	d.mu.Lock()
	pending := d.pending
	d.pending = nil
	d.mu.Unlock()
	for _, req := range pending {
		select {
		case req.Resp <- permission.ConfirmDecision{Allow: true, RememberAll: true}:
		default:
		}
	}
}

// confirmOption is one rendered choice: a translated label and the
// decision picking it sends.
type confirmOption struct {
	label    string
	decision permission.ConfirmDecision
}

// confirmOptions lists the five fixed responses in vertical order. Keyed
// by index so HandleKey can send the right decision.
// Both the labels and the Reason strings are marked with i18n.M (declared at
// init) and translated at render time in optionsFor. A Reason reaches the
// model, but the operator reads it too, in the tool-view pane, which is why
// gate refusal reasons are translated. See the D3 amendment in
// docs/proposals/i18n-round-2.md.
var confirmOptions = []struct {
	label    string
	decision permission.ConfirmDecision
}{
	{
		label:    i18n.M("yes (run this call)"),
		decision: permission.ConfirmDecision{Allow: true},
	},
	{
		label:    i18n.M("yes, always this tool (skip prompts for this tool for the rest of the session)"),
		decision: permission.ConfirmDecision{Allow: true, RememberTool: true},
	},
	{
		label:    i18n.M("yes, always this tool, and save it (adds a permanent allow rule to your config)"),
		decision: permission.ConfirmDecision{Allow: true, PersistTool: true},
	},
	{
		label:    i18n.M("yes, always (skip all prompts for the rest of the session)"),
		decision: permission.ConfirmDecision{Allow: true, RememberAll: true},
	},
	{
		label:    i18n.M("no (refuse and let the model try something else)"),
		decision: permission.ConfirmDecision{Allow: false, Reason: i18n.M("user declined")},
	},
}

// optionsFor builds the option list for one request: the five fixed
// responses, plus — when the gate derived grant scopes for the call — a
// sixth, call-dependent one that persists rules scoped to the shown
// commands. Appended LAST on purpose: the fixed numbering (and the "5 =
// no" reflex) must never shift under a habitual answer, and a shifted
// refusal that lands on a grant would be the worst possible misfire.
func optionsFor(req *ConfirmRequest) []confirmOption {
	opts := make([]confirmOption, 0, len(confirmOptions)+1)
	for _, o := range confirmOptions {
		// o.decision is a value copy, so translating its Reason here cannot
		// disturb the package-level table the loop reads from.
		dec := o.decision
		if dec.Reason != "" {
			dec.Reason = i18n.T(dec.Reason)
		}
		opts = append(opts, confirmOption{label: i18n.T(o.label), decision: dec})
	}
	if len(req.Scopes) > 0 {
		displays := make([]string, len(req.Scopes))
		patterns := make([]string, len(req.Scopes))
		for i, s := range req.Scopes {
			displays[i] = s.Display
			patterns[i] = s.Pattern
		}
		opts = append(opts, confirmOption{
			label: i18n.T("yes, always “%s” — save (adds a permanent allow rule scoped to this command)", strings.Join(displays, ", ")),
			decision: permission.ConfirmDecision{
				Allow:         true,
				PersistTool:   true,
				PersistScopes: patterns,
			},
		})
	}
	return opts
}

// HandleKey advances the selection or resolves the dialog. Returns
// true when a decision was sent back to the agent (the dialog may
// remain Active if there are more queued requests behind it).
func (d *ConfirmDialog) HandleKey(k tui.Key) bool {
	d.mu.Lock()
	if len(d.pending) == 0 {
		d.mu.Unlock()
		return false
	}
	req := d.pending[0]
	opts := optionsFor(req)

	switch k.Kind {
	case tui.KeyUp:
		if d.cursor > 0 {
			d.cursor--
		}
		d.mu.Unlock()
		return false
	case tui.KeyDown:
		if d.cursor < len(opts)-1 {
			d.cursor++
		}
		d.mu.Unlock()
		return false
	case tui.KeyEsc, tui.KeyCtrlC:
		// Treat esc/ctrl+c as "no, refuse this tool call". The
		// active turn can separately be cancelled by the outer esc
		// handler, but for the dialog itself, we must always answer
		// so the agent goroutine unblocks.
		d.pending = d.pending[1:]
		if len(d.pending) > 0 {
			d.cursor = 0
			d.activeSince = time.Now()
		}
		d.mu.Unlock()
		req.Resp <- permission.ConfirmDecision{Allow: false, Reason: i18n.T("user cancelled")}
		return true
	case tui.KeyEnter:
		selected := opts[min(d.cursor, len(opts)-1)].decision
		d.pending = d.pending[1:]
		if len(d.pending) > 0 {
			d.cursor = 0
			d.activeSince = time.Now()
		}
		d.mu.Unlock()
		req.Resp <- selected
		return true
	}

	// Numeric shortcuts 1..N (N = 5 fixed options, 6 with a scoped grant).
	if k.Kind == tui.KeyRune && k.Rune >= '1' && k.Rune <= '9' {
		idx := int(k.Rune - '1')
		if idx >= 0 && idx < len(opts) {
			selected := opts[idx].decision
			d.pending = d.pending[1:]
			if len(d.pending) > 0 {
				d.cursor = 0
				d.activeSince = time.Now()
			}
			d.mu.Unlock()
			req.Resp <- selected
			return true
		}
	}

	d.mu.Unlock()
	return false
}

// Render draws the dialog for the head-of-queue request.
func (d *ConfirmDialog) Render(th tui.Theme, width int) []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.pending) == 0 {
		return nil
	}
	req := d.pending[0]
	cursor := d.cursor
	queued := len(d.pending) - 1

	var lines []string
	title := i18n.T("confirm tool call")
	if queued > 0 {
		title = i18n.T("confirm tool call  (%d more queued)", queued)
	}
	lines = append(lines, FrameHeader(th, title, width))

	toolLine := "  " + th.FG256(th.Tool, req.ToolName)
	// A preview of more than one line, such as a watcher's plan, shows each
	// line in full under the first. The person approves what they can read.
	first, rest, multi := strings.Cut(req.Preview, "\n")
	switch {
	case !multi:
		// A one-line preview keeps its place beside the tool's name.
		if first != "" {
			toolLine += "  " + th.FG256(th.Muted, first)
		}
		lines = append(lines, toolLine)
	default:
		// 🚨 The first line of a watcher's preview is its whole command.
		// Every line wraps, the first too, so no part of a command that a
		// person approves runs off the edge.
		lines = append(lines, toolLine)
		limit := max(width-6, 10)
		for _, l := range strings.Split(first+"\n"+rest, "\n") {
			for _, seg := range tui.WrapANSILine(l, limit) {
				lines = append(lines, "    "+th.FG256(th.Muted, seg))
			}
		}
	}
	lines = append(lines, "")
	opts := optionsFor(req)
	lines = append(lines, th.FG256(th.Muted, i18n.T("choose (\u2191/\u2193 or 1-%d, enter to pick, esc to refuse):", len(opts))))

	for i, opt := range opts {
		label := opt.label
		prefix := fmt.Sprintf("  %d. ", i+1)
		plain := prefix + label
		// Truncate the tail if the line would exceed width; keeps
		// the option numbers always visible.
		if visibleLen(plain) > width-2 {
			if width <= 5 {
				plain = "..."[:max(0, width-2)]
			} else {
				plain = plain[:width-5] + "..."
			}
		}
		if i == cursor {
			lines = append(lines, th.PadHighlight(plain, width))
		} else {
			lines = append(lines, th.FG256(th.Muted, plain))
		}
	}
	lines = append(lines, FrameRule(th, width))
	return lines
}

// visibleLen is a cheap char-count; ANSI codes aren't in the raw
// text at this point so len() is fine.
func visibleLen(s string) int { return strings.Count(s, "") - 1 }
