package workspace

import (
	"context"
	"strings"
	"sync"

	"terva.sh/terva/packages/agent/build"
	"terva.sh/terva/packages/agent/config"
	"terva.sh/terva/packages/agent/ctrlproto"
	"terva.sh/terva/packages/agent/modelreg"
	"terva.sh/terva/packages/i18n"
	"terva.sh/terva/packages/provider"
)

// The model Suggest drafts with (TKT-01MABSBZRGWG3HP3P05KF0FMGJ). A draft
// resolves, highest first: the model the sheet picked for this draft, the
// pin on the chat's card, the Stage-wide pin, then the session model. A pin
// that no longer resolves, or has no credential, falls through to the next
// rung, the way a card's deleted persona falls through to the global one.

// suggestPin is one rung of that ladder.
type suggestPin struct {
	provider, model, source string
}

// suggestPins lists the pins that apply to a chat with card, highest first.
// card may be "".
func (w *Workspace) suggestPins(card string) []suggestPin {
	var out []suggestPin
	if card = strings.TrimSpace(card); card != "" {
		if cm, ok, _ := w.cardModelStore().Get(card); ok && strings.TrimSpace(cm.SuggestModel) != "" {
			out = append(out, suggestPin{cm.SuggestProvider, cm.SuggestModel, ctrlproto.SuggestSourceCard})
		}
	}
	if cfg, err := config.LoadConfig(); err == nil && cfg.StageSuggestModel != nil && strings.TrimSpace(cfg.StageSuggestModel.Model) != "" {
		out = append(out, suggestPin{cfg.StageSuggestModel.Provider, cfg.StageSuggestModel.Model, ctrlproto.SuggestSourceStage})
	}
	return out
}

// usablePin resolves the first pin for card that has a usable client, over
// base. ok is false when none does, and Suggest then uses the session model.
// note, when set, hears about each pin it skips.
func (w *Workspace) usablePin(base build.Args, card string, note func(string)) (pin suggestPin, cl provider.Client, model string, ok bool) {
	for _, p := range w.suggestPins(card) {
		c, m, err := w.overrideClient(base, p.provider, p.model)
		if err == nil {
			return p, c, m, true
		}
		if note != nil {
			note(i18n.T("suggest: the %s pin %s/%s is unusable, trying the next: %v", p.source, p.provider, p.model, err))
		}
	}
	return suggestPin{}, nil, "", false
}

// skippedPins remembers each unusable-pin notice already written, so a pin
// that stays unusable is reported once per process rather than per draft.
var skippedPins sync.Map

// suggestClient resolves the pin a draft in s's chat uses.
func (w *Workspace) suggestClient(s *wsSession) (cl provider.Client, model string, ok bool) {
	note := func(msg string) {
		if _, seen := skippedPins.LoadOrStore(msg, true); !seen {
			w.diag(msg)
		}
	}
	_, cl, model, ok = w.usablePin(s.argsSnapshot(), s.sess.Stage.Card, note)
	return cl, model, ok
}

// resolvePin checks a model against the catalog and returns it qualified, so a
// pin never names a model the workspace cannot find. Both empty is a clear.
func resolvePin(prov, model string) (string, string, error) {
	prov, model = strings.TrimSpace(prov), strings.TrimSpace(model)
	if prov == "" && model == "" {
		return "", "", nil
	}
	m, err := modelreg.FindModel(prov, model)
	if err != nil {
		return "", "", ctrlproto.Errorf(ctrlproto.CodeBadRequest, "unknown model %q: %v", model, err)
	}
	return m.Provider, m.ID, nil
}

// CardSuggestModelSet pins the model Suggest drafts with in one card's chats.
func (w *Workspace) CardSuggestModelSet(_ context.Context, p ctrlproto.CardSuggestModelSetParams) error {
	card := strings.TrimSpace(p.Card)
	if card == "" {
		return ctrlproto.Errorf(ctrlproto.CodeBadRequest, "a card's Suggest model needs a card")
	}
	prov, model, err := resolvePin(p.Provider, p.Model)
	if err != nil {
		return err
	}
	if err := w.cardModelStore().SetSuggestModel(card, prov, model); err != nil {
		return ctrlproto.Errorf(cardStoreCode(err), "set card Suggest model: %v", err)
	}
	w.broadcastLibraryChanged()
	return nil
}

// SuggestDefaultSet pins the Stage-wide Suggest model, in the user layer.
func (w *Workspace) SuggestDefaultSet(_ context.Context, p ctrlproto.SuggestDefaultSetParams) error {
	prov, model, err := resolvePin(p.Provider, p.Model)
	if err != nil {
		return err
	}
	if err := config.MutateConfig(func(c *config.Config) {
		c.StageSuggestModel = nil
		if model != "" {
			c.StageSuggestModel = &config.ModelPin{Provider: prov, Model: model}
		}
	}); err != nil {
		return ctrlproto.Errorf(ctrlproto.CodeInternal, "save config: %v", err)
	}
	w.broadcastLibraryChanged()
	return nil
}
