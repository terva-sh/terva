package tools

import (
	"fmt"
	"strings"

	"terva.sh/terva/packages/core"
	"terva.sh/terva/packages/i18n"
	"terva.sh/terva/packages/provider"
)

// RouteLabel names a route in a line of text: the provider, the model, and the
// thinking effort when the route has one. A route that names nothing reads as
// "an unknown route": a caller booked the spend under a role and named no
// model. That is another fact than spend with no row at all, which
// terva_status prints as "no route recorded", so the two do not share words.
//
// One label for both surfaces that print a route, terva_status and the swarm
// recap, for the reason liveDelegatedLine gives: a coordinator that reads both
// must not find one route under two names.
func RouteLabel(r core.SpendRoute) string {
	if r.IsZero() {
		return i18n.P("spend.route.unknown", "an unknown route")
	}
	name := strings.TrimSpace(r.Provider + " " + r.Model)
	if r.Effort == "" {
		return name
	}
	return i18n.P("spend.route.effort", "%s, effort %s", name, r.Effort)
}

// SpendFigure renders what a usage cost: the price with the tokens beside it,
// or the tokens alone for a provider that prices nothing. Tokens are the
// honest figure there, as in liveDelegatedLine.
func SpendFigure(u provider.Usage) string {
	in, out := fmtTokens(u.PromptTokens()), fmtTokens(u.OutputTokens)
	if u.CostUSD > 0 {
		return fmt.Sprintf("$%.4f (%s in / %s out)", u.CostUSD, in, out)
	}
	return i18n.P("spend.figure.tokens", "%s in / %s out, no price", in, out)
}

// spendRouteLines renders the session's spend by role and route for
// terva_status: a header, then one line for each row. It returns nil for a
// session that spent on one route, because the totals above already say all
// that a single line would.
//
// Spend with no route recorded is the exception, and it always gets its line.
// A session that resumed from an older record would otherwise show nothing,
// and its reader could not tell that from a session on one route.
func spendRouteLines(rows []core.SpendRow) []string {
	routes, unrecorded := spendRouteCount(rows)
	if routes < 2 && !unrecorded && !hasAdvisorRow(rows) {
		return nil
	}
	lines := []string{i18n.P("status.spend.header", "spend by role and route:")}
	for _, r := range rows {
		if r.Role == core.SpendUnrecorded {
			// Spend from before the rows existed, or spend that a caller booked
			// with no role. It is inside the session total, so it gets a line.
			lines = append(lines, "  "+i18n.P("status.spend.unrecorded", "no route recorded: %s", SpendFigure(r.Usage)))
			continue
		}
		line := i18n.P("status.spend.row", "%s on %s: %s", string(r.Role), RouteLabel(r.Route()), SpendFigure(r.Usage))
		if r.Role == core.SpendSubAgent {
			line += ", " + i18n.P("status.spend.agents", "%d sub-agent(s)", r.Count)
		} else {
			line += ", " + i18n.P("status.spend.requests", "%d request(s)", r.Count)
		}
		if r.MaxPromptTokens > 0 {
			line += ", " + i18n.P("status.spend.max_prompt", "largest prompt %s", fmtTokens(r.MaxPromptTokens))
		}
		lines = append(lines, "  "+line)
	}
	return lines
}

// hasAdvisorRow reports whether an advisor spent anything. Advice is spend
// that the person bounded and wants to see, so its row prints even when the
// advisor is the host's own route and the count of routes is one.
func hasAdvisorRow(rows []core.SpendRow) bool {
	for _, r := range rows {
		if r.Role == core.SpendAdvisor {
			return true
		}
	}
	return false
}

// spendRouteCount counts the routes the rows spent on, and reports whether a
// row holds spend with no route recorded. Two roles on one route are one
// route.
//
// An unknown route counts as a route of its own. Nobody can say that it is the
// host's route, and a count that left it out would hide the one line that
// tells a coordinator its sub-agents ran on a model the session cannot name.
func spendRouteCount(rows []core.SpendRow) (routes int, unrecorded bool) {
	seen := map[core.SpendRoute]bool{}
	for _, r := range rows {
		if r.Role == core.SpendUnrecorded {
			unrecorded = true
			continue
		}
		seen[r.Route()] = true
	}
	return len(seen), unrecorded
}
