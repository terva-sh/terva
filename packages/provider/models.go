package provider

import "sort"

// Model describes a single LLM we know about.
type Model struct {
	Provider      string // "anthropic" | "openai"
	ID            string // API id
	DisplayName   string
	ContextWindow int // model max — the hard ceiling (maxTok clamp, display)

	// DesiredContextWindow is the working window that drives auto-compaction
	// (the warn/compact thresholds are fractions of it, via
	// EffectiveContextWindow). It lets a user keep a large-window model but
	// compact earlier — e.g. to stay under a long-context pricing surcharge —
	// without pretending the model is smaller. 0 means "use ContextWindow";
	// a value above ContextWindow is clamped down. User-settable per model
	// via models.json `desiredContextWindow`.
	DesiredContextWindow int
	// ContextSurchargeAt is the prompt-token count above which the provider
	// charges a higher rate (OpenAI bills 2x input / 1.5x output past 272K on
	// GPT-5.6). It names the natural cost-safe value for DesiredContextWindow.
	// 0 means no surcharge tier.
	//
	// computeCost does not read it: the rates live in LongContextTiers. A row
	// that declares tiers sets this to the lowest tier's threshold, and
	// TestLongContextTiersAgreeWithSurcharge holds the two together.
	ContextSurchargeAt int

	MaxOutput int
	Reasoning bool // supports reasoning/thinking

	// AdaptiveThinking marks Anthropic models that only support the
	// adaptive thinking mode (Opus 4.7+). These reject explicit
	// thinking budgets (thinking:{type:"enabled",budget_tokens:N} -> 400)
	// and also reject non-default sampling params (temperature/top_p/
	// top_k). The Anthropic client sends thinking:{type:"adaptive"} plus
	// output_config.effort and omits temperature for these models.
	AdaptiveThinking bool

	// Prices are USD per 1M tokens.
	PriceInput      float64
	PriceOutput     float64
	PriceCacheRead  float64
	PriceCacheWrite float64

	// PriceOutputImage is the output rate for IMAGE tokens, for the
	// image-generating models that bill their output at two different
	// rates depending on what they emitted.
	//
	// Gemini's nano-banana family is the case: gemini-3.1-flash-image
	// bills text and thinking at $3/1M but images at $60/1M, on the same
	// model, in the same response. One rate cannot describe that. Pricing
	// every output token at the text rate understates an image turn 20x;
	// pricing them all at the image rate overstates a text turn by the
	// same factor, and these models hold ordinary conversations between
	// pictures.
	//
	// 0 means "this model has one output rate", which is every other model
	// in the catalog, and ApplyCost then prices output exactly as it
	// always did. So a model that never sets this is untouched by it.
	PriceOutputImage float64

	// LongContextTiers are the price sheets a provider bills once a request's
	// prompt grows past a threshold, sorted by Above. The Price fields above
	// are the sheet below the first threshold. nil means one sheet at every
	// prompt length.
	//
	// 🔑 A list, because models.dev publishes several steps for some models
	// (the Qwen rows step up past 32K, 128K and 256K). Treat it as immutable
	// after construction, the same as Caps: Model copies share it.
	LongContextTiers []PriceTier

	// Speculative marks models whose ids are known from the upstream
	// vendor's CLI but not yet live on their public API. They'll 404
	// today but start working the moment the provider flips the switch.
	Speculative bool

	// BaseURL overrides the provider's default API endpoint for this
	// model. Optional; when empty the provider's default (or the
	// --base-url flag) is used. Useful for local models served by
	// ollama, vLLM, LM Studio, etc.
	BaseURL string

	// Source is where this model entry came from: "catalog" (baked in),
	// "live" (discovered via /v1/models), or "cache" (loaded from the
	// on-disk cache). Informational.
	Source string

	// Synthetic marks a model that exists ONLY because the operator wrote it
	// into models.json. No catalog row, no discovery, nothing underneath it.
	//
	// Source alone cannot answer this. Every entry the loader builds carries
	// Source="user" already, and applyUserOverrides stamps it again on a row it
	// merges onto, so a catalog model whose context window someone nudged and a
	// model someone invented both read "user" by the time a picker sees them.
	// The two need different words ("overridden" against "custom") and, more
	// sharply, different destructive actions: removing the models.json entry
	// restores defaults for the first and deletes the second outright.
	//
	// It is not sticky. The flag says "nothing underneath it AS MERGED", so a
	// model that terva later ships a catalog row for, or that /v1/models
	// discovers, comes back from the next merge as a plain override. That is
	// the wanted behavior: the catalog caught up, and the entry is now a tweak
	// on top of a real row rather than the only thing holding it up.
	Synthetic bool

	// Caps holds explicit capability assertions; an absent key means
	// unknown and resolves through capDefaults via Has. Treat as
	// immutable after construction — Model is copied by value
	// everywhere, so the map is shared between copies; the only writer
	// is the layer merge, which builds fresh maps (mergeCaps). All
	// reads go through Has, never the map directly. See
	// docs/plans/archive/model-capabilities.md.
	Caps map[Capability]bool

	// Temperature is this model's default sampling temperature (0–2), set
	// via models.json. nil leaves it to the global config / provider
	// default. AdaptiveThinking models ignore it (they reject sampling
	// params). Launch resolve order: --temperature flag > per-model > global
	// config. One of the registry-driven scalar params (see ScalarParams).
	Temperature *float32

	// DefaultReasoning is the reasoning level this model uses when the user has
	// set NO global level (--reasoning / config unset). A raw level string
	// (off/minimum/low/medium/high/maximum/max); "" means no default (off), the
	// prior behavior. Ships in the catalog and is overridable per-model via
	// models.json `defaultReasoning`. NORMALIZED at the point of use, so a
	// literal "off" here forces thinking off for the model unless the user sets a
	// global level. Some endpoints (Kimi K3) silently downgrade to an older model
	// when no thinking is sent, so their catalog rows set this to "high".
	DefaultReasoning string

	// DefaultReasoningSet marks a DefaultReasoning the OPERATOR chose in
	// models.json, as opposed to one the catalog shipped. Set by
	// applyUserOverrides; never by the catalog. Same distinction, and for the
	// same reason, as DisplayNameSet below.
	//
	// 🪤 The two are not interchangeable and collapsing them breaks one of the
	// callers. A catalog DefaultReasoning is terva's FALLBACK — the k3 rows
	// carry "high" only so the endpoint stops silently downgrading to K2, and
	// the comment on those rows says in as many words that it applies "unless
	// the user sets a global level". So the catalog value must stay BELOW the
	// global setting. An operator's models.json value is the opposite: it is a
	// deliberate per-model choice, and a global default that overrode it would
	// make the field unreachable for anyone who has ever touched /settings.
	// Hence one field, two precedence slots, told apart by this flag.
	DefaultReasoningSet bool

	// ReasoningEfforts is the set of reasoning_effort values this model
	// actually accepts on the chat-completions wire ("none", "minimal",
	// "low", "medium", "high", "xhigh", "max"). Set per-model in models.json
	// as `reasoningEfforts`.
	//
	// EMPTY MEANS UNLIMITED, and that is the whole contract: a model nobody
	// has described must never lose a rung. Only a model that declares its
	// efforts is held to them, so this can never make an undeclared model
	// worse than it is today.
	//
	// It exists because the enum is model-dependent, not wire-dependent.
	// OpenAI's own guide says "some models support only a subset of these
	// values": gpt-5.5 takes none/low/medium/high/xhigh and rejects minimal
	// and max, while a local qwen server takes low/medium/xhigh and rejects
	// high outright. One hardcoded ladder cannot be right for both, and being
	// wrong costs an HTTP 400 on every turn.
	//
	// Declaring "none" is also the ONLY way terva can honour "off" on a
	// server whose default is to think: off omits the field, and a server
	// that defaults to thinking then thinks at full effort. See
	// clampEffortToDeclared.
	ReasoningEfforts []string

	// DisplayNameSet marks a DisplayName the operator chose in models.json
	// (`name`), as opposed to one the catalog or live discovery supplied.
	// The distinction is what lets a surface that shows the raw id — the
	// status bar, the picker's id column — swap in the operator's name
	// WITHOUT also swapping in catalog names, which run longer than the ids
	// they'd replace ("Claude Sonnet 4.5 (latest)" vs claude-sonnet-4-5).
	// Set by applyUserOverrides; never by the catalog or live layers.
	DisplayNameSet bool
}

// PriceTier is one long-context price sheet: the USD-per-1M rates that apply
// to a whole response once its prompt passes Above tokens.
//
// A zero rate means "no separate rate for this class", and the response pays
// the rate of the step below for it, down to the base sheet. models.dev
// leaves cache_write off most tiers whose base sheet has one, and billing
// those tokens as free above the line would understate more than the
// inherited rate does.
type PriceTier struct {
	Above      int // prompt tokens; the tier applies when Usage.PromptTokens() > Above
	Input      float64
	Output     float64
	CacheRead  float64
	CacheWrite float64
}

// pricedFor returns m with its Price fields swapped for the sheet a response
// of this usage is billed at.
//
// The prompt counts input, cache reads and cache writes, and the whole
// response moves to the higher sheet; neither vendor splits it at the line.
// Anthropic states both rules for Haiku 5.5. OpenAI's page says ">272K input
// tokens", and its usage object reports cached_tokens as a subset of
// input_tokens, so its own "input tokens" are the whole prompt too.
func (m Model) pricedFor(u Usage) Model {
	prompt := u.PromptTokens()
	var passed []PriceTier
	for _, t := range m.LongContextTiers {
		if prompt > t.Above {
			passed = append(passed, t)
		}
	}
	// Each step passed is laid over the one below it, lowest first, so an
	// unset rate inherits from the nearest step that sets it. The sort makes
	// that hold whatever order a models.json lists the steps in.
	// TestLongContextTiersAgreeWithSurcharge walks the steps the same way.
	sort.Slice(passed, func(i, j int) bool { return passed[i].Above < passed[j].Above })
	for _, t := range passed {
		m.PriceInput = rateOr(t.Input, m.PriceInput)
		m.PriceOutput = rateOr(t.Output, m.PriceOutput)
		m.PriceCacheRead = rateOr(t.CacheRead, m.PriceCacheRead)
		m.PriceCacheWrite = rateOr(t.CacheWrite, m.PriceCacheWrite)
	}
	return m
}

func rateOr(tier, base float64) float64 {
	if tier > 0 {
		return tier
	}
	return base
}

// Label is the model's name for a surface that would otherwise print the
// raw id: the operator's models.json `name` when they set one, the id
// otherwise. Catalog display names deliberately do NOT win here — see
// DisplayNameSet. Surfaces that show name and id side by side (the picker's
// second column, `terva models`) want DisplayName directly instead.
func (m Model) Label() string {
	if m.DisplayNameSet && m.DisplayName != "" {
		return m.DisplayName
	}
	return m.ID
}

// EffectiveContextWindow is the window used for auto-compaction: the
// desired working window when set and sane, otherwise the model max.
// A desired window above the model max is clamped down (you cannot make
// the model hold more than it can); a desired window on a model whose max
// is unknown (0) is honored as-is. The hard ceiling — maxTok clamp and
// capability display — always uses ContextWindow; this only moves the
// warn/compact thresholds.
func (m Model) EffectiveContextWindow() int {
	if m.DesiredContextWindow > 0 {
		if m.ContextWindow > 0 && m.DesiredContextWindow > m.ContextWindow {
			return m.ContextWindow
		}
		return m.DesiredContextWindow
	}
	return m.ContextWindow
}

// Capability names one per-model feature flag. Typed string, not
// iota: the same names appear in models.json `capabilities` keys and
// in the on-disk model cache.
type Capability string

const (
	// CapImageInput marks vision models: ImageBlocks in user/tool
	// content serialize and the tool-image mirror runs. Models that
	// can't take images get image blocks dropped at serialization
	// instead of 400-bricking the session.
	CapImageInput Capability = "image-input"
	// CapImageOutput marks image-generation models. Reserved: no
	// consumer yet; tags without consumers are allowed (they're data).
	CapImageOutput Capability = "image-output"
	// CapReasoning is the query-surface alias for the legacy
	// Model.Reasoning field — Has falls back to it, so filters and
	// display treat reasoning like any other capability without
	// migrating the field's existing consumers.
	CapReasoning Capability = "reasoning"
)

// capDefaults resolves a capability nobody asserted. Every key added
// to the constants above MUST pick its default here, choosing the
// safe/common case: image-input defaults true because most modern API
// models are vision and silently dropping images for every unknown
// model would be the worse regression.
var capDefaults = map[Capability]bool{
	CapImageInput:  true,
	CapImageOutput: false,
}

// knownCapabilities lists every capability terva understands, for
// models.json validation warnings.
func knownCapabilities() []Capability {
	return []Capability{CapImageInput, CapImageOutput, CapReasoning}
}

// Has reports whether the model has the capability: an explicit
// assertion when present, the legacy Reasoning field for
// CapReasoning, the per-capability default otherwise. This is the
// only sanctioned read path for Caps.
func (m Model) Has(c Capability) bool {
	if v, ok := m.Caps[c]; ok {
		return v
	}
	if c == CapReasoning {
		return m.Reasoning
	}
	return capDefaults[c]
}

// mergeCaps overlays over's keys onto base, returning a fresh map
// when there is anything to overlay. Neither input is mutated: base
// frequently aliases a catalog literal or another layer's entry.
func mergeCaps(base, over map[Capability]bool) map[Capability]bool {
	if len(over) == 0 {
		return base
	}
	out := make(map[Capability]bool, len(base)+len(over))
	for k, v := range base {
		out[k] = v
	}
	for k, v := range over {
		out[k] = v
	}
	return out
}

// catalog is the hardcoded, read-only list of supported models.
// Prices are USD per 1M tokens. The list is curated to what terva's
// clients can use on each provider endpoint. Public Responses models
// live in extra_models.go, separately from Chat Completions models.
var catalog = []Model{
	{
		Provider: "anthropic", ID: "claude-sonnet-5-5", DisplayName: "Claude Sonnet 5.5",
		ContextWindow: 1000000, MaxOutput: 128000, Reasoning: true, AdaptiveThinking: true,
		PriceInput: 2, PriceOutput: 10, PriceCacheRead: 0.1, PriceCacheWrite: 2.5,
	},
	// ---- Anthropic / Claude 4.x ----
	{
		Provider: "anthropic", ID: "claude-sonnet-4-5", DisplayName: "Claude Sonnet 4.5 (latest)",
		ContextWindow: 200000, MaxOutput: 64000, Reasoning: true,
		PriceInput: 3, PriceOutput: 15, PriceCacheRead: 0.3, PriceCacheWrite: 3.75,
	},
	{
		Provider: "anthropic", ID: "claude-haiku-4-5", DisplayName: "Claude Haiku 4.5 (latest)",
		ContextWindow: 200000, MaxOutput: 64000, Reasoning: true,
		PriceInput: 1, PriceOutput: 5, PriceCacheRead: 0.1, PriceCacheWrite: 1.25,
	},

	// ---- Anthropic / Claude 5.x ----
	// Anthropic's model overview and pricing page, checked on 2026-11-17.
	{
		Provider: "anthropic", ID: "claude-fable-5-2", DisplayName: "Claude Fable 5.2",
		ContextWindow: 1000000, MaxOutput: 128000, Reasoning: true, AdaptiveThinking: true,
		PriceInput: 8, PriceOutput: 40, PriceCacheRead: 0.2, PriceCacheWrite: 10,
	},
	// Live on the public API since 2026-09-01, so this row is NOT
	// speculative: swarm tier resolution skips speculative rows, and a
	// released model must stay reachable there.
	//
	// Thinking is adaptive and always on. The model rejects an explicit
	// thinking budget and non-default sampling params, so AdaptiveThinking
	// must stay set or buildRequest sends a shape the API 400s on.
	//
	// PriceCacheRead is the family exception: 0.025x base input rather than
	// the 0.1x every other Claude model charges. Do not "correct" it to 1.
	{
		Provider: "anthropic", ID: "claude-fable-5-1", DisplayName: "Claude Fable 5.1",
		ContextWindow: 1000000, MaxOutput: 128000, Reasoning: true, AdaptiveThinking: true,
		PriceInput: 10, PriceOutput: 50, PriceCacheRead: 0.25, PriceCacheWrite: 12.5,
	},
	// Opus 5.6 and Sonnet 5.6 (2026-12-21) keep the 5.5 prices exactly,
	// cache pair included: reads at 0.05x base and 5-minute writes at 1.25x.
	// Both are adaptive-only. Thinking cannot be turned off, and a budget, a
	// sampling param or a forced tool_choice is a 400.
	//
	// 🔑 The change that matters to terva is the prefix check. A replayed
	// thinking block whose system, tools or earlier messages changed is a hard
	// 400 on these two, where 5.5 only might 400. strictPrefixCheck in
	// anthropic.go opts them into drop_block. TKT-01MADDSSDE62XDZZJC5X0GQC0V
	// is the real fix.
	//
	// Opus 5.6 is the anthropic default (provider_registry.go). It is a
	// Covered Model: a zero-data-retention org without 30-day retention gets a
	// 400 on it, where Opus 5.5 still answers.
	{
		Provider: "anthropic", ID: "claude-opus-5-6", DisplayName: "Claude Opus 5.6",
		ContextWindow: 1000000, MaxOutput: 128000, Reasoning: true, AdaptiveThinking: true,
		PriceInput: 4, PriceOutput: 20, PriceCacheRead: 0.2, PriceCacheWrite: 5,
	},
	{
		Provider: "anthropic", ID: "claude-sonnet-5-6", DisplayName: "Claude Sonnet 5.6",
		ContextWindow: 1000000, MaxOutput: 128000, Reasoning: true, AdaptiveThinking: true,
		PriceInput: 2, PriceOutput: 10, PriceCacheRead: 0.1, PriceCacheWrite: 2.5,
	},
	// Opus 5.5 succeeds Opus 5 in the same tier and undercuts it: $4/$20
	// against Opus 5's $5/$25. Everything else about the shape is the same —
	// 1M context, 128K output, the same tokenizer.
	//
	// Not Speculative, for the reason above, and it is the anthropic
	// provider's defaultModel (provider_registry.go), so the row has to
	// resolve offline.
	//
	// AdaptiveThinking is not optional here. Opus 5.5 went further than the
	// rest of the family: thinking cannot be turned off at all, and BOTH
	// thinking:{type:"disabled"} and an explicit budget are a 400 at every
	// effort level. Effort is the only depth control left.
	//
	// PriceCacheRead is the second Claude row to break the 0.1x rule, and it
	// breaks it differently from Fable 5.1's 0.025x: Anthropic publishes
	// $0.20 against the $4 base, which is 0.05x. The pricing guard carries
	// the exception, so a "correction" to 0.4 fails the suite rather than
	// silently doubling every cached-token cost.
	//
	// Both cache rates are Anthropic's PUBLISHED figures, confirmed against
	// the rate card after this row first landed carrying a derived write.
	// The 5-minute write is $5, which is also 1.25x base — the derivation
	// and the published number agree, and it is recorded here so nobody
	// re-derives it and wonders which one to trust. The 1-hour write is $8
	// (2x base) and is deliberately unmodelled: PriceCacheWrite holds the
	// 5-minute rate, the only one terva can incur, because buildRequest
	// never sends ttl:"1h".
	{
		Provider: "anthropic", ID: "claude-opus-5-5", DisplayName: "Claude Opus 5.5",
		ContextWindow: 1000000, MaxOutput: 128000, Reasoning: true, AdaptiveThinking: true,
		PriceInput: 4, PriceOutput: 20, PriceCacheRead: 0.2, PriceCacheWrite: 5,
	},
	// Haiku 5.5 (2026-10-07) is the first anthropic row priced by prompt
	// length. Up to 100,000 prompt tokens it is $0.10/$0.50; over that, EVERY
	// rate is 5x — input, output, both cache writes and the cache read — and
	// the prompt length counts cache reads and writes too. The Price fields
	// are the low tier, with the standard 0.1x / 1.25x cache pair, and
	// LongContextTiers carries the high one.
	//
	// The row keeps the honest 1M ContextWindow but ships a 100K working
	// window, the same shape the GPT-5.6/6 rows use for OpenAI's 272K line.
	// Auto-compaction then holds a session under the surcharge by default,
	// and a user who raises desiredContextWindow is billed the high tier.
	//
	// AdaptiveThinking is required. Thinking is adaptive and on by default, an
	// explicit budget is a 400, and temperature/top_p/top_k must be omitted.
	{
		Provider: "anthropic", ID: "claude-haiku-5-5", DisplayName: "Claude Haiku 5.5",
		ContextWindow: 1000000, DesiredContextWindow: 100000, ContextSurchargeAt: 100000,
		MaxOutput: 128000, Reasoning: true, AdaptiveThinking: true,
		PriceInput: 0.1, PriceOutput: 0.5, PriceCacheRead: 0.01, PriceCacheWrite: 0.125,
		LongContextTiers: []PriceTier{{Above: 100000, Input: 0.5, Output: 2.5, CacheRead: 0.05, CacheWrite: 0.625}},
	},

	// ---- DeepSeek ----
	// DeepSeek's pricing and vision guides, checked on 2026-11-17.
	// The static sheet uses peak prices; off-peak requests cost half.
	// Legacy Flash IDs still resolve to V4.1 Flash with vision support.
	{
		Provider: "deepseek", ID: "deepseek-v4-pro", DisplayName: "DeepSeek V4 Pro",
		ContextWindow: 1000000, MaxOutput: 384000, Reasoning: true,
		ReasoningEfforts: []string{"none", "low", "high", "max"},
		PriceInput:       1.32, PriceOutput: 3.96, PriceCacheRead: 0.044,
		BaseURL: "https://api.deepseek.com",
		Caps:    map[Capability]bool{CapImageInput: false},
	},
	{
		Provider: "deepseek", ID: "deepseek-flash", DisplayName: "DeepSeek V4.1 Flash",
		ContextWindow: 1000000, MaxOutput: 384000, Reasoning: true,
		ReasoningEfforts: []string{"none", "low", "high", "max"},
		PriceInput:       0.3, PriceOutput: 1.2, PriceCacheRead: 0.006,
		BaseURL: "https://api.deepseek.com",
		Caps:    map[Capability]bool{CapImageInput: true},
	},
	{
		Provider: "deepseek", ID: "deepseek-v4-flash", DisplayName: "DeepSeek V4.1 Flash (legacy ID)",
		ContextWindow: 1000000, MaxOutput: 384000, Reasoning: true,
		ReasoningEfforts: []string{"none", "low", "high", "max"},
		PriceInput:       0.3, PriceOutput: 1.2, PriceCacheRead: 0.006,
		BaseURL: "https://api.deepseek.com",
		Caps:    map[Capability]bool{CapImageInput: true},
	},
	{
		Provider: "deepseek", ID: "deepseek-v4-flash-vision-exp", DisplayName: "DeepSeek V4.1 Flash (legacy vision ID)",
		ContextWindow: 1000000, MaxOutput: 384000, Reasoning: true,
		ReasoningEfforts: []string{"none", "low", "high", "max"},
		PriceInput:       0.3, PriceOutput: 1.2, PriceCacheRead: 0.006,
		BaseURL: "https://api.deepseek.com",
		Caps:    map[Capability]bool{CapImageInput: true},
	},

	// ---- Kimi / Kimi Code ----
	// Anthropic-messages on https://api.kimi.com/coding (no /v1 suffix;
	// the Anthropic client appends /v1/messages itself). The subscription
	// (device-code OAuth) and KIMI_API_KEY both resolve to this one `kimi`
	// provider, so these rows serve both. The k3 rows' DefaultReasoning:
	// "high" keeps them sending `thinking`: the endpoint silently
	// downgrades to Kimi 2.6 when a request arrives with no thinking, so a
	// model default (not a hardcoded branch) keeps K3 answering as K3
	// unless the user sets a global level. k3-256k is the same model
	// behind a 256k window instead of 1M.
	//
	// PRICES ARE THE MOONSHOT PLATFORM'S LIST RATES, not what a Kimi Code
	// subscriber is billed — which is nothing per token. That is deliberate
	// and it is what every other subscription provider here does: the
	// openai-codex rows carry OpenAI's list prices, and the status bar
	// renders the result as "$0.529 ~$0.71/hr (sub)" — an estimate of what
	// the session WOULD have cost, with "(sub)" saying no real money moved.
	//
	// These rows carried explicit zeros until 2026-07-30, on the premise that
	// a subscription has no price. The result was "$0.000 (sub)" on every
	// Kimi session — the badge with nothing to badge, and the one provider
	// where the readout said nothing. Prices mirror the first-party
	// moonshotai rows for the same models (catalog_builtin.go), which is the
	// only published rate either model has.
	//
	// PriceCacheWrite is deliberately unset, as on every moonshotai row:
	// Moonshot publishes a cache-hit rate and no separate cache-WRITE rate,
	// and no observed kimi response has ever reported cache_creation tokens.
	// If one ever does, this is the field that needs a source — leaving it
	// zero would price cache writes as free and overstate what caching saved.
	{
		Provider: "kimi", ID: "k3", DisplayName: "Kimi K3",
		ContextWindow: 1000000, MaxOutput: 32768, Reasoning: true,
		DefaultReasoning: "high",
		PriceInput:       3, PriceOutput: 15, PriceCacheRead: 0.3,
		BaseURL: "https://api.kimi.com/coding",
	},
	{
		Provider: "kimi", ID: "k3-256k", DisplayName: "Kimi K3 256k",
		ContextWindow: 262144, MaxOutput: 32768, Reasoning: true,
		DefaultReasoning: "high",
		PriceInput:       3, PriceOutput: 15, PriceCacheRead: 0.3,
		BaseURL: "https://api.kimi.com/coding",
	},
	{
		// The K2-generation rows. kimi-for-coding is the plan's legacy id and
		// has no published rate of its own; it is priced as K2 Thinking, its
		// generation-mate on the same endpoint and window. A proxy, and said
		// so — the same treatment moonshotai/k3-256k already gets.
		Provider: "kimi", ID: "kimi-for-coding", DisplayName: "Kimi For Coding",
		ContextWindow: 262144, MaxOutput: 32768, Reasoning: true,
		PriceInput: 0.6, PriceOutput: 2.5, PriceCacheRead: 0.15,
		BaseURL: "https://api.kimi.com/coding",
	},
	{
		// Curated here rather than in the two places it used to sit. It was
		// listed in BOTH catalog_builtin.go and extra_models.go, each with a
		// comment asserting it was not in the other; which of the two won was
		// down to the alphabetical order of their init functions. Its four
		// siblings live here, so it does too.
		Provider: "kimi", ID: "kimi-k2-thinking", DisplayName: "Kimi K2 Thinking",
		ContextWindow: 262144, MaxOutput: 32768, Reasoning: true,
		PriceInput: 0.6, PriceOutput: 2.5, PriceCacheRead: 0.15,
		BaseURL: "https://api.kimi.com/coding",
	},

	// ---- OpenAI / GPT-5 family ----
	{
		Provider: "openai", ID: "gpt-5", DisplayName: "GPT-5",
		ContextWindow: 400000, MaxOutput: 128000, Reasoning: true,
		PriceInput: 1.25, PriceOutput: 10, PriceCacheRead: 0.125,
	},
	{
		Provider: "openai", ID: "gpt-5-mini", DisplayName: "GPT-5 Mini",
		ContextWindow: 400000, MaxOutput: 128000, Reasoning: true,
		PriceInput: 0.25, PriceOutput: 2, PriceCacheRead: 0.025,
	},
	{
		Provider: "openai", ID: "gpt-5-nano", DisplayName: "GPT-5 Nano",
		ContextWindow: 400000, MaxOutput: 128000, Reasoning: true,
		PriceInput: 0.05, PriceOutput: 0.4, PriceCacheRead: 0.005,
	},

	// ---- OpenAI / GPT-4.1 family ----
	{
		Provider: "openai", ID: "gpt-4.1", DisplayName: "GPT-4.1",
		ContextWindow: 1047576, MaxOutput: 32768, Reasoning: false,
		PriceInput: 2, PriceOutput: 8, PriceCacheRead: 0.5,
	},
	{
		Provider: "openai", ID: "gpt-4.1-mini", DisplayName: "GPT-4.1 mini",
		ContextWindow: 1047576, MaxOutput: 32768, Reasoning: false,
		PriceInput: 0.4, PriceOutput: 1.6, PriceCacheRead: 0.1,
	},

	// ---- OpenAI / GPT-4o family ----
	{
		Provider: "openai", ID: "gpt-4o", DisplayName: "GPT-4o",
		ContextWindow: 128000, MaxOutput: 16384, Reasoning: false,
		PriceInput: 2.5, PriceOutput: 10, PriceCacheRead: 1.25,
	},
	{
		Provider: "openai", ID: "gpt-4o-mini", DisplayName: "GPT-4o mini",
		ContextWindow: 128000, MaxOutput: 16384, Reasoning: false,
		PriceInput: 0.15, PriceOutput: 0.6, PriceCacheRead: 0.08,
	},

	// ---- OpenAI / reasoning models ----
	{
		Provider: "openai", ID: "o3", DisplayName: "o3",
		ContextWindow: 200000, MaxOutput: 100000, Reasoning: true,
		PriceInput: 2, PriceOutput: 8, PriceCacheRead: 0.5,
	},

	// ---- Google / Gemini ----
	//
	// Deliberately empty. This block held the 2.5 and 2.0 families, and every
	// one of them is now RETIRED on the Generative Language API — probed
	// 2026-08-14 with a live key, all five answered 404: the 2.5 rows with "no
	// longer available to new users", the 2.0 rows with "no longer available".
	// A curated row outranks the built-in catalog on an (provider, id) match,
	// so these five did not merely sit unused: they were the FIRST thing a
	// model lookup found, and gemini-2.5-pro was the provider default, which
	// is why a fresh `terva --provider google` 404'd before it sent a token.
	//
	// The live google rows live in catalog_builtin.go. Nothing needs a seed row
	// here; this comment exists so the next person does not "restore" them.

	// ---- OpenRouter ----
	// Seed entry only: the default model returned by defaultModelForProvider
	// so it resolves offline. The full OpenRouter catalog is discovered live
	// (DiscoverOpenRouter) and overlays this on refresh.
	{
		Provider: "openrouter", ID: "anthropic/claude-sonnet-5.5", DisplayName: "Claude Sonnet 5.5 (OpenRouter)",
		ContextWindow: 1000000, MaxOutput: 128000, Reasoning: true, AdaptiveThinking: true,
		PriceInput: 2, PriceOutput: 10, PriceCacheRead: 0.1, PriceCacheWrite: 2.5,
		BaseURL: openrouterDefaultBaseURL,
	},

	// ---- Anthropic / earlier current models ----
	{
		Provider: "anthropic", ID: "claude-opus-4-5", DisplayName: "Claude Opus 4.5 (latest)",
		ContextWindow: 200000, MaxOutput: 64000, Reasoning: true,
		PriceInput: 5, PriceOutput: 25, PriceCacheRead: 0.5, PriceCacheWrite: 6.25,
	},
	{
		Provider: "anthropic", ID: "claude-opus-4-6", DisplayName: "Claude Opus 4.6",
		ContextWindow: 1000000, MaxOutput: 128000, Reasoning: true,
		PriceInput: 5, PriceOutput: 25, PriceCacheRead: 0.5, PriceCacheWrite: 6.25,
	},
	{
		Provider: "anthropic", ID: "claude-opus-4-7", DisplayName: "Claude Opus 4.7",
		ContextWindow: 1000000, MaxOutput: 128000, Reasoning: true, AdaptiveThinking: true,
		PriceInput: 5, PriceOutput: 25, PriceCacheRead: 0.5, PriceCacheWrite: 6.25,
	},
	{
		Provider: "anthropic", ID: "claude-opus-4-8", DisplayName: "Claude Opus 4.8",
		ContextWindow: 1000000, MaxOutput: 128000, Reasoning: true, AdaptiveThinking: true,
		PriceInput: 5, PriceOutput: 25, PriceCacheRead: 0.5, PriceCacheWrite: 6.25,
	},
	{
		Provider: "anthropic", ID: "claude-opus-5", DisplayName: "Claude Opus 5",
		ContextWindow: 1000000, MaxOutput: 128000, Reasoning: true, AdaptiveThinking: true,
		PriceInput: 5, PriceOutput: 25, PriceCacheRead: 0.5, PriceCacheWrite: 6.25,
	},
	{
		Provider: "anthropic", ID: "claude-sonnet-4-6", DisplayName: "Claude Sonnet 4.6",
		ContextWindow: 1000000, MaxOutput: 64000, Reasoning: true,
		PriceInput: 3, PriceOutput: 15, PriceCacheRead: 0.3, PriceCacheWrite: 3.75,
	},
	{
		Provider: "anthropic", ID: "claude-sonnet-5", DisplayName: "Claude Sonnet 5",
		ContextWindow: 1000000, MaxOutput: 128000, Reasoning: true, AdaptiveThinking: true,
		PriceInput: 2, PriceOutput: 10, PriceCacheRead: 0.2, PriceCacheWrite: 2.5,
	},
	{
		Provider: "anthropic", ID: "claude-fable-5", DisplayName: "Claude Fable 5",
		ContextWindow: 1000000, MaxOutput: 128000, Reasoning: true, AdaptiveThinking: true,
		// Cache rates are Fable's, not Opus's: 0.1x base input for a read and
		// 1.25x for a 5-minute write. This row carried the Opus 5 pair
		// (0.5 / 6.25) and halved every cached-token cost it reported.
		PriceInput: 10, PriceOutput: 50, PriceCacheRead: 1, PriceCacheWrite: 12.5,
	},

	// ---- OpenAI / additional Chat Completions models ----
	// Public OpenAI API route. The ChatGPT/Codex subscription route is
	// represented separately below as provider "openai-codex".
	{
		Provider: "openai", ID: "gpt-5.1", DisplayName: "GPT-5.1",
		ContextWindow: 400000, MaxOutput: 128000, Reasoning: true,
		PriceInput: 1.25, PriceOutput: 10, PriceCacheRead: 0.13,
		Speculative: true,
	},
	{
		Provider: "openai", ID: "gpt-5.2", DisplayName: "GPT-5.2",
		ContextWindow: 400000, MaxOutput: 128000, Reasoning: true,
		PriceInput: 1.75, PriceOutput: 14, PriceCacheRead: 0.175,
	},
	{
		Provider: "openai", ID: "gpt-5.4", DisplayName: "GPT-5.4",
		ContextWindow: 272000, ContextSurchargeAt: 272000, MaxOutput: 128000, Reasoning: true,
		PriceInput: 2.5, PriceOutput: 15, PriceCacheRead: 0.25,
		LongContextTiers: []PriceTier{{Above: 272000, Input: 5, Output: 22.5, CacheRead: 0.5}},
		Speculative:      true,
	},
	{
		Provider: "openai", ID: "gpt-5.4-mini", DisplayName: "GPT-5.4 mini",
		ContextWindow: 400000, MaxOutput: 128000, Reasoning: true,
		PriceInput: 0.75, PriceOutput: 4.5, PriceCacheRead: 0.075,
		Speculative: true,
	},
	{
		Provider: "openai", ID: "gpt-5.5", DisplayName: "GPT-5.5",
		ContextWindow: 272000, ContextSurchargeAt: 272000, MaxOutput: 128000, Reasoning: true,
		PriceInput: 5, PriceOutput: 30, PriceCacheRead: 0.5,
		LongContextTiers: []PriceTier{{Above: 272000, Input: 10, Output: 45, CacheRead: 1}},
		Speculative:      true,
	},

	// ---- OpenAI Codex / ChatGPT subscription backend ----
	// Same model ids as the OpenAI family, but routed through the
	// ChatGPT Codex OAuth backend rather than api.openai.com.
	{
		// Text-only research preview, ChatGPT Pro entitlement; 128k
		// window (not the 272k of its mainline siblings). No CapImageOutput:
		// text-only, so the Responses image_generation tool doesn't apply
		// (every other codex model here was live-verified to support it).
		Provider: "openai-codex", ID: "gpt-5.3-codex-spark", DisplayName: "GPT-5.3 Codex Spark",
		ContextWindow: 128000, MaxOutput: 32000, Reasoning: true,
		PriceInput: 1.75, PriceOutput: 14, PriceCacheRead: 0.175,
	},
	{
		Provider: "openai-codex", ID: "gpt-5.4", DisplayName: "GPT-5.4",
		ContextWindow: 272000, ContextSurchargeAt: 272000, MaxOutput: 128000, Reasoning: true,
		PriceInput: 2.5, PriceOutput: 15, PriceCacheRead: 0.25,
		LongContextTiers: []PriceTier{{Above: 272000, Input: 5, Output: 22.5, CacheRead: 0.5}},
		Caps:             map[Capability]bool{CapImageOutput: true},
	},
	{
		Provider: "openai-codex", ID: "gpt-5.4-mini", DisplayName: "GPT-5.4 mini",
		ContextWindow: 272000, MaxOutput: 128000, Reasoning: true,
		PriceInput: 0.75, PriceOutput: 4.5, PriceCacheRead: 0.075,
		Caps: map[Capability]bool{CapImageOutput: true},
	},
	{
		Provider: "openai-codex", ID: "gpt-5.5", DisplayName: "GPT-5.5",
		ContextWindow: 272000, ContextSurchargeAt: 272000, MaxOutput: 128000, Reasoning: true,
		PriceInput: 5, PriceOutput: 30, PriceCacheRead: 0.5,
		LongContextTiers: []PriceTier{{Above: 272000, Input: 10, Output: 45, CacheRead: 1}},
		// Native image output via the Responses image_generation tool —
		// live-verified against the Codex subscription backend (2026-07-17).
		Caps: map[Capability]bool{CapImageOutput: true},
	},

	// GPT-5.6 tiers (Sol/Terra/Luna), GA 2026-07-09 on both the API and
	// the Codex subscription backend. `gpt-5.6` upstream aliases Sol.
	//
	// Prices from developers.openai.com/api/docs/pricing on 2026-10-10.
	// OpenAI calls Sol's $4/$20 promotional, "available at least through
	// November 21, 2026"; check the page after that date.
	{
		Provider: "openai-codex", ID: "gpt-5.6-sol", DisplayName: "GPT-5.6 Sol",
		ContextWindow: 1050000, DesiredContextWindow: 272000, ContextSurchargeAt: 272000,
		MaxOutput: 128000, Reasoning: true,
		PriceInput: 4, PriceOutput: 20, PriceCacheRead: 0.4, PriceCacheWrite: 5,
		LongContextTiers: []PriceTier{{Above: 272000, Input: 8, Output: 30, CacheRead: 0.8, CacheWrite: 10}},
		Caps:             map[Capability]bool{CapImageOutput: true},
	},
	{
		Provider: "openai-codex", ID: "gpt-5.6-terra", DisplayName: "GPT-5.6 Terra",
		ContextWindow: 1050000, DesiredContextWindow: 272000, ContextSurchargeAt: 272000,
		MaxOutput: 128000, Reasoning: true,
		PriceInput: 2, PriceOutput: 12, PriceCacheRead: 0.2, PriceCacheWrite: 2.5,
		LongContextTiers: []PriceTier{{Above: 272000, Input: 4, Output: 18, CacheRead: 0.4, CacheWrite: 5}},
		Caps:             map[Capability]bool{CapImageOutput: true},
	},
	{
		Provider: "openai-codex", ID: "gpt-5.6-luna", DisplayName: "GPT-5.6 Luna",
		ContextWindow: 1050000, DesiredContextWindow: 272000, ContextSurchargeAt: 272000,
		MaxOutput: 128000, Reasoning: true,
		PriceInput: 0.2, PriceOutput: 1.2, PriceCacheRead: 0.02, PriceCacheWrite: 0.25,
		LongContextTiers: []PriceTier{{Above: 272000, Input: 0.4, Output: 1.8, CacheRead: 0.04, CacheWrite: 0.5}},
		Caps:             map[Capability]bool{CapImageOutput: true},
	},
	// Specifications and standard 30-minute cache prices from OpenAI's model
	// pages, checked on 2026-11-17. Tool calls require the Responses API.
	{
		Provider: "openai-codex", ID: "gpt-6.2-astra", DisplayName: "GPT-6.2 Astra",
		ContextWindow: 1050000, DesiredContextWindow: 272000, ContextSurchargeAt: 272000,
		MaxOutput: 128000, Reasoning: true, ReasoningEfforts: gpt6AstraEfforts,
		PriceInput: 8, PriceOutput: 40, PriceCacheRead: 0.4, PriceCacheWrite: 10,
		LongContextTiers: []PriceTier{{Above: 272000, Input: 16, Output: 60, CacheRead: 0.8, CacheWrite: 20}},
	},
	{
		Provider: "openai-codex", ID: "gpt-6.2-sol", DisplayName: "GPT-6.2 Sol",
		ContextWindow: 1050000, DesiredContextWindow: 272000, ContextSurchargeAt: 272000,
		MaxOutput: 128000, Reasoning: true, ReasoningEfforts: gpt6AstraEfforts,
		PriceInput: 2, PriceOutput: 10, PriceCacheRead: 0.1, PriceCacheWrite: 2.5,
		LongContextTiers: []PriceTier{{Above: 272000, Input: 4, Output: 15, CacheRead: 0.2, CacheWrite: 5}},
	},
	{
		Provider: "openai-codex", ID: "gpt-6.1-terra", DisplayName: "GPT-6.1 Terra",
		ContextWindow: 1050000, DesiredContextWindow: 272000, ContextSurchargeAt: 272000,
		MaxOutput: 128000, Reasoning: true, ReasoningEfforts: gpt6Efforts,
		PriceInput: 1, PriceOutput: 5, PriceCacheRead: 0.05, PriceCacheWrite: 1.25,
		LongContextTiers: []PriceTier{{Above: 272000, Input: 2, Output: 7.5, CacheRead: 0.1, CacheWrite: 2.5}},
	},
	{
		Provider: "openai-codex", ID: "gpt-6.1-sol", DisplayName: "GPT-6.1 Sol",
		ContextWindow: 1050000, DesiredContextWindow: 272000, ContextSurchargeAt: 272000,
		MaxOutput: 128000, Reasoning: true, ReasoningEfforts: gpt6AstraEfforts,
		PriceInput: 2, PriceOutput: 10, PriceCacheRead: 0.1, PriceCacheWrite: 2.5,
		LongContextTiers: []PriceTier{{Above: 272000, Input: 4, Output: 15, CacheRead: 0.2, CacheWrite: 5}},
	},
	{
		// OpenAI announced a staged rollout on 2026-09-03. Catalog presence
		// lets entitled accounts select Astra without claiming universal access.
		// CapImageOutput stays unset until this route is live-verified.
		Provider: "openai-codex", ID: "gpt-6-astra", DisplayName: "GPT-6 Astra",
		ContextWindow: 1050000, DesiredContextWindow: 272000, ContextSurchargeAt: 272000,
		MaxOutput: 128000, Reasoning: true, ReasoningEfforts: gpt6AstraEfforts,
		PriceInput: 10, PriceOutput: 50, PriceCacheRead: 1, PriceCacheWrite: 12.5,
		LongContextTiers: []PriceTier{{Above: 272000, Input: 20, Output: 75, CacheRead: 2, CacheWrite: 25}},
	},
	{
		// OpenAI launched Sol and Luna on 2026-09-22 for Plus, Pro, Business,
		// Enterprise, and Edu. Same windows and surcharge point as Astra.
		// CapImageOutput stays unset until this route is live-verified.
		Provider: "openai-codex", ID: "gpt-6-sol", DisplayName: "GPT-6 Sol",
		ContextWindow: 1050000, DesiredContextWindow: 272000, ContextSurchargeAt: 272000,
		MaxOutput: 128000, Reasoning: true, ReasoningEfforts: gpt6Efforts,
		PriceInput: 2, PriceOutput: 10, PriceCacheRead: 0.2, PriceCacheWrite: 2.5,
		LongContextTiers: []PriceTier{{Above: 272000, Input: 4, Output: 15, CacheRead: 0.4, CacheWrite: 5}},
	},
	{
		Provider: "openai-codex", ID: "gpt-6-luna", DisplayName: "GPT-6 Luna",
		ContextWindow: 1050000, DesiredContextWindow: 272000, ContextSurchargeAt: 272000,
		MaxOutput: 128000, Reasoning: true, ReasoningEfforts: gpt6Efforts,
		PriceInput: 0.1, PriceOutput: 0.5, PriceCacheRead: 0.01, PriceCacheWrite: 0.125,
		LongContextTiers: []PriceTier{{Above: 272000, Input: 0.2, Output: 0.75, CacheRead: 0.02, CacheWrite: 0.25}},
	},
}

// The GPT-6 rows declare OpenAI's published reasoning_effort sets. Only the
// chat-completions mapper reads ReasoningEfforts; the Responses routes these
// rows belong to use openAICodexReasoningEffort and ignore it. The lists are
// here for openai-compatible gateways serving the same ids. Discovery copies
// them from these rows (openAICompatCaps), which does two things for such a
// gateway:
//
//   - Off sends reasoning_effort "none" rather than omitting the field. On
//     OpenAI's Chat Completions an omitted effort means "medium", and Sol and
//     Luna refuse function calls at any effort but "none", so omitting it
//     broke tool calling on a gateway that passes Chat Completions through.
//     Any thinking level above off still cannot call tools there; only a
//     gateway that converts to the Responses API can, at any effort.
//   - "maximum" and "max" reach xhigh and max, where the undeclared mapper
//     clamps both to "high" for fear of an unknown server.
//
// Astra and Sol 6.1/6.2 list no "none", so off omits the field for them.
// Every row with a given id must declare the same set, or discovery drops
// the list rather than pick one (see sameEffortSet). The codex and Responses
// rows therefore share these variables.
var (
	gpt6Efforts      = []string{"none", "low", "medium", "high", "xhigh", "max"}
	gpt6AstraEfforts = []string{"low", "medium", "high", "xhigh", "max"}
)

// DefaultModel is used when the user does not specify one.
//
// Unstable: terva's own convention carries no promise before 1.0.
var DefaultModel Model = catalog[0] // claude-sonnet-5-5

// ----- active (merged) catalog -----
//
// A Registry (registry.go) merges four declarative layers, lowest to
// highest precedence, and its host reads it through Active, FindModel
// and ModelsForProvider:
//
//	builtin — the baked-in catalog (extended from init()s)
//	live    — /v1/models discovery or its disk cache (SetLiveModels)
//	extra   — individually registered models, e.g. the
//	          openai-compatible endpoint's listing (RegisterExtraModel)
//	user    — $TERVA_HOME/models.json overrides (SetUserOverrides)
//
// Precedence is data, not call ordering: each setter replaces only
// its own layer and the merge recomputes. A standard live
// refresh landing after compat discovery can no longer wipe the
// compat models, and models.json overrides survive every refresh
// without being re-applied. (The old single-overlay design enforced
// precedence by Load*/Set* call order across two packages and lost
// RegisterExtraModel entries whenever SetLiveModels ran second.)

// upsertModels overlays layer onto base: same provider/id replaces in
// place (wholesale), new entries append in layer order.
func upsertModels(base, layer []Model) []Model {
	if len(layer) == 0 {
		return base
	}
	index := make(map[string]int, len(base))
	for i, m := range base {
		index[m.Provider+"/"+m.ID] = i
	}
	for _, m := range layer {
		if i, ok := index[m.Provider+"/"+m.ID]; ok {
			base[i] = m
			continue
		}
		base = append(base, m)
		index[m.Provider+"/"+m.ID] = len(base) - 1
	}
	return base
}

// The package holds no Registry: the host owns one and passes it in
// (docs/plans/model-catalog.md).

// computeCost returns the USD cost for the given usage on model m.
//
// Output is billed at one rate unless the model sets PriceOutputImage, in
// which case the image tokens inside OutputTokens are split out and billed
// at their own rate. See Model.PriceOutputImage and Usage.ImageOutputTokens:
// the image models bill the two 10-20x apart, and both directions of getting
// it wrong are real money.
//
// A model with LongContextTiers is billed at the sheet its prompt length
// selects; see pricedFor.
func computeCost(m Model, u Usage) float64 {
	m = m.pricedFor(u)
	const per = 1_000_000.0
	return float64(u.InputTokens)*m.PriceInput/per +
		outputCost(m, u) +
		float64(u.CacheReadTokens)*m.PriceCacheRead/per +
		float64(u.CacheWriteTokens)*m.PriceCacheWrite/per
}

// outputCost prices OutputTokens, splitting image tokens onto their own rate
// when the model has one.
//
// ImageOutputTokens is a subset of OutputTokens, so the text-rate base is the
// remainder. Anything else would bill the image tokens twice.
func outputCost(m Model, u Usage) float64 {
	const per = 1_000_000.0
	if m.PriceOutputImage == 0 {
		// Every model with a single output rate, which is all of them
		// but the image generators. Byte-identical to the old formula.
		return float64(u.OutputTokens) * m.PriceOutput / per
	}
	image := u.ImageOutputTokens
	if image > u.OutputTokens {
		// A provider that reports a bigger subset than its own total is
		// describing something this code does not model. Bill the whole
		// output at the image rate rather than let the remainder go
		// negative and refund the difference.
		image = u.OutputTokens
	}
	text := u.OutputTokens - image
	return float64(text)*m.PriceOutput/per + float64(image)*m.PriceOutputImage/per
}

// cacheSavings returns what the prompt cache was worth on this response:
// the prompt billed at full input price, minus the prompt as actually
// billed. Negative when cache writes outweigh the reads they enabled.
//
// A model with no cache pricing (PriceCacheRead and PriceCacheWrite both
// zero) returns 0 rather than the full prompt price. Free reads would
// otherwise report the whole prompt as "saved" on every local ollama turn,
// where the honest answer is that nothing was billed and nothing was saved.
//
// The counterfactual is priced on the same sheet computeCost used. An
// uncached copy of the prompt has the same length, so it falls in the same
// tier, and a base-rate counterfactual against a long-tier bill would report
// a loss where the cache saved money.
func cacheSavings(m Model, u Usage) float64 {
	m = m.pricedFor(u)
	if m.PriceCacheRead == 0 && m.PriceCacheWrite == 0 {
		return 0
	}
	const per = 1_000_000.0
	uncached := float64(u.PromptTokens()) * m.PriceInput / per
	billed := float64(u.InputTokens)*m.PriceInput/per +
		float64(u.CacheReadTokens)*m.PriceCacheRead/per +
		float64(u.CacheWriteTokens)*m.PriceCacheWrite/per
	return uncached - billed
}

// ApplyCost stamps both money fields on a usage record from the model that
// produced it. The single place a decoder prices a response.
//
// It exists so the two stay together. CacheSavedUSD can only be computed
// here — the model is in scope, and by the time the usage row is read back
// the price sheet that applied to it is gone (a session switches models;
// the row records no model). A decoder that set CostUSD and forgot the
// savings would silently report a session as having saved nothing, so
// TestEveryProviderPricesThroughApplyCost holds every decoder to this door
// — and finds a new one by what it assigns, not by a list someone has to
// remember to extend.
func ApplyCost(m Model, u *Usage) {
	u.CostUSD = computeCost(m, *u)
	u.CacheSavedUSD = cacheSavings(m, *u)
}
