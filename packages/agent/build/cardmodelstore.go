package build

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"

	"terva.sh/terva/packages/agent/config"
	"terva.sh/terva/packages/agent/slug"

	"terva.sh/terva/packages/privfs"
)

// A card's default model is terva-owned metadata, kept OUTSIDE the card exactly
// like a card group (see groupstore.go): filing a card with a preferred model
// never rewrites the card JSON, so an exported or shared card carries none of
// the local choice. One flat file per card, keyed by the library card id:
//
//	$TERVA_HOME/card-models/<cardid>.json  — {provider, model, max_tokens, user_persona}
//
// The pref is a SEED, not a live binding — a session started from the card
// resolves its base model through this (the top rung of Card → World →
// Workspace; see Workspace.effectiveDefaultModel), and thereafter owns its own
// model. Clearing the pref (Set with both fields empty) leaves the file only if
// it still holds a cap, so the card falls back to the workspace default again.
//
// The same file holds the card's output cap: how long this character's lines
// may run. It rides beside the model because it is the same kind of statement
// (local, about the character, never exported), and each half is written
// without touching the other.

// CardModel is a card's default provider+model and its output cap. Every field
// empty means "unset", and the store never persists that (it deletes instead),
// so a loaded doc always names a model or a cap.
type CardModel struct {
	Provider string `json:"provider,omitempty"`
	Model    string `json:"model,omitempty"`
	// MaxTokens is the answer room for this character's lines, in output
	// tokens. 0 means the card inherits.
	MaxTokens int `json:"max_tokens,omitempty"`
	// UserPersona is the ref of the saved user persona a new chat with this
	// card opens as. Empty means the global default applies.
	UserPersona string `json:"user_persona,omitempty"`
	// SuggestProvider and SuggestModel pin the model Suggest drafts with in
	// this card's chats. Empty means the Stage-wide pin, then the session
	// model, applies.
	SuggestProvider string `json:"suggest_provider,omitempty"`
	SuggestModel    string `json:"suggest_model,omitempty"`
}

// empty reports whether doc carries nothing worth a file.
func (doc CardModel) empty() bool {
	return doc.Provider == "" && doc.Model == "" && doc.MaxTokens <= 0 && doc.UserPersona == "" &&
		doc.SuggestProvider == "" && doc.SuggestModel == ""
}

// ErrInvalidCardID marks a card id the store refuses: empty, or one that would
// leave the store's directory. It is the caller's mistake, not a disk failure.
var ErrInvalidCardID = errors.New("invalid card id")

func validCardID(id string) error {
	if slug.ValidID(id) != nil {
		return fmt.Errorf("%w %q", ErrInvalidCardID, id)
	}
	return nil
}

// CardModelDir is the on-disk root, created lazily on first Set; a missing
// directory reads as "no card has a pref".
func CardModelDir() string { return filepath.Join(config.TervaHome(), "card-models") }

// cardModelMu serializes each read-modify-write of a card's file. The model and
// the cap share one document, so two unserialized setters can each read the old
// doc, and the later write restores the field the other one changed. It is
// package-level because every caller opens its own CardModelStore.
var cardModelMu sync.Mutex

// CardModelStore is the flat library of per-card model prefs.
type CardModelStore struct{ dir string }

// NewCardModelStore opens the store at the current $TERVA_HOME.
func NewCardModelStore() *CardModelStore { return &CardModelStore{dir: CardModelDir()} }

// Get loads a card's pref. The bool is false (with no error) when the card has
// none — the common case — so a fallback lookup reads cleanly as "not set".
func (s *CardModelStore) Get(cardID string) (CardModel, bool, error) {
	if err := validCardID(cardID); err != nil {
		return CardModel{}, false, err
	}
	raw, err := os.ReadFile(filepath.Join(s.dir, cardID+".json"))
	if err != nil {
		if os.IsNotExist(err) {
			return CardModel{}, false, nil
		}
		return CardModel{}, false, fmt.Errorf("card model %q: %w", cardID, err)
	}
	var doc CardModel
	if err := json.Unmarshal(raw, &doc); err != nil {
		return CardModel{}, false, fmt.Errorf("card model %q: %w", cardID, err)
	}
	// A file that somehow holds an empty pref reads as unset rather than as a
	// pref for the empty model.
	if doc.MaxTokens < 0 {
		doc.MaxTokens = 0
	}
	if doc.empty() {
		return CardModel{}, false, nil
	}
	return doc, true, nil
}

// Set writes a card's model pref, or clears it when both fields are empty (the
// "clear, fall back to the workspace default" choice). The card's cap is kept.
// Writing only a model with no provider is allowed — the resolver disambiguates
// it against the catalog like any unqualified id.
func (s *CardModelStore) Set(cardID, provider, model string) error {
	cardModelMu.Lock()
	defer cardModelMu.Unlock()
	doc, _, err := s.Get(cardID)
	if err != nil {
		// A file that does not parse is replaced rather than kept broken. An
		// invalid id fails again in write, with its own error.
		doc = CardModel{}
	}
	doc.Provider, doc.Model = provider, model
	return s.write(cardID, doc)
}

// SetMaxTokens writes a card's output cap, or clears it when n is 0. The model
// pref is kept.
func (s *CardModelStore) SetMaxTokens(cardID string, n int) error {
	if n < 0 {
		return fmt.Errorf("card model %q: a cap of %d tokens is negative", cardID, n)
	}
	cardModelMu.Lock()
	defer cardModelMu.Unlock()
	doc, _, err := s.Get(cardID)
	if err != nil {
		doc = CardModel{} // as in Set
	}
	doc.MaxTokens = n
	return s.write(cardID, doc)
}

// SetUserPersona writes the saved user persona a new chat with the card opens
// as, or clears it when ref is empty. The other fields are kept.
func (s *CardModelStore) SetUserPersona(cardID, ref string) error {
	cardModelMu.Lock()
	defer cardModelMu.Unlock()
	doc, _, err := s.Get(cardID)
	if err != nil {
		doc = CardModel{} // as in Set
	}
	doc.UserPersona = ref
	return s.write(cardID, doc)
}

// SetSuggestModel writes the model Suggest drafts with in the card's chats, or
// clears it when both fields are empty. The other fields are kept.
func (s *CardModelStore) SetSuggestModel(cardID, provider, model string) error {
	cardModelMu.Lock()
	defer cardModelMu.Unlock()
	doc, _, err := s.Get(cardID)
	if err != nil {
		doc = CardModel{} // as in Set
	}
	doc.SuggestProvider, doc.SuggestModel = provider, model
	return s.write(cardID, doc)
}

// write persists doc, or deletes the file when doc is empty.
func (s *CardModelStore) write(cardID string, doc CardModel) error {
	if err := validCardID(cardID); err != nil {
		return err
	}
	if doc.empty() {
		return s.Delete(cardID)
	}
	raw, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return err
	}
	if err := privfs.MkdirAll(s.dir); err != nil {
		return err
	}
	return privfs.WriteFileMode(filepath.Join(s.dir, cardID+".json"), raw, 0o644)
}

// Delete drops a card's pref. A card that never had one is not an error — the
// end state (no pref) is the same either way.
func (s *CardModelStore) Delete(cardID string) error {
	if err := validCardID(cardID); err != nil {
		return err
	}
	err := os.Remove(filepath.Join(s.dir, cardID+".json"))
	if err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("card model %q: %w", cardID, err)
	}
	return nil
}
