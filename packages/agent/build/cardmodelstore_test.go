package build

import (
	"sync"
	"testing"

	"terva.sh/terva/packages/testsupport"
)

// The card-model store: a card with no pref reads as unset (not an error), Set
// round-trips, an empty Set clears the file (back to the workspace default), and
// a directory-escaping id is refused.
func TestCardModelStoreRoundTrip(t *testing.T) {
	t.Setenv("TERVA_HOME", testsupport.TempDir(t))
	s := NewCardModelStore()

	// Unset is the common case: no file, no error, ok=false.
	if _, ok, err := s.Get("alice-abc123"); err != nil || ok {
		t.Fatalf("unset card should read false/nil, got ok=%v err=%v", ok, err)
	}

	if err := s.Set("alice-abc123", "openai", "gpt-5.6"); err != nil {
		t.Fatal(err)
	}
	got, ok, err := s.Get("alice-abc123")
	if err != nil || !ok {
		t.Fatalf("set card should read back: ok=%v err=%v", ok, err)
	}
	if got.Provider != "openai" || got.Model != "gpt-5.6" {
		t.Errorf("round trip lost the pref: %+v", got)
	}

	// A second card is independent.
	if _, ok, _ := s.Get("bob-def456"); ok {
		t.Error("bob should have no pref")
	}

	// Clearing (both fields empty) deletes the file → back to unset.
	if err := s.Set("alice-abc123", "", ""); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := s.Get("alice-abc123"); ok {
		t.Error("cleared card should read as unset")
	}
	// Clearing a card that never had a pref is not an error.
	if err := s.Set("never-had-one", "", ""); err != nil {
		t.Errorf("clearing an unset card should be a no-op: %v", err)
	}

	// A model with no provider is allowed (the resolver disambiguates later).
	if err := s.Set("carol-777aaa", "", "glm-5.2"); err != nil {
		t.Fatal(err)
	}
	if got, ok, _ := s.Get("carol-777aaa"); !ok || got.Model != "glm-5.2" || got.Provider != "" {
		t.Errorf("provider-less pref not stored: ok=%v %+v", ok, got)
	}

	// A directory-escaping id is refused on every path.
	if _, _, err := s.Get("../escape"); err == nil {
		t.Error("Get should reject a traversal id")
	}
	if err := s.Set("../escape", "openai", "gpt-5.6"); err == nil {
		t.Error("Set should reject a traversal id")
	}
}

// The cap and the model share a file, and each is written without touching the
// other: clearing the model keeps the cap, and clearing the cap keeps the model.
func TestCardModelStoreCapRidesBesideTheModel(t *testing.T) {
	t.Setenv("TERVA_HOME", testsupport.TempDir(t))
	s := NewCardModelStore()
	const id = "alice-abc123"

	if err := s.SetMaxTokens(id, 600); err != nil {
		t.Fatal(err)
	}
	got, ok, err := s.Get(id)
	if err != nil || !ok || got.MaxTokens != 600 || got.Model != "" {
		t.Fatalf("a cap alone should read back: %+v ok=%v err=%v", got, ok, err)
	}

	if err := s.Set(id, "openai", "gpt-5.6"); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := s.Get(id); got.MaxTokens != 600 || got.Model != "gpt-5.6" {
		t.Errorf("setting the model dropped the cap: %+v", got)
	}

	if err := s.Set(id, "", ""); err != nil {
		t.Fatal(err)
	}
	if got, ok, _ := s.Get(id); !ok || got.MaxTokens != 600 || got.Model != "" {
		t.Errorf("clearing the model dropped the cap: %+v ok=%v", got, ok)
	}

	if err := s.Set(id, "openai", "gpt-5.6"); err != nil {
		t.Fatal(err)
	}
	if err := s.SetMaxTokens(id, 0); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := s.Get(id); got.MaxTokens != 0 || got.Model != "gpt-5.6" {
		t.Errorf("clearing the cap dropped the model: %+v", got)
	}

	// Both cleared: the file goes, and the card reads as unset.
	if err := s.Set(id, "", ""); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := s.Get(id); ok {
		t.Error("a card with neither a model nor a cap should read as unset")
	}

	if err := s.SetMaxTokens(id, -1); err == nil {
		t.Error("a negative cap should be refused")
	}
}

// The model, the cap and the persona share one file, so the setters must not
// race: an unserialized pair can each read the old doc, and the later write
// restores the field the other one changed.
func TestCardModelStoreSettersDoNotLoseEachOther(t *testing.T) {
	t.Setenv("TERVA_HOME", testsupport.TempDir(t))
	const id = "alice-abc123"
	for i := 1; i <= 50; i++ {
		var wg sync.WaitGroup
		wg.Add(4)
		go func() {
			defer wg.Done()
			if err := NewCardModelStore().Set(id, "openai", "gpt-x"); err != nil {
				t.Error(err)
			}
		}()
		go func() {
			defer wg.Done()
			if err := NewCardModelStore().SetMaxTokens(id, 600); err != nil {
				t.Error(err)
			}
		}()
		go func() {
			defer wg.Done()
			if err := NewCardModelStore().SetUserPersona(id, "kira"); err != nil {
				t.Error(err)
			}
		}()
		go func() {
			defer wg.Done()
			if err := NewCardModelStore().SetSuggestModel(id, "zai", "glm-x"); err != nil {
				t.Error(err)
			}
		}()
		wg.Wait()
		got, _, err := NewCardModelStore().Get(id)
		if err != nil || got.Model != "gpt-x" || got.MaxTokens != 600 || got.UserPersona != "kira" || got.SuggestModel != "glm-x" {
			t.Fatalf("round %d lost a field: %+v err=%v", i, got, err)
		}
		if err := NewCardModelStore().Delete(id); err != nil {
			t.Fatal(err)
		}
	}
}
