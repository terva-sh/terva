package ctrlproto

import "context"

// Per-card default model on the wire. A card's default is terva-owned metadata,
// kept outside the card like a group (build.CardModelStore) — a seed for a
// session started from the card, resolved through Card → World → Workspace.
//
// CardModelController is OPTIONAL, like CardGroupsController: a carrier that
// serves no card library simply does not implement it and both verbs answer
// "unsupported". Its only client consumers are card-context pickers (the card
// doctor's model, the CardSheet default row), which exist only where the library
// does — so gating the resolver here costs nothing. sessions.create resolves its
// seed through the same Go authority (Workspace.effectiveDefaultModel) directly,
// off the wire.
type CardModelController interface {
	// ModelDefaultFor resolves the effective default provider+model for a
	// context, walking Card → World → Workspace. It is the single authority every
	// "what's the default here?" surface consults, so a card's default propagates
	// to the card doctor, the session seed, and any picker's fallback row
	// identically. Source names the rung that won.
	ModelDefaultFor(ctx context.Context, p DefaultForParams) (DefaultForResult, error)
	// CardModelSet writes a card's default (provider+model), or clears it when
	// both are empty — the "fall back to the workspace default" choice. Clearing a
	// card that had none is not an error.
	CardModelSet(ctx context.Context, p CardModelSetParams) error
	// CardMaxTokensSet writes a card's output cap, or clears it at 0. It
	// leaves the card's model alone, which is why it is its own verb: an
	// absent field on cardmodel.set already means "clear the model".
	CardMaxTokensSet(ctx context.Context, p CardMaxTokensSetParams) error
	// CardUserPersonaSet names the saved user persona a new chat with the
	// card opens as, or clears it with an empty ref. Its own verb for the
	// reason CardMaxTokensSet is.
	CardUserPersonaSet(ctx context.Context, p CardUserPersonaSetParams) error
	// CardSuggestModelSet pins the model Suggest drafts with in the card's
	// chats, or clears it with both fields empty.
	CardSuggestModelSet(ctx context.Context, p CardSuggestModelSetParams) error
	// SuggestDefaultSet pins the model Suggest drafts with in every chat whose
	// card pins none, or clears it with both fields empty.
	SuggestDefaultSet(ctx context.Context, p SuggestDefaultSetParams) error
}

// DefaultForParams names the context to resolve a default for. Both fields are
// optional: with neither, the result is just the workspace default. World is
// accepted now but has no rung yet (no world-level default model exists) —
// reserved so the day one is added, callers need no change.
type DefaultForParams struct {
	Card  string `json:"card,omitempty"`
	World string `json:"world,omitempty"`
}

// DefaultSource names which rung of Card → World → Workspace supplied the
// resolved default — so a picker's fallback row can say what it inherits, and a
// card-scoped surface can tell "this card has its own" from "inheriting".
type DefaultSource string

const (
	DefaultSourceCard      DefaultSource = "card"
	DefaultSourceWorld     DefaultSource = "world"
	DefaultSourceWorkspace DefaultSource = "workspace"
)

// DefaultForResult is the resolved effective default. Provider/Model are empty
// only when the workspace itself names no default and no catalog fallback
// exists; Source is always set.
type DefaultForResult struct {
	Provider string        `json:"provider"`
	Model    string        `json:"model"`
	Source   DefaultSource `json:"source"`
	// MaxTokens is the answer room a line from this card's character gets, in
	// output tokens, and MaxTokensSource names the rung it came from: a
	// CapSource value. Both are empty when no card was asked about.
	MaxTokens       int    `json:"max_tokens,omitempty"`
	MaxTokensSource string `json:"max_tokens_source,omitempty"`
	// UserPersona is the ref of the saved user persona this card's new chats
	// open as, when the card names one that still exists. Empty means the
	// global default applies.
	UserPersona string `json:"user_persona,omitempty"`
	// SuggestProvider and SuggestModel are the model a Suggest draft uses
	// when the sheet picks none, and SuggestSource names the pin it came
	// from: a SuggestSource value. All three are empty when Suggest uses the
	// session model.
	SuggestProvider string `json:"suggest_provider,omitempty"`
	SuggestModel    string `json:"suggest_model,omitempty"`
	SuggestSource   string `json:"suggest_source,omitempty"`
}

// The pins a Suggest model resolves through, highest first. No pin means the
// session model.
const (
	SuggestSourceCard  = "card"  // the card's own Suggest model
	SuggestSourceStage = "stage" // the Stage-wide stage_suggest_model
)

// CardSuggestModelSetParams pins the model Suggest drafts with in one card's
// chats. Both fields empty clear it.
type CardSuggestModelSetParams struct {
	Card     string `json:"card"`
	Provider string `json:"provider,omitempty"`
	Model    string `json:"model,omitempty"`
}

// SuggestDefaultSetParams pins the Stage-wide Suggest model. Both fields
// empty clear it.
type SuggestDefaultSetParams struct {
	Provider string `json:"provider,omitempty"`
	Model    string `json:"model,omitempty"`
}

// The rungs a Stage output cap resolves through, highest first.
const (
	CapSourceCard    = "card"    // the card's own cap
	CapSourceStage   = "stage"   // the person's default in stage_output_caps
	CapSourceBuiltin = "builtin" // terva's own value for the tool
)

// CardUserPersonaSetParams names the saved user persona a new chat with the
// card opens as. An empty Ref clears it.
type CardUserPersonaSetParams struct {
	Card string `json:"card"`
	Ref  string `json:"ref,omitempty"`
}

// CardMaxTokensSetParams sets or clears a card's output cap: the answer room
// for that character's lines. 0 clears it, and the card inherits again.
type CardMaxTokensSetParams struct {
	Card      string `json:"card"`
	MaxTokens int    `json:"max_tokens"`
}

// CardModelSetParams sets or clears a card's default model. Empty Provider AND
// Model clears it (drops the sidecar entry → back to the workspace default).
type CardModelSetParams struct {
	Card     string `json:"card"`
	Provider string `json:"provider,omitempty"`
	Model    string `json:"model,omitempty"`
}
