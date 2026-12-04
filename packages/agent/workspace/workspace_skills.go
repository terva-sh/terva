package workspace

import (
	"context"

	"terva.sh/terva/packages/agent/ctrlproto"
	"terva.sh/terva/packages/agent/skills"
)

var _ ctrlproto.SkillsController = (*Workspace)(nil)

// ListSkills returns sess's active in-memory skill catalog without rescanning
// disk.
func (w *Workspace) ListSkills(_ context.Context, sess string) (ctrlproto.SkillsListResult, error) {
	s, err := w.resolve(sess)
	if err != nil {
		return ctrlproto.SkillsListResult{}, err
	}
	return ctrlproto.SkillsListResult{Skills: wireSkillsFromCatalog(w.SessionSkills(s.id))}, nil
}

// ReloadSkills rescans disk and swaps sess's live skill tool catalog without
// rebuilding the system prompt (cache-safe).
func (w *Workspace) ReloadSkills(_ context.Context, sess string) (ctrlproto.SkillsReloadResult, error) {
	s, err := w.resolve(sess)
	if err != nil {
		return ctrlproto.SkillsReloadResult{}, err
	}
	return ctrlproto.SkillsReloadResult{Skills: wireSkillsFromCatalog(w.reloadSkills(s.id))}, nil
}

// ReloadSkillsPrompt rescans disk, swaps the live catalog, and rebuilds sess's
// system prompt when the model-visible skill manifest changed.
func (w *Workspace) ReloadSkillsPrompt(_ context.Context, sess string) (ctrlproto.SkillsReloadPromptResult, error) {
	s, err := w.resolve(sess)
	if err != nil {
		return ctrlproto.SkillsReloadPromptResult{}, err
	}
	st := w.ReloadSkillsAndPrompt(s.id)
	return ctrlproto.SkillsReloadPromptResult{
		Available:     st.Available,
		Added:         st.Added,
		Removed:       st.Removed,
		PromptRebuilt: st.PromptRebuilt,
	}, nil
}

// wireSkillsFromCatalog converts discovered skills to lossless ctrlproto wire
// entries. Shadowed losers are nested under their winner without back-pointers.
func wireSkillsFromCatalog(list []*skills.Skill) []ctrlproto.SkillEntry {
	if len(list) == 0 {
		return nil
	}
	out := make([]ctrlproto.SkillEntry, 0, len(list))
	for _, sk := range list {
		if sk == nil {
			continue
		}
		out = append(out, wireSkillEntry(sk))
	}
	return out
}

func wireSkillEntry(sk *skills.Skill) ctrlproto.SkillEntry {
	entry := ctrlproto.SkillEntry{
		Name:                   sk.Name,
		Namespace:              sk.Namespace,
		Description:            sk.Description,
		Body:                   sk.Body,
		Path:                   sk.Path,
		Source:                 sk.Source,
		Project:                sk.Project,
		Pinned:                 sk.Pinned,
		Builtin:                sk.Builtin,
		DisableModelInvocation: sk.DisableModelInvocation,
		ArgumentHint:           sk.ArgumentHint,
	}
	if len(sk.Shadowed) > 0 {
		entry.Shadowed = make([]ctrlproto.SkillEntry, 0, len(sk.Shadowed))
		for _, loser := range sk.Shadowed {
			if loser != nil {
				entry.Shadowed = append(entry.Shadowed, wireSkillEntry(loser))
			}
		}
	}
	return entry
}
