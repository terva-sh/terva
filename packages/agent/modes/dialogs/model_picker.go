package dialogs

// modelPicker is the shared filter/scroll/render core behind the
// /model picker and the rescue picker (TUI plan Phase 1.2). The two
// dialogs were ~80% copy-paste and had drifted: rescue was missing
// capability filters, page keys, stable column widths, and the
// vision glyph. Both now ride the same core and differ only in how
// they build the candidate catalog and what their selection means.

import (
	"fmt"
	"sort"
	"strings"

	"github.com/mattn/go-runewidth"

	"terva.sh/terva/packages/i18n"
	"terva.sh/terva/packages/provider"
	"terva.sh/terva/packages/tui"
)

type modelPicker struct {
	all     []provider.Model // full catalog, sorted (favorites first)
	view    []provider.Model // filtered view shown to the user
	cursor  int
	current string      // currently active model id ("" = no you-are-here marker)
	query   tui.LineBuf // live filter text typed by the user, with its own cursor
	vp      Viewport
	maxRows int // scroll window height

	// favorites are "provider/id" keys pinned to the top of the list and
	// flagged with a ★. Set before setCatalog (nil = no favorites, e.g. the
	// rescue picker), so setCatalog's signature stays unchanged.
	favorites map[string]bool

	// hidden are "provider/id" keys the user's visibility rules keep out of the
	// list. Set alongside favorites, and the exact inverse of them in intent:
	// favorites raise a few models, this lowers the many.
	//
	// Hidden models stay in `all` rather than being dropped from it. The
	// ":hidden" filter token has to be able to show them — otherwise a model
	// hidden by a broad pattern could never be found again to un-hide — and the
	// toggle needs a row to act on.
	hidden map[string]bool

	// blurred drops the cursor highlight while the owning dialog's own row
	// holds the cursor (the rescue picker's retry row).
	blurred bool

	// Column widths are computed once in setCatalog across the entire
	// catalog so the layout stays stable while the user scrolls or
	// filters. Recomputing per visible window would make the columns
	// jitter left/right whenever rows entered or left the band.
	provW int
	idW   int
}

// setCatalog installs the candidate models (sorting them), remembers
// the current model id for the ● marker and cursor snap, and resets
// the filter.
func (p *modelPicker) setCatalog(models []provider.Model, current string, maxRows int) {
	p.all = sortModelsFavFirst(models, p.favorites)
	p.current = current
	p.query.Clear()
	p.maxRows = maxRows
	p.provW, p.idW = columnWidths(p.all)
	p.refilter()
}

// refilter rebuilds view from all according to query, and snaps the
// cursor to either the current model (if visible) or the first row.
//
// Query words starting with ':' are capability filters (":img",
// ":reasoning" — see capFilterToken); the rest fuzzy-matches
// provider/id/name. Tokens must be split off BEFORE
// normalizeModelQuery, which strips the ':' marker.
//
// ":hidden" is the one token that is not a capability. It filters TO the
// hidden models rather than merely including them, which is what every other
// token does (":img" shows image models, not "all models plus image ones") and
// what the job needs: you type it to find something you hid so you can put it
// back, and mixing it with two hundred visible rows would defeat that.
func (p *modelPicker) refilter() {
	var capFilters []provider.Capability
	var textParts []string
	showHidden := false
	for _, tok := range strings.Fields(p.query.Value()) {
		if strings.HasPrefix(tok, ":") {
			if hiddenFilterToken(tok[1:]) {
				showHidden = true
				continue
			}
			if c, ok := capFilterToken(tok[1:]); ok {
				capFilters = append(capFilters, c)
				continue
			}
			// Unrecognized (or still being typed) token: no effect.
			continue
		}
		textParts = append(textParts, tok)
	}
	needle := normalizeModelQuery(strings.Join(textParts, " "))

	out := make([]provider.Model, 0, len(p.all))
	for _, m := range p.all {
		// Hidden is a gate on every other filter, not one more predicate
		// beside them: without ":hidden" a hidden model can never appear, and
		// with it nothing else can.
		if p.hidden[modelKey(m)] != showHidden {
			continue
		}
		if needle != "" && !strings.Contains(normalizeModelQuery(m.Provider+" "+m.ID+" "+m.DisplayName), needle) {
			continue
		}
		matched := true
		for _, c := range capFilters {
			if !m.Has(c) {
				matched = false
				break
			}
		}
		if !matched {
			continue
		}
		out = append(out, m)
	}
	p.view = out
	p.cursor = 0
	for i, m := range p.view {
		if p.current != "" && m.ID == p.current {
			p.cursor = i
			break
		}
	}
}

// cursorToKey moves the cursor to the first view row whose modelKey matches
// key; a no-op when key is empty or not in the current view. The shared way to
// keep a selection on the same model across a re-sort or catalog refresh
// (setCatalog/refilter otherwise snap to the active model or row 0).
func (p *modelPicker) cursorToKey(key string) {
	if key == "" {
		return
	}
	for i, m := range p.view {
		if modelKey(m) == key {
			p.cursor = i
			return
		}
	}
}

// reload re-installs the catalog (re-sorting for the current favorites) while
// preserving the live filter and the highlighted model — for a favorite-toggle
// re-sort or a background-discovery refresh. Plain setCatalog drops both.
func (p *modelPicker) reload(models []provider.Model) {
	q := p.query.Value()
	sel := ""
	if m, ok := p.selected(); ok {
		sel = modelKey(m)
	}
	p.setCatalog(models, p.current, p.maxRows)
	if q != "" {
		p.query.SetValue(q)
		p.refilter()
	}
	p.cursorToKey(sel)
}

// reloadKeepingPlace reloads like reload, but when the model the cursor was on
// is no longer in the view it holds the cursor at the same INDEX instead of
// letting refilter snap it back to the active model or row 0.
//
// That is the hide toggle's case: the row under the cursor is exactly the one
// leaving the list, so cursorToKey inside reload can never find it. Holding the
// index lands the cursor on the row that just slid up into the vacated slot —
// the next model down — so hiding a run of models is one keypress each. Snapping
// to the top instead cost a dozen or more downstrokes per model on a long list.
func (p *modelPicker) reloadKeepingPlace(models []provider.Model) {
	idx := p.cursor
	sel := ""
	if m, ok := p.selected(); ok {
		sel = modelKey(m)
	}
	p.reload(models)
	if len(p.view) == 0 {
		p.cursor = 0
		return
	}
	// The row survived the reload (nothing left the list): reload already put
	// the cursor back on it, and that beats an index, which a re-sort can move.
	if m, ok := p.selected(); ok && sel != "" && modelKey(m) == sel {
		return
	}
	if idx >= len(p.view) {
		idx = len(p.view) - 1
	}
	if idx < 0 {
		idx = 0
	}
	p.cursor = idx
}

// handleNavKey consumes cursor movement and filter editing, and
// reports whether it handled the key. Enter/Esc are left to the
// owning dialog, whose semantics differ.
func (p *modelPicker) handleNavKey(k tui.Key) bool {
	switch k.Kind {
	case tui.KeyUp:
		if p.cursor > 0 {
			p.cursor--
		}
	case tui.KeyDown:
		if p.cursor < len(p.view)-1 {
			p.cursor++
		}
	case tui.KeyPageUp:
		if len(p.view) > 0 {
			p.cursor -= p.maxRows
			if p.cursor < 0 {
				p.cursor = 0
			}
		}
	case tui.KeyPageDown:
		if len(p.view) > 0 {
			p.cursor += p.maxRows
			if p.cursor >= len(p.view) {
				p.cursor = len(p.view) - 1
			}
		}
	default:
		// Everything else the filter can use is the filter's: typing, cursor
		// movement, the kills. Only a text change re-filters, so moving the
		// cursor does not snap the highlighted row back to the top.
		consumed, changed := p.query.HandleKey(k)
		if changed {
			p.refilter()
		}
		return consumed
	}
	return true
}

// selected returns the model under the cursor.
func (p *modelPicker) selected() (provider.Model, bool) {
	if len(p.view) == 0 || p.cursor < 0 || p.cursor >= len(p.view) {
		return provider.Model{}, false
	}
	return p.view[p.cursor], true
}

// hintLine builds the muted hint row: the query-aware match count
// while filtering, otherwise the dialog's base hint.
func (p *modelPicker) hintLine(base string) string {
	if p.query.Value() == "" {
		return base
	}
	// The caret rides in the hint, because the hint is the only place the
	// filter text appears. A cursor the user cannot see is one they cannot aim.
	shown := p.query.Render(tui.LineCaret)
	if len(p.view) == 1 {
		return i18n.T("filter: %s (%d match)", shown, len(p.view))
	}
	return i18n.T("filter: %s (%d matches)", shown, len(p.view))
}

// renderRows returns the model rows in the scroll window (cursor row
// highlighted) plus the more-above/below and position indicators.
// The caller renders its own header, hint, and empty states.
func (p *modelPicker) renderRows(th tui.Theme, width int) []string {
	var lines []string
	// Centred: the model list is filtered as you type, so the rows under the
	// cursor change constantly and holding the cursor still reads better.
	p.vp.Fit(len(p.view), p.maxRows)
	p.vp.Center(p.cursor)
	start, end := p.vp.Window()
	for i := start; i < end; i++ {
		m := p.view[i]
		reason := " "
		if m.Has(provider.CapReasoning) {
			reason = "✦"
		}
		// Vision marker, same column family as the reasoning glyph.
		// Most models carry it (the capability defaults true); its
		// absence is the signal — a text-only model in a session full
		// of screenshots is worth noticing before picking it.
		vision := " "
		if m.Has(provider.CapImageInput) {
			vision = "◈"
		}
		tag := ""
		switch {
		case m.Speculative:
			tag = i18n.T("[speculative] ")
		case m.Synthetic:
			// Exists ONLY because the operator wrote it into models.json:
			// no catalog row, no discovery. Ranked above the [edited] arm
			// because a synthetic model is user-sourced too, so the order
			// is what separates them. Worth its own word: [edited] invites
			// "reset it and see", and here that deletes the row.
			tag = i18n.T("[custom] ")
		case m.Source == "user":
			// A models.json entry tweaking a row some lower layer supplied.
			// Resetting this one restores the catalog values.
			tag = i18n.T("[edited] ")
		case m.Source == "live":
			tag = i18n.T("[live] ")
		}
		// Prefixed AFTER the switch above, which assigns rather than appends:
		// a hidden model that is also [live] must keep both labels, and setting
		// this first would let the switch quietly drop it.
		//
		// Only reachable under ":hidden", where every row is hidden — labelled
		// anyway, so the list cannot be mistaken for the normal one once the
		// token has scrolled out of view.
		if p.hidden[modelKey(m)] {
			tag = i18n.T("[hidden] ") + tag
		}
		curMark := "  "
		if p.current != "" && m.ID == p.current {
			curMark = "● "
		}
		favMark := "  "
		if p.favorites[modelKey(m)] {
			favMark = "★ "
		}
		plain := fmt.Sprintf(" %s%s%s   %s %s%s  %s%s",
			curMark, favMark,
			padRight(m.Provider, p.provW),
			padRight(pickerLead(m), p.idW),
			reason, vision, tag, pickerTrail(m))
		if i == p.cursor && !p.blurred {
			lines = append(lines, th.PadHighlight(plain, width))
		} else {
			lines = append(lines, th.FG256(th.Muted, plain))
		}
	}

	if start > 0 {
		lines = append(lines, WindowMoreAbove(th, start))
	}
	if end < len(p.view) {
		lines = append(lines, WindowMoreBelow(th, len(p.view), end))
	}
	if len(p.view) > p.maxRows {
		lines = append(lines, th.FG256(th.Muted, fmt.Sprintf("   (%d/%d)", p.cursor+1, len(p.view))))
	}
	return lines
}

// hiddenFilterToken reports whether a ":token" spelling asks for the hidden
// models. Several spellings for the same reason the capability tokens have
// them: the picker is typed blind, and guessing wrong should not silently show
// the wrong list.
func hiddenFilterToken(tok string) bool {
	switch strings.ToLower(tok) {
	case "hidden", "hide", "hides":
		return true
	}
	return false
}

// capFilterToken maps a ":token" spelling (without the colon) to the
// capability it filters on. Several aliases per capability because the
// picker is typed blind.
func capFilterToken(tok string) (provider.Capability, bool) {
	switch strings.ToLower(tok) {
	case "img", "image", "images", "vision":
		return provider.CapImageInput, true
	case "reasoning", "reason", "thinking":
		return provider.CapReasoning, true
	case "imggen", "imagegen", "image-gen", "image-out", "imageout":
		return provider.CapImageOutput, true
	}
	return "", false
}

// sortedModels returns a fresh slice sorted by provider, then model id.
func sortedModels(in []provider.Model) []provider.Model {
	out := append([]provider.Model(nil), in...)
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Provider != out[j].Provider {
			return out[i].Provider < out[j].Provider
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// modelKey is the "provider/id" identity used for favorites (ids can collide
// across providers, so the provider must be part of the key).
func modelKey(m provider.Model) string { return m.Provider + "/" + m.ID }

// sortModelsFavFirst sorts like sortedModels but floats favorited models to
// the top (in their natural order among themselves). A nil/empty fav map gives
// exactly sortedModels' order, so non-favorite callers are unaffected.
func sortModelsFavFirst(in []provider.Model, fav map[string]bool) []provider.Model {
	out := append([]provider.Model(nil), in...)
	sort.SliceStable(out, func(i, j int) bool {
		fi, fj := fav[modelKey(out[i])], fav[modelKey(out[j])]
		if fi != fj {
			return fi // favorites first
		}
		if out[i].Provider != out[j].Provider {
			return out[i].Provider < out[j].Provider
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// toggleFavorite flips the selected model's favorite flag in the local set,
// re-sorts so it floats to/from the top, and keeps the cursor on it. Returns
// the model, its new state, and whether anything was toggled (false when the
// list is empty). The caller persists the change.
func (p *modelPicker) toggleFavorite() (provider.Model, bool, bool) {
	m, ok := p.selected()
	if !ok {
		return provider.Model{}, false, false
	}
	if p.favorites == nil {
		p.favorites = map[string]bool{}
	}
	key := modelKey(m)
	on := !p.favorites[key]
	if on {
		p.favorites[key] = true
	} else {
		delete(p.favorites, key)
	}
	// reload re-sorts for the changed favorites and keeps the cursor on m.
	p.reload(p.all)
	return m, on, true
}

// toggleHidden flips the selected model's hidden flag in the local set.
// Returns the model, its new state, and whether anything was toggled (false
// when the list is empty). The caller persists it, and reloads the list the row
// has to leave — with reloadKeepingPlace, so the cursor stays at that spot.
//
// The local flip is safe even though the stored form is an ordered rule list:
// config.ToggleHiddenModel guarantees the model ends in the state asked for,
// rescuing it from a broad pattern if need be, so the optimistic local answer
// and the persisted one always agree.
//
// Unlike toggleFavorite this does NOT re-sort: the row is about to leave the
// list either way (under ":hidden" a restored model vanishes from it), so the
// cursor is held by position rather than by identity. That is what lets the
// user hide — or un-hide — several in a row without walking back down the list.
func (p *modelPicker) toggleHidden() (provider.Model, bool, bool) {
	m, ok := p.selected()
	if !ok {
		return provider.Model{}, false, false
	}
	if p.hidden == nil {
		p.hidden = map[string]bool{}
	}
	key := modelKey(m)
	on := !p.hidden[key]
	if on {
		p.hidden[key] = true
	} else {
		delete(p.hidden, key)
	}
	return m, on, true
}

// normalizeModelQuery lowercases and strips punctuation so fuzzy
// substring matching works on both the query and haystacks. "opus46"
// and "opus-4-6" both become "opus46".
func normalizeModelQuery(s string) string {
	var sb strings.Builder
	sb.Grow(len(s))
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			sb.WriteRune(r)
		case r >= 'A' && r <= 'Z':
			sb.WriteRune(r + ('a' - 'A'))
		}
	}
	return sb.String()
}

// columnWidths returns the display-cell width of the longest provider
// name and the longest lead label in rows. Each column is clamped to a
// minimum so a single-row filter still renders sensibly, and the lead
// column to a MAXIMUM so one ollama id
// (hf.co/unsloth/Qwen3-Coder-30B-A3B-Instruct-GGUF:Q4_K_XL and friends)
// cannot widen every other row off the terminal. padRight ellipsizes
// whatever overruns; the full text still trails the row.
func columnWidths(rows []provider.Model) (provW, idW int) {
	const minProv, minID, maxID = 6, 12, 32
	provW, idW = minProv, minID
	for _, m := range rows {
		if w := runewidth.StringWidth(m.Provider); w > provW {
			provW = w
		}
		if w := runewidth.StringWidth(pickerLead(m)); w > idW {
			idW = w
		}
	}
	if idW > maxID {
		idW = maxID
	}
	return
}

// pickerLead and pickerTrail split a row into the column you scan and the
// detail that follows it. Normally that is id then display name. A model
// the operator renamed in models.json SWAPS them: their name leads and the
// id trails. The id is the thing they renamed away from, so burying it
// would be wrong — but it has no business setting the column width for
// every other row either.
func pickerLead(m provider.Model) string { return m.Label() }

func pickerTrail(m provider.Model) string {
	if m.DisplayNameSet && m.DisplayName != "" {
		return m.ID
	}
	return m.DisplayName
}

// padRight returns s padded with spaces on the right so its display
// width equals w. Truncates with an ellipsis when s is too wide to
// avoid blowing out the column.
func padRight(s string, w int) string {
	cw := runewidth.StringWidth(s)
	if cw == w {
		return s
	}
	if cw < w {
		return s + strings.Repeat(" ", w-cw)
	}
	return runewidth.Truncate(s, w, "…")
}
