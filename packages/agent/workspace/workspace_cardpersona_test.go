package workspace

import (
	"context"
	"testing"

	"terva.sh/terva/packages/agent/ctrlproto"
)

// A card can name the saved persona its new chats open as. The order is the
// persona carried from the previous scene, then the card's, then the global
// default; a card whose persona was deleted falls through to the default.
func TestCardUserPersonaPrecedence(t *testing.T) {
	w := draftWorkspace(t)
	ctx := context.Background()
	for _, name := range []string{"Kira", "Aria"} {
		if _, err := w.UserPersonaSave(ctx, ctrlproto.UserPersonaView{Name: name}); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.UserPersonaSetDefault(ctx, ctrlproto.UserPersonaRef{Ref: "kira"}); err != nil {
		t.Fatal(err)
	}
	ivy, err := w.CardsImport(ctx, ctrlproto.CardImportParams{Bytes: []byte(`{"name":"Ivy","first_mes":"Hello {{user}}."}`)})
	if err != nil {
		t.Fatal(err)
	}
	other, err := w.CardsImport(ctx, ctrlproto.CardImportParams{Bytes: []byte(`{"name":"Rook","first_mes":"Name."}`)})
	if err != nil {
		t.Fatal(err)
	}
	userName := func(card string) string {
		t.Helper()
		info, err := w.CreateSession(ctx, ctrlproto.CreateOpts{Experience: "chat", Card: card})
		if err != nil {
			t.Fatal(err)
		}
		return w.live(info.ID).sess.Stage.UserName
	}

	if got := userName(ivy.ID); got != "Kira" {
		t.Fatalf("no card persona: opened as %q, want the global default Kira", got)
	}

	if err := w.CardUserPersonaSet(ctx, ctrlproto.CardUserPersonaSetParams{Card: ivy.ID, Ref: "aria"}); err != nil {
		t.Fatal(err)
	}
	if got := userName(ivy.ID); got != "Aria" {
		t.Errorf("card persona: opened as %q, want the card's Aria", got)
	}
	if got := userName(other.ID); got != "Kira" {
		t.Errorf("another card: opened as %q; one card's persona must not reach another", got)
	}
	if res, _ := w.ModelDefaultFor(ctx, ctrlproto.DefaultForParams{Card: ivy.ID}); res.UserPersona != "aria" {
		t.Errorf("default_for user_persona = %q, want aria", res.UserPersona)
	}

	if err := w.CardUserPersonaSet(ctx, ctrlproto.CardUserPersonaSetParams{Card: ivy.ID, Ref: "nobody-saved"}); err == nil {
		t.Error("a ref that names no saved persona was stored")
	}

	// Deleting the persona the card names falls through to the global default.
	if err := w.UserPersonaDelete(ctx, ctrlproto.UserPersonaRef{Ref: "aria"}); err != nil {
		t.Fatal(err)
	}
	if got := userName(ivy.ID); got != "Kira" {
		t.Errorf("deleted card persona: opened as %q, want the global default Kira", got)
	}
	if res, _ := w.ModelDefaultFor(ctx, ctrlproto.DefaultForParams{Card: ivy.ID}); res.UserPersona != "" {
		t.Errorf("default_for still names the deleted persona: %q", res.UserPersona)
	}

	// Clearing it is accepted.
	if err := w.CardUserPersonaSet(ctx, ctrlproto.CardUserPersonaSetParams{Card: ivy.ID}); err != nil {
		t.Fatal(err)
	}
}

// A malformed card id is the caller's mistake, so both card setters refuse it
// as a bad request rather than as an internal failure.
func TestCardSettersRefuseAMalformedCardID(t *testing.T) {
	capHome(t)
	w := &Workspace{ctx: context.Background(), diag: func(string) {}, sessions: map[string]*wsSession{}}
	ctx := context.Background()
	for _, card := range []string{"../escape", "a/b"} {
		err := w.CardUserPersonaSet(ctx, ctrlproto.CardUserPersonaSetParams{Card: card})
		if got := wireCode(t, err); got != ctrlproto.CodeBadRequest {
			t.Errorf("persona, card %q: code = %q, want %q", card, got, ctrlproto.CodeBadRequest)
		}
		err = w.CardMaxTokensSet(ctx, ctrlproto.CardMaxTokensSetParams{Card: card, MaxTokens: 700})
		if got := wireCode(t, err); got != ctrlproto.CodeBadRequest {
			t.Errorf("cap, card %q: code = %q, want %q", card, got, ctrlproto.CodeBadRequest)
		}
	}
}
