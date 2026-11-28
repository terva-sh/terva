package dialogs

import (
	"strings"

	"terva.sh/terva/packages/agent/modelreg"
	"terva.sh/terva/packages/i18n"
	"terva.sh/terva/packages/provider"
	"terva.sh/terva/packages/tui"
)

// RescueDialog offers a quick model swap when the active turn fails
// with a recoverable provider error (auth/rate/temporary). It looks
// and behaves like modelDialog — both ride the shared modelPicker
// core — but its candidate list excludes the pair that just failed
// and the selection carries the prompt to retry. The candidate list
// is built dynamically from the providers the user is currently
// logged in to — no static fallback config.
//
// The failed pair gets its own row above the list instead. A rate limit or
// an outage often clears in seconds, and then the same model is the one to
// retry on.
type RescueDialog struct {
	active   bool
	p        modelPicker
	failedAt string // failed provider/model pair, e.g. "kimi/kimi-for-coding"
	reason   string // short human-readable reason ("token expired", "rate limited", ...)
	prompt   string // the user prompt that should be retried on Select

	failedProvider, failedModel string
	// onRetry is true while the cursor sits on the retry row.
	onRetry bool
}

type rescueDialogAction struct {
	Select   bool
	Provider string
	Model    string
	Prompt   string
	// Retry marks a selection of the retry row: Provider/Model are the pair
	// that failed, and the session keeps it.
	Retry bool
	Close bool
}

func NewRescueDialog() *RescueDialog { return &RescueDialog{} }

// Open shows the dialog. current is the currently active model id so
// it can be excluded from the candidate list. loggedInProviders is
// the set of provider names with usable credentials right now.
func (d *RescueDialog) Open(current string, loggedInProviders []string, failedProvider, failedModel, reason, prompt string) {
	d.active = true
	d.reason = reason
	d.prompt = prompt
	d.failedAt = strings.TrimSpace(failedProvider + "/" + failedModel)
	d.failedProvider, d.failedModel = failedProvider, failedModel

	provSet := map[string]bool{}
	for _, p := range loggedInProviders {
		provSet[p] = true
	}
	var filtered []provider.Model
	for _, m := range modelreg.Active() {
		if !provSet[m.Provider] {
			continue
		}
		// The exact failed pair has the retry row.
		if m.Provider == failedProvider && m.ID == failedModel {
			continue
		}
		// Drop the currently-active model id (if it differs from
		// the failed one for some reason). The picker is meant to
		// help the user move *off* the broken pair.
		if m.ID == current {
			continue
		}
		filtered = append(filtered, m)
	}
	// current is "" here on purpose: the active model is excluded
	// from the list, so a you-are-here marker would never match.
	d.p.setCatalog(filtered, "", 12)
	d.setOnRetry(d.hasRetry())
}

// hasRetry reports whether the dialog offers the retry row. A filter hides
// it, because the filter searches the other models.
func (d *RescueDialog) hasRetry() bool {
	return d.failedModel != "" && d.p.query.Value() == ""
}

func (d *RescueDialog) setOnRetry(on bool) {
	d.onRetry = on
	d.p.blurred = on
}

func (d *RescueDialog) Close()       { d.active = false }
func (d *RescueDialog) Active() bool { return d != nil && d.active }

// Render mirrors modelDialog so a rescue prompt feels identical to
// every other picker in the TUI.
func (d *RescueDialog) Render(th tui.Theme, width int) []string {
	if !d.Active() {
		return nil
	}
	var lines []string
	header := i18n.T("rescue turn")
	if d.failedAt != "" && d.failedAt != "/" {
		header = i18n.T("rescue turn — %s failed", d.failedAt)
	}
	lines = append(lines, FrameHeader(th, header, width))

	if d.reason != "" {
		lines = append(lines, th.FG256(th.Warning, "  "+d.reason))
	}

	hint := d.p.hintLine(i18n.T("retry this turn on the same model or another (↑/↓, enter, esc to cancel) - type to filter"))
	lines = append(lines, th.FG256(th.Muted, hint))

	if d.hasRetry() {
		row := " ↻ " + i18n.T("retry on %s", d.failedAt)
		if d.onRetry {
			lines = append(lines, th.PadHighlight(row, width))
		} else {
			lines = append(lines, th.FG256(th.Muted, row))
		}
	}

	if len(d.p.view) == 0 {
		if len(d.p.all) == 0 {
			lines = append(lines, th.FG256(th.Muted, "  "+i18n.T("no other models available — log in to another provider with /login")))
		} else {
			lines = append(lines, th.FG256(th.Muted, "  "+i18n.T("no models match %q", d.p.query)))
		}
		lines = append(lines, FrameRule(th, width))
		return lines
	}

	lines = append(lines, d.p.renderRows(th, width)...)
	lines = append(lines, FrameRule(th, width))
	return lines
}

func (d *RescueDialog) HandleKey(k tui.Key) rescueDialogAction {
	switch k.Kind {
	case tui.KeyEsc:
		d.Close()
		return rescueDialogAction{Close: true}
	case tui.KeyEnter:
		prompt := d.prompt
		if d.onRetry {
			d.Close()
			return rescueDialogAction{Select: true, Retry: true, Provider: d.failedProvider, Model: d.failedModel, Prompt: prompt}
		}
		m, ok := d.p.selected()
		d.Close()
		if !ok {
			return rescueDialogAction{Close: true}
		}
		return rescueDialogAction{Select: true, Provider: m.Provider, Model: m.ID, Prompt: prompt}
	case tui.KeyUp, tui.KeyPageUp:
		if d.onRetry {
			return rescueDialogAction{}
		}
		if d.hasRetry() && d.p.cursor == 0 {
			d.setOnRetry(true)
			return rescueDialogAction{}
		}
	case tui.KeyDown, tui.KeyPageDown:
		if d.onRetry && len(d.p.view) > 0 {
			d.setOnRetry(false)
			return rescueDialogAction{}
		}
	}
	// The picker takes what this dialog did not claim, the same order the model
	// dialog uses: an explicit binding beats the filter's readline chords.
	d.p.handleNavKey(k)
	// A filter hides the retry row, so the cursor moves to the matches.
	if d.onRetry && !d.hasRetry() {
		d.setOnRetry(false)
	}
	return rescueDialogAction{}
}
