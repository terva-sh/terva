package ctrlproto

import "context"

// Saved user personas on the wire — the reusable "who I am in the story"
// identities (name + description), distinct from the agent personas that shape a
// CHARACTER (personas.*). One may be the DEFAULT a new immersive session
// pre-fills, so a chat no longer opens as the literal "User". A saved user
// persona is benign data (no charter, no authority), so these verbs are ungated
// beyond the workspace's own auth — unlike personas.*, which are trusted-tier.
//
// UserPersonasController is OPTIONAL, like the other Stage controllers, so the
// verbs do not ripple to the base WorkspaceService implementers.
type UserPersonasController interface {
	// UserPersonasList returns every saved user persona (name-sorted), one marked
	// default if the user set one.
	UserPersonasList(ctx context.Context) (UserPersonasListResult, error)
	// UserPersonaSave upserts a saved persona by a slug of its name, preserving its
	// default status (changed only via UserPersonaSetDefault). A Ref names the
	// persona being edited, so a changed name RENAMES it instead of creating a
	// second one; a rename onto a name already taken is refused.
	UserPersonaSave(ctx context.Context, p UserPersonaView) (UserPersonaView, error)
	// UserPersonaDelete removes a saved persona; a missing one is a no-op.
	UserPersonaDelete(ctx context.Context, p UserPersonaRef) error
	// UserPersonaSetDefault marks one persona the default (clearing the others); an
	// empty ref clears the default entirely.
	UserPersonaSetDefault(ctx context.Context, p UserPersonaRef) error
	// UserLineLengthSet sets the room for a Suggest draft of the player's own
	// line, in output tokens. 0 clears it, so it inherits the Suggest default.
	UserLineLengthSet(ctx context.Context, p UserLineLengthSetParams) error
}

// UserPersonaView is one saved user persona (mirrors build.UserPersona).
//
// Ref is server-assigned on the way out (the name slug the persona is stored
// under). On the way IN to userpersonas.save it identifies WHICH persona is
// being edited: send it and a changed Name renames that persona, omit it and the
// name alone decides, which makes a rename indistinguishable from a create.
type UserPersonaView struct {
	Ref         string `json:"ref,omitempty"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Gender      string `json:"gender,omitempty"`
	Pronouns    string `json:"pronouns,omitempty"`
	Default     bool   `json:"default,omitempty"`
}

// UserPersonaRef names a saved persona by ref; an empty ref on set_default clears
// the default.
type UserPersonaRef struct {
	Ref string `json:"ref"`
}

// UserPersonasListResult is the payload of userpersonas.list.
type UserPersonasListResult struct {
	Personas []UserPersonaView `json:"personas"`
	// LineLength is the player's own Suggest line length, or 0 when it is
	// unset. LineLengthInherited is the room an unset value gives now.
	LineLength          int `json:"line_length,omitempty"`
	LineLengthInherited int `json:"line_length_inherited,omitempty"`
}

// UserLineLengthSetParams sets the player's own Suggest line length. Zero
// clears it.
type UserLineLengthSetParams struct {
	MaxTokens int `json:"max_tokens"`
}
