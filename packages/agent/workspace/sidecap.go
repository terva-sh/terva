package workspace

import (
	"terva.sh/terva/packages/agent/build"
	"terva.sh/terva/packages/agent/config"
	"terva.sh/terva/packages/agent/ctrlproto"
	"terva.sh/terva/packages/agent/modelreg"
	"terva.sh/terva/packages/i18n"
	"terva.sh/terva/packages/provider"
)

// The output cap and the reasoning setting each Stage writing tool sends.
//
// 🚨 A request that leaves ReasoningSet false takes the model's default
// reasoning (provider.EffectiveReasoning). On the OpenAI-compatible reasoning
// path and on adaptive Anthropic models the thinking counts against
// max_tokens, so a cap sized for the answer alone spent itself thinking and
// the draft came back empty or cut (TKT-01MAAQ1TVS1). Every writing tool
// therefore states its reasoning on purpose, through sideBudgetFor.
//
// The split is the person's decision of 2026-12-20, recorded on that ticket.
// The tools that write short prose while the user waits turn reasoning off.
// The tools that read a whole card or scene and answer in JSON think at the
// session's level, and their cap grows by that level's budget.

// writingTool is one Stage writing tool: the answer it needs room for, and
// whether it thinks first.
type writingTool struct {
	// answer is the built-in room the reply itself needs, in output tokens.
	answer int
	// thinks keeps reasoning at the caller's level and adds the level's
	// budget to the cap. False sends reasoning off explicitly.
	thinks bool
	// capKey names the tool in the stage_output_caps block. Empty means the
	// person cannot change this tool's room.
	capKey string
	// inherits names the stage_output_caps key that stands in when capKey is
	// unset, before the built-in value.
	inherits string
	// character marks a tool that writes a character's line, where a card's
	// own cap applies (TKT-01MAAQ265K).
	character bool
}

var (
	// toolRoute and toolTitle answer with a name and a few words. A think
	// on either spends the whole cap before the answer starts. Their room is
	// fixed: it is sized with the reasoning setting, not chosen.
	toolRoute   = writingTool{answer: 24}
	toolTitle   = writingTool{answer: 24}
	toolSuggest = writingTool{answer: 1200, capKey: config.StageCapSuggest, character: true}
	// toolSuggestUser drafts the player's own line. No card's cap reaches
	// it, and unset it falls back to toolSuggest's default.
	toolSuggestUser = writingTool{answer: 1200, capKey: config.StageCapSuggestUser, inherits: config.StageCapSuggest}
	toolVoice       = writingTool{answer: 1200, capKey: config.StageCapVoice, character: true}
	toolNextScene   = writingTool{answer: 4000, thinks: true, capKey: config.StageCapNextScene}
	toolRealize     = writingTool{answer: 12000, thinks: true, capKey: config.StageCapRealize}
	toolDoctor      = writingTool{answer: 8000, thinks: true, capKey: config.StageCapDoctor}
)

// answerRoom resolves t's answer room and names where it came from. The rungs,
// highest first:
//
//	card    — the card's own cap, for a tool that writes that card's line
//	stage   — the person's default for this tool (config.StageOutputCap), then
//	          the default of the key it inherits
//	builtin — t.answer
//
// card is a library card id, or "" when no character speaks. A card cap
// outside the configured range reads as unset, like a default would.
func answerRoom(t writingTool, card string) (int, string) {
	if t.character && card != "" {
		if cm, ok, _ := build.NewCardModelStore().Get(card); ok && validCap(cm.MaxTokens) {
			return cm.MaxTokens, ctrlproto.CapSourceCard
		}
	}
	for _, key := range []string{t.capKey, t.inherits} {
		if key == "" {
			continue
		}
		if n := config.StageOutputCap(key); n > 0 {
			return n, ctrlproto.CapSourceStage
		}
	}
	return t.answer, ctrlproto.CapSourceBuiltin
}

// validCap reports whether n is a cap a person may set.
func validCap(n int) bool {
	return n >= config.MinStageOutputCap && n <= config.MaxStageOutputCap
}

// withRoom returns t with its answer room resolved for card.
func (t writingTool) withRoom(card string) writingTool {
	t.answer, _ = answerRoom(t, card)
	return t
}

// sideBudget is what one writing-tool request sends for reasoning and for its
// output cap.
type sideBudget struct {
	Reasoning    string
	ReasoningSet bool
	MaxTokens    int
}

// apply writes the budget onto req.
func (b sideBudget) apply(req *provider.Request) {
	req.Reasoning, req.ReasoningSet, req.MaxTokens = b.Reasoning, b.ReasoningSet, b.MaxTokens
}

// sideBudgetFor resolves t's budget on model m. level and set are the
// reasoning the caller's own turns send (core.Agent.Reasoning). A caller with
// no session passes "" and false, which leaves the model's default in charge.
//
// A tool that thinks keeps the caller's reasoning and gets
// provider.ReasoningBudget of the effective level on top of its answer room.
// For a model that thinks to a fixed budget, that is the budget the provider
// sends. For an adaptive model it is room, not a spend. The sum is clamped to
// the model's MaxOutput, because a cap above it is refused or clamped anyway.
func sideBudgetFor(t writingTool, level string, set bool, m provider.Model) sideBudget {
	b := sideBudget{Reasoning: "", ReasoningSet: true, MaxTokens: t.answer}
	if t.thinks {
		b.Reasoning, b.ReasoningSet = level, set
		if eff := provider.EffectiveReasoning(level, set, m); m.Reasoning && eff != "" {
			b.MaxTokens += provider.ReasoningBudget(eff)
		}
	}
	if m.MaxOutput > 0 && b.MaxTokens > m.MaxOutput {
		b.MaxTokens = m.MaxOutput
	}
	return b
}

// sideModel looks up the catalog row a writing-tool request runs on. A model
// the catalog does not know comes back as the zero Model, which reads as a
// model that does not reason. The provider makes the same lookup when it
// builds the request, so the two agree.
func sideModel(cl provider.Client, model string) provider.Model {
	if cl != nil {
		if m, err := modelreg.FindModel(cl.Name(), model); err == nil {
			return m
		}
	}
	if m, err := modelreg.FindModel("", model); err == nil {
		return m
	}
	return provider.Model{}
}

// sessionBudget resolves t for a request on s's session. card is the library
// card whose line the tool writes, or "". A nil s, or a session with no agent,
// has no reasoning of its own to pass on.
func (s *wsSession) sessionBudget(t writingTool, card string, cl provider.Client, model string) sideBudget {
	level, set := "", false
	if s != nil && s.agent != nil {
		level, set = s.agent.Reasoning()
	}
	return sideBudgetFor(t.withRoom(card), level, set, sideModel(cl, model))
}

// capHit reports whether a reply stopped at its output cap.
func capHit(stop provider.StopReason) bool { return stop == provider.StopLength }

// capHitError is the refusal a JSON-answering tool returns when its reply
// stopped at the cap. A cut JSON object does not parse, and a parse error
// would send the author looking at the model's output rather than the cap.
func capHitError(tool string, maxTokens int) error {
	return ctrlproto.Errorf(ctrlproto.CodeInternal, "%s", i18n.T(
		"%s: the reply reached its output limit of %d tokens before it finished. Try again, or pick a model with more output room.",
		tool, maxTokens))
}
