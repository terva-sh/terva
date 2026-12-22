package workspace

import (
	"context"
	"testing"

	"terva.sh/terva/packages/agent/ctrlproto"
)

// noKeys keeps a credential in the developer's shell from deciding a test.
func noKeys(t *testing.T) {
	t.Helper()
	for _, k := range []string{"OPENAI_API_KEY", "ANTHROPIC_API_KEY"} {
		t.Setenv(k, "")
	}
}

// The pins, highest first: the chat's card, then Stage-wide, then nothing
// (the session model) — and models.default_for reports the one that wins
// (TKT-01MABSBZRGWG3HP3P05KF0FMGJ).
func TestSuggestModelPins(t *testing.T) {
	capHome(t)
	// Both pins usable, so the ladder alone decides. A pin without a
	// credential is TestSuggestDefaultForSkipsAnUnusablePin's case.
	t.Setenv("OPENAI_API_KEY", "test-key")
	t.Setenv("ANTHROPIC_API_KEY", "test-key")
	w := &Workspace{ctx: context.Background(), diag: func(string) {}, sessions: map[string]*wsSession{}}
	ctx := context.Background()
	const card, other = "elira-abc123", "mara-def456"
	suggest := func(c string) (string, string) {
		t.Helper()
		res, err := w.ModelDefaultFor(ctx, ctrlproto.DefaultForParams{Card: c})
		if err != nil {
			t.Fatal(err)
		}
		return res.SuggestModel, res.SuggestSource
	}

	if m, src := suggest(card); m != "" || src != "" {
		t.Fatalf("nothing pinned: %q from %q", m, src)
	}
	if err := w.SuggestDefaultSet(ctx, ctrlproto.SuggestDefaultSetParams{Provider: "openai", Model: "gpt-5.2"}); err != nil {
		t.Fatal(err)
	}
	if m, src := suggest(card); m != "gpt-5.2" || src != ctrlproto.SuggestSourceStage {
		t.Errorf("Stage pin: %q from %q", m, src)
	}
	if err := w.CardSuggestModelSet(ctx, ctrlproto.CardSuggestModelSetParams{Card: card, Provider: "anthropic", Model: "claude-opus-5-5"}); err != nil {
		t.Fatal(err)
	}
	if m, src := suggest(card); m != "claude-opus-5-5" || src != ctrlproto.SuggestSourceCard {
		t.Errorf("card pin: %q from %q", m, src)
	}
	if m, src := suggest(other); m != "gpt-5.2" || src != ctrlproto.SuggestSourceStage {
		t.Errorf("another card took this card's pin: %q from %q", m, src)
	}
	// A file holding only a Suggest pin is not a default model of the card's own.
	if res, _ := w.ModelDefaultFor(ctx, ctrlproto.DefaultForParams{Card: card}); res.Source != ctrlproto.DefaultSourceWorkspace {
		t.Errorf("a Suggest-only card claimed the model rung: %+v", res)
	}

	for name, err := range map[string]error{
		"card":  w.CardSuggestModelSet(ctx, ctrlproto.CardSuggestModelSetParams{Card: card, Model: "not-a-real-model"}),
		"stage": w.SuggestDefaultSet(ctx, ctrlproto.SuggestDefaultSetParams{Model: "not-a-real-model"}),
	} {
		if err == nil || wireCode(t, err) != ctrlproto.CodeBadRequest {
			t.Errorf("%s: an unknown model: err = %v, want bad_request", name, err)
		}
	}
	if err := w.CardSuggestModelSet(ctx, ctrlproto.CardSuggestModelSetParams{Card: "../escape", Model: "gpt-5.2"}); err == nil || wireCode(t, err) != ctrlproto.CodeBadRequest {
		t.Errorf("a malformed card id: err = %v, want bad_request", err)
	}

	if err := w.CardSuggestModelSet(ctx, ctrlproto.CardSuggestModelSetParams{Card: card}); err != nil {
		t.Fatal(err)
	}
	if m, src := suggest(card); m != "gpt-5.2" || src != ctrlproto.SuggestSourceStage {
		t.Errorf("after the card clear: %q from %q", m, src)
	}
	if err := w.SuggestDefaultSet(ctx, ctrlproto.SuggestDefaultSetParams{}); err != nil {
		t.Fatal(err)
	}
	if m, src := suggest(card); m != "" || src != "" {
		t.Errorf("after both clears: %q from %q", m, src)
	}
}

// A pin the draft cannot use falls through: past an unusable card pin to the
// Stage pin, and past every pin to the session model.
func TestSuggestDraftFallsThroughAnUnusablePin(t *testing.T) {
	capHome(t)
	noKeys(t)
	cl := &scriptedClient{replies: []string{"a line"}}
	s := thinkerSession(t, cl)
	s.ws.sessions = map[string]*wsSession{s.id: s}
	s.sess.Stage.Card = "elira-ref"
	ctx := context.Background()
	if err := s.ws.SuggestDefaultSet(ctx, ctrlproto.SuggestDefaultSetParams{Provider: "openai", Model: "gpt-5.2"}); err != nil {
		t.Fatal(err)
	}
	if err := s.ws.CardSuggestModelSet(ctx, ctrlproto.CardSuggestModelSetParams{Card: "elira-ref", Provider: "anthropic", Model: "claude-opus-5-5"}); err != nil {
		t.Fatal(err)
	}

	// No credential for either pin: the draft runs on the session's client.
	if _, err := s.ws.SuggestReply(ctx, s.id, ctrlproto.SuggestParams{}); err != nil {
		t.Fatalf("SuggestReply: %v", err)
	}
	onlyRequest(t, cl)

	// A credential for the Stage pin only: the card pin falls through to it.
	t.Setenv("OPENAI_API_KEY", "test-key")
	if _, m, ok := s.ws.suggestClient(s); !ok || m != "gpt-5.2" {
		t.Errorf("past an unusable card pin: model %q ok=%v, want the Stage pin", m, ok)
	}
	// And the card pin wins once it is usable.
	t.Setenv("ANTHROPIC_API_KEY", "test-key")
	if _, m, ok := s.ws.suggestClient(s); !ok || m != "claude-opus-5-5" {
		t.Errorf("a usable card pin: model %q ok=%v", m, ok)
	}
}

// models.default_for names the pin a draft would use. A card pin with no
// credential is skipped there too, or the sheet would name a model the draft
// never runs on.
func TestSuggestDefaultForSkipsAnUnusablePin(t *testing.T) {
	capHome(t)
	noKeys(t)
	t.Setenv("OPENAI_API_KEY", "test-key")
	w := &Workspace{ctx: context.Background(), diag: func(string) {}, sessions: map[string]*wsSession{}}
	ctx := context.Background()
	if err := w.SuggestDefaultSet(ctx, ctrlproto.SuggestDefaultSetParams{Provider: "openai", Model: "gpt-5.2"}); err != nil {
		t.Fatal(err)
	}
	if err := w.CardSuggestModelSet(ctx, ctrlproto.CardSuggestModelSetParams{Card: "elira-abc123", Provider: "anthropic", Model: "claude-opus-5-5"}); err != nil {
		t.Fatal(err)
	}
	res, err := w.ModelDefaultFor(ctx, ctrlproto.DefaultForParams{Card: "elira-abc123"})
	if err != nil {
		t.Fatal(err)
	}
	if res.SuggestModel != "gpt-5.2" || res.SuggestSource != ctrlproto.SuggestSourceStage {
		t.Errorf("reported %q from %q; the card pin has no credential, so drafts use the Stage pin", res.SuggestModel, res.SuggestSource)
	}
}

// The sheet's pick for one draft wins over every pin: an unknown pick is
// refused, not quietly replaced by a usable pin.
func TestSuggestSheetPickWinsOverThePins(t *testing.T) {
	capHome(t)
	noKeys(t)
	t.Setenv("OPENAI_API_KEY", "test-key")
	cl := &scriptedClient{replies: []string{"a line"}}
	s := thinkerSession(t, cl)
	s.ws.sessions = map[string]*wsSession{s.id: s}
	ctx := context.Background()
	if err := s.ws.SuggestDefaultSet(ctx, ctrlproto.SuggestDefaultSetParams{Provider: "openai", Model: "gpt-5.2"}); err != nil {
		t.Fatal(err)
	}
	_, err := s.ws.SuggestReply(ctx, s.id, ctrlproto.SuggestParams{Model: "not-a-real-model"})
	if err == nil || wireCode(t, err) != ctrlproto.CodeBadRequest {
		t.Errorf("a draft with its own pick: err = %v, want the pick refused", err)
	}
	if n := len(cl.requests()); n != 0 {
		t.Errorf("the draft ran %d request(s) on another model", n)
	}
}
