package workspace

import (
	"terva.sh/terva/packages/agent/config"
	"terva.sh/terva/packages/agent/modelreg"
	"terva.sh/terva/packages/core"
	"terva.sh/terva/packages/core/i18n"
	"terva.sh/terva/packages/provider"
)

// recapSaving holds what the delegation-saving lines of a recap need
// (TKT-01M8YH38FJ). The host route prices the counterfactual. hostSpent is
// what the session spent on its own turns so far. delegated is what its
// sub-agents spent so far, this batch included.
type recapSaving struct {
	hostProvider, hostModel string
	find                    func(providerID, model string) (provider.Model, error)
	hostSpent, delegated    float64
}

// delegationSavingLines writes the two lines a recap ends with under a cost
// posture: what the batch would have cost on the host model, and the
// session's split between the host and its sub-agents. It returns "" when
// neither line applies.
//
// 🔑 Feedback inside the conversation is the closest thing to a reward that
// the harness can give a model. The recap is a turn that already exists, so
// the lines cost no extra turn and do not touch the cached prompt.
//
// The saving line is left out when any sub-agent route has no price, when the
// host model has no price, or when every sub-agent ran on the host route. A
// false saving is worse than none.
func delegationSavingLines(parts []core.Spend, rs recapSaving) string {
	var out string
	if line := savingLine(parts, rs); line != "" {
		out += line + "\n"
	}
	if rs.hostSpent > 0 || rs.delegated > 0 {
		out += i18n.P("swarm.summary.session_split", "This session so far: your own turns spent $%.4f, and sub-agents spent $%.4f.", rs.hostSpent, rs.delegated) + "\n"
	}
	if out == "" {
		return ""
	}
	return out + "\n"
}

func savingLine(parts []core.Spend, rs recapSaving) string {
	if rs.find == nil || rs.hostModel == "" {
		return ""
	}
	host, err := rs.find(rs.hostProvider, rs.hostModel)
	if err != nil || (host.PriceInput == 0 && host.PriceOutput == 0) {
		return ""
	}
	var spent, onHost float64
	priced := 0
	for _, p := range parts {
		// 🔑 A part on the host route counts at its own cost on both sides.
		// The line speaks of the whole batch, and a total without that part
		// would overstate the saving.
		if p.Route.Provider == rs.hostProvider && p.Route.Model == rs.hostModel {
			spent += p.Usage.CostUSD
			onHost += p.Usage.CostUSD
			continue
		}
		if p.Usage.CostUSD <= 0 {
			// A route with no price. The saving would be a guess.
			return ""
		}
		spent += p.Usage.CostUSD
		onHost += baseRateCost(host, p.Usage)
		priced++
	}
	if priced == 0 || onHost <= spent {
		return ""
	}
	return i18n.P("swarm.summary.saving", "On your own model, the work of this batch would cost about $%.4f. The sub-agents spent $%.4f.", onHost, spent)
}

// baseRateCost prices a usage at a model's base rates.
//
// 🚨 Not provider.ApplyCost. A sub-agent's usage is the sum of many requests,
// and ApplyCost picks a long-context sheet from the prompt length of the
// usage. The sum of many short prompts would select the long sheet and bill
// it at several times the base rate. The base rates understate a run of
// truly long prompts, so the estimate errs low, which is the safe side for a
// saving.
func baseRateCost(m provider.Model, u provider.Usage) float64 {
	const per = 1_000_000.0
	return float64(u.InputTokens)*m.PriceInput/per +
		float64(u.OutputTokens)*m.PriceOutput/per +
		float64(u.CacheReadTokens)*m.PriceCacheRead/per +
		float64(u.CacheWriteTokens)*m.PriceCacheWrite/per
}

// costPosture reports whether a posture is about cost, so the recap carries
// the saving lines. The parallel default makes no promise about cost.
func costPosture(posture string) bool {
	return posture == config.SwarmPostureOrchestrator || posture == config.SwarmPostureDelegate
}

// savingLinesFor builds the saving lines for a batch of finished rows, or ""
// when the session's prompt holds no cost posture.
func (s *wsSession) savingLinesFor(rows []swarmRecapRow) string {
	if s == nil || s.agent == nil || !costPosture(s.swarmPosture()) {
		return ""
	}
	var parts []core.Spend
	var batch float64
	for _, r := range rows {
		if r.missing || r.snap.Usage == (provider.Usage{}) {
			continue
		}
		parts = append(parts, swarmSpendParts(r.snap)...)
		batch += r.snap.Usage.CostUSD
	}
	if len(parts) == 0 {
		return ""
	}
	total, delegated := s.agent.Cost().CostUSD, s.agent.DelegatedCost().CostUSD
	return delegationSavingLines(parts, recapSaving{
		hostProvider: s.agent.Provider(),
		hostModel:    s.agent.Model(),
		find:         modelreg.FindModel,
		hostSpent:    total - delegated,
		// The batch books after its recap is written, so it is added here.
		delegated: delegated + batch,
	})
}
