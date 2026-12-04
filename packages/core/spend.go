package core

import (
	"strings"

	"terva.sh/terva/packages/provider"
)

// SpendRole says who spent a usage that a session booked.
type SpendRole string

const (
	// SpendHost is a request of the session's own turns.
	SpendHost SpendRole = "host"
	// SpendSubAgent is what a sub-agent spent on the session's behalf. It is
	// the one role that counts toward Agent.DelegatedCost.
	SpendSubAgent SpendRole = "sub-agent"
	// SpendInternal is a model call the harness made for the session outside
	// its turns: a compaction, or a host's one-off completion.
	SpendInternal SpendRole = "internal"
	// SpendAdvisor is a call to an advisor model.
	SpendAdvisor SpendRole = "advisor"
	// SpendUnrecorded is the part of the session total that no booking gave a
	// role. Agent.SpendByRoute derives it, and no caller books under it. A
	// session record written before the rows existed resumes with its earlier
	// spend here.
	SpendUnrecorded SpendRole = "unrecorded"
)

// SpendRoute is where a request ran: a provider, a model, and a thinking
// effort. An empty Effort is the model's own default.
type SpendRoute struct {
	Provider string `json:"provider,omitempty"`
	Model    string `json:"model,omitempty"`
	Effort   string `json:"effort,omitempty"`
}

// IsZero reports whether the route names nothing.
func (r SpendRoute) IsZero() bool { return r == SpendRoute{} }

// SpendRouteOf returns the route of req as sent to providerID. The effort is
// read off the request: an effort nobody chose is empty, which reads as the
// model's default, and an explicit choice of none is "off", so the two stay
// apart.
func SpendRouteOf(providerID string, req provider.Request) SpendRoute {
	r := SpendRoute{Provider: providerID, Model: req.Model}
	if req.ReasoningSet {
		r.Effort = provider.NormalizeReasoning(req.Reasoning)
		if r.Effort == "" {
			r.Effort = "off"
		}
	}
	return r
}

// normalized returns the route with its effort in one spelling. Every door
// into a ledger passes through it, so "min" from one caller and "minimum" from
// another are one route and not two.
//
// An empty effort stays empty: nobody chose one. Any spelling of none becomes
// "off", as in SpendRouteOf.
func (r SpendRoute) normalized() SpendRoute {
	r.Provider, r.Model, r.Effort = strings.TrimSpace(r.Provider), strings.TrimSpace(r.Model), strings.TrimSpace(r.Effort)
	if r.Effort == "" {
		return r
	}
	if r.Effort = provider.NormalizeReasoning(r.Effort); r.Effort == "" {
		r.Effort = "off"
	}
	return r
}

// Spend is one usage booked against a session, with who spent it and where.
type Spend struct {
	Role  SpendRole
	Route SpendRoute
	// Source names the surface of an internal call, such as "side_chat". It
	// travels to the usage record, and the rows do not divide by it.
	Source string
	Usage  provider.Usage
	// MaxPromptTokens is the prompt size of the largest single request inside
	// Usage. Zero means that Usage is one request, so its own prompt size
	// stands. A sub-agent's usage sums many requests, and no sum gives the
	// largest one back, so its caller sets this.
	MaxPromptTokens int
}

// maxPrompt returns the largest prompt the booking can vouch for. A sub-agent
// booking with no figure vouches for none, because its usage is a sum.
func (s Spend) maxPrompt() int {
	if s.MaxPromptTokens > 0 || s.Role == SpendSubAgent {
		return s.MaxPromptTokens
	}
	return s.Usage.PromptTokens()
}

// SpendRow is what one role spent on one route.
type SpendRow struct {
	Role     SpendRole `json:"role"`
	Provider string    `json:"provider"`
	Model    string    `json:"model"`
	Effort   string    `json:"effort"`
	// Count is the number of bookings in the row. For a sub-agent row that is
	// the number of sub-agents that ran on the route. For every other role it
	// is the number of model requests.
	Count int            `json:"count"`
	Usage provider.Usage `json:"usage"`
	// MaxPromptTokens is the prompt size of the largest single request on this
	// role and route.
	MaxPromptTokens int `json:"max_prompt_tokens"`
}

// Route returns the row's route.
func (r SpendRow) Route() SpendRoute {
	return SpendRoute{Provider: r.Provider, Model: r.Model, Effort: r.Effort}
}

// SpendLedger keeps what each role spent on each route, in the order the pairs
// first appeared. The zero value is ready to use. It is not safe for
// concurrent use, so its owner holds a lock around it.
type SpendLedger struct {
	rows []SpendRow
}

// Book adds one booking as one count. A booking with no role or no usage adds
// nothing, so a caller that drops its role shows up as spend with no row.
func (l *SpendLedger) Book(s Spend) {
	if s.Usage == (provider.Usage{}) {
		return
	}
	l.add(SpendRow{
		Role:            s.Role,
		Provider:        s.Route.Provider,
		Model:           s.Route.Model,
		Effort:          s.Route.Effort,
		Count:           1,
		Usage:           s.Usage,
		MaxPromptTokens: s.maxPrompt(),
	})
}

// Merge adds rows that another ledger kept, with their counts.
func (l *SpendLedger) Merge(rows []SpendRow) {
	for _, r := range rows {
		l.add(r)
	}
}

func (l *SpendLedger) add(r SpendRow) {
	r.Role = SpendRole(strings.TrimSpace(string(r.Role)))
	if r.Role == "" || r.Role == SpendUnrecorded {
		return
	}
	route := r.Route().normalized()
	r.Provider, r.Model, r.Effort = route.Provider, route.Model, route.Effort
	for i := range l.rows {
		have := &l.rows[i]
		if have.Role != r.Role || have.Route() != r.Route() {
			continue
		}
		have.Count += r.Count
		have.Usage = have.Usage.Add(r.Usage)
		if r.MaxPromptTokens > have.MaxPromptTokens {
			have.MaxPromptTokens = r.MaxPromptTokens
		}
		return
	}
	l.rows = append(l.rows, r)
}

// Rows returns a copy of the rows.
func (l *SpendLedger) Rows() []SpendRow {
	return append([]SpendRow(nil), l.rows...)
}

// SumSpend adds up the usage of the rows that keep returns true for. A nil
// keep takes every row.
func SumSpend(rows []SpendRow, keep func(SpendRow) bool) provider.Usage {
	var sum provider.Usage
	for _, r := range rows {
		if keep == nil || keep(r) {
			sum = sum.Add(r.Usage)
		}
	}
	return sum
}

// unrecordedSpend returns what total holds past the rows: the spend that no
// booking gave a role. ok is false when the rows account for the total.
//
// The token counts are exact. The two cost figures are sums of floats in two
// orders, so a difference below a hundredth of a cent is rounding and not
// spend.
//
// Tokens or a price make a remainder. The saving from the cache does not: it
// is money nobody paid, so a difference in that figure alone is no spend, and
// a row for it would print as nothing spent on no route.
func unrecordedSpend(total provider.Usage, rows []SpendRow) (rest provider.Usage, ok bool) {
	booked := SumSpend(rows, nil)
	sub := func(x, y int) int {
		if x < y {
			return 0
		}
		return x - y
	}
	rest = provider.Usage{
		InputTokens:       sub(total.InputTokens, booked.InputTokens),
		OutputTokens:      sub(total.OutputTokens, booked.OutputTokens),
		CacheReadTokens:   sub(total.CacheReadTokens, booked.CacheReadTokens),
		CacheWriteTokens:  sub(total.CacheWriteTokens, booked.CacheWriteTokens),
		ReasoningTokens:   sub(total.ReasoningTokens, booked.ReasoningTokens),
		ImageOutputTokens: sub(total.ImageOutputTokens, booked.ImageOutputTokens),
	}
	const rounding = 1e-4
	if d := total.CostUSD - booked.CostUSD; d > rounding {
		rest.CostUSD = d
	}
	if rest == (provider.Usage{}) {
		return rest, false
	}
	if d := total.CacheSavedUSD - booked.CacheSavedUSD; d > rounding {
		rest.CacheSavedUSD = d
	}
	return rest, true
}
