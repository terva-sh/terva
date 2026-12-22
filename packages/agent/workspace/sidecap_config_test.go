package workspace

import (
	"context"
	"testing"

	"terva.sh/terva/packages/agent/build"
	"terva.sh/terva/packages/agent/config"
	"terva.sh/terva/packages/agent/ctrlproto"
	"terva.sh/terva/packages/testsupport"
)

// capHome isolates the user config and the card-models store.
func capHome(t *testing.T) {
	t.Helper()
	t.Setenv("TERVA_HOME", testsupport.TempDir(t))
}

func setStageDefault(t *testing.T, key string, n int) {
	t.Helper()
	if err := config.MutateConfig(func(c *config.Config) { config.SetStageOutputCap(c, key, n) }); err != nil {
		t.Fatal(err)
	}
}

func setCardCap(t *testing.T, card string, n int) {
	t.Helper()
	if err := build.NewCardModelStore().SetMaxTokens(card, n); err != nil {
		t.Fatal(err)
	}
}

// The rungs, highest first: the card's cap for a tool that writes that card's
// line, then the Stage default, then the built-in value.
func TestAnswerRoomRungs(t *testing.T) {
	capHome(t)
	const card = "elira-abc123"

	if n, src := answerRoom(toolVoice, card); n != toolVoice.answer || src != ctrlproto.CapSourceBuiltin {
		t.Errorf("nothing set: got %d from %s, want the built-in %d", n, src, toolVoice.answer)
	}
	setStageDefault(t, config.StageCapVoice, 2400)
	if n, src := answerRoom(toolVoice, card); n != 2400 || src != ctrlproto.CapSourceStage {
		t.Errorf("stage default: got %d from %s, want 2400 from stage", n, src)
	}
	setCardCap(t, card, 600)
	if n, src := answerRoom(toolVoice, card); n != 600 || src != ctrlproto.CapSourceCard {
		t.Errorf("card cap: got %d from %s, want 600 from card", n, src)
	}
	// A tool that writes no character's line never reads a card cap.
	setStageDefault(t, config.StageCapDoctor, 16000)
	if n, src := answerRoom(toolDoctor, card); n != 16000 || src != ctrlproto.CapSourceStage {
		t.Errorf("doctor: got %d from %s; a card's line length must not reach the doctors", n, src)
	}
	// The router's room is fixed.
	if n, _ := answerRoom(toolRoute, card); n != toolRoute.answer {
		t.Errorf("router room = %d, want the fixed %d", n, toolRoute.answer)
	}
}

// The configured number is answer room: a tool that thinks still gets its
// reasoning budget on top.
func TestStageDefaultReachesTheRequest(t *testing.T) {
	capHome(t)
	setStageDefault(t, config.StageCapNextScene, 6000)
	cl := &scriptedClient{replies: []string{`{"title":"T","summary":"S","opening":"O"}`}}
	s := thinkerSession(t, cl)
	if _, err := proposeNextScene(context.Background(), s, ctrlproto.NextSceneParams{}); err != nil {
		t.Fatalf("proposeNextScene: %v", err)
	}
	assertRoomy(t, "next scene", onlyRequest(t, cl), 6000, "high")
}

func TestCardCapReachesTheVoicedLine(t *testing.T) {
	capHome(t)
	setStageDefault(t, config.StageCapVoice, 2400)
	setCardCap(t, "elira-ref", 600)
	cl := &scriptedClient{replies: []string{`*She turns.*`}}
	s := thinkerSession(t, cl)
	if err := s.voiceLine(context.Background(), speakerPick{name: "Elira", ref: "elira-ref"}, ""); err != nil {
		t.Fatalf("voiceLine: %v", err)
	}
	assertQuiet(t, "voice", onlyRequest(t, cl), 600)
}

func TestCardCapReachesSuggestOnlyForThatCard(t *testing.T) {
	capHome(t)
	setStageDefault(t, config.StageCapSuggest, 900)
	setCardCap(t, "elira-ref", 600)

	for _, c := range []struct {
		name string
		p    ctrlproto.SuggestParams
		want int
	}{
		{"the player's own line", ctrlproto.SuggestParams{}, 900},
		{"the card's line", ctrlproto.SuggestParams{Target: "actor", TargetName: "Elira", TargetCard: "elira-ref"}, 600},
		{"a typed walk-on", ctrlproto.SuggestParams{Target: "actor", TargetName: "Guard"}, 900},
	} {
		t.Run(c.name, func(t *testing.T) {
			cl := &scriptedClient{replies: []string{"a line"}}
			s := thinkerSession(t, cl)
			s.ws.sessions = map[string]*wsSession{s.id: s}
			if _, err := s.ws.SuggestReply(context.Background(), s.id, c.p); err != nil {
				t.Fatalf("SuggestReply: %v", err)
			}
			assertQuiet(t, "suggest", onlyRequest(t, cl), c.want)
		})
	}
}

// Your own line has its own setting. Unset, it inherits the Suggest default,
// and no card's line length reaches it (TKT-01MABJ1WN69TEFW9M2KZXM7VYM).
func TestSuggestYourLineRungs(t *testing.T) {
	capHome(t)
	setCardCap(t, "elira-ref", 5000)

	if n, src := answerRoom(toolSuggestUser, ""); n != 1200 || src != ctrlproto.CapSourceBuiltin {
		t.Errorf("nothing set: got %d from %s, want the built-in 1200", n, src)
	}
	setStageDefault(t, config.StageCapSuggest, 900)
	if n, src := answerRoom(toolSuggestUser, ""); n != 900 || src != ctrlproto.CapSourceStage {
		t.Errorf("unset: got %d from %s, want the inherited 900", n, src)
	}
	setStageDefault(t, config.StageCapSuggestUser, 3000)
	if n, _ := answerRoom(toolSuggestUser, ""); n != 3000 {
		t.Errorf("set: got %d, want 3000", n)
	}

	for _, c := range []struct {
		name string
		p    ctrlproto.SuggestParams
		want int
	}{
		{"the player's own line", ctrlproto.SuggestParams{}, 3000},
		{"the player's line, named", ctrlproto.SuggestParams{Target: "user"}, 3000},
		{"the card's line", ctrlproto.SuggestParams{Target: "actor", TargetName: "Elira", TargetCard: "elira-ref"}, 5000},
		{"the narrator", ctrlproto.SuggestParams{Target: "narrator"}, 900},
	} {
		t.Run(c.name, func(t *testing.T) {
			cl := &scriptedClient{replies: []string{"a line"}}
			s := thinkerSession(t, cl)
			s.ws.sessions = map[string]*wsSession{s.id: s}
			if _, err := s.ws.SuggestReply(context.Background(), s.id, c.p); err != nil {
				t.Fatalf("SuggestReply: %v", err)
			}
			assertQuiet(t, "suggest", onlyRequest(t, cl), c.want)
		})
	}
}

// The You tab reads and writes the same value as the settings item.
func TestUserLineLengthSet(t *testing.T) {
	capHome(t)
	w := &Workspace{ctx: context.Background(), diag: func(string) {}, sessions: map[string]*wsSession{}}
	ctx := context.Background()
	list := func() ctrlproto.UserPersonasListResult {
		t.Helper()
		res, err := w.UserPersonasList(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return res
	}

	if res := list(); res.LineLength != 0 || res.LineLengthInherited != 1200 {
		t.Errorf("fresh: %+v", res)
	}
	setStageDefault(t, config.StageCapSuggest, 900)
	if res := list(); res.LineLength != 0 || res.LineLengthInherited != 900 {
		t.Errorf("inheriting Suggest: %+v", res)
	}
	if err := w.UserLineLengthSet(ctx, ctrlproto.UserLineLengthSetParams{MaxTokens: 3000}); err != nil {
		t.Fatal(err)
	}
	if res := list(); res.LineLength != 3000 || res.LineLengthInherited != 900 {
		t.Errorf("after set: %+v", res)
	}
	if got := config.StageOutputCap(config.StageCapSuggestUser); got != 3000 {
		t.Errorf("config reads %d, want 3000", got)
	}
	for _, bad := range []int{-1, 10, config.MaxStageOutputCap + 1} {
		if err := w.UserLineLengthSet(ctx, ctrlproto.UserLineLengthSetParams{MaxTokens: bad}); err == nil || wireCode(t, err) != ctrlproto.CodeBadRequest {
			t.Errorf("a cap of %d: err = %v, want bad_request", bad, err)
		}
	}
	if err := w.UserLineLengthSet(ctx, ctrlproto.UserLineLengthSetParams{}); err != nil {
		t.Fatal(err)
	}
	if res := list(); res.LineLength != 0 {
		t.Errorf("after clear: %+v", res)
	}
}

func TestCardMaxTokensSetAndDefaultFor(t *testing.T) {
	capHome(t)
	w := &Workspace{ctx: context.Background(), diag: func(string) {}, sessions: map[string]*wsSession{}}
	ctx := context.Background()

	res, err := w.ModelDefaultFor(ctx, ctrlproto.DefaultForParams{Card: "elira-abc123"})
	if err != nil || res.MaxTokens != toolVoice.answer || res.MaxTokensSource != ctrlproto.CapSourceBuiltin {
		t.Fatalf("inherited: %+v err=%v", res, err)
	}
	if err := w.CardMaxTokensSet(ctx, ctrlproto.CardMaxTokensSetParams{Card: "elira-abc123", MaxTokens: 700}); err != nil {
		t.Fatal(err)
	}
	if res, _ := w.ModelDefaultFor(ctx, ctrlproto.DefaultForParams{Card: "elira-abc123"}); res.MaxTokens != 700 || res.MaxTokensSource != ctrlproto.CapSourceCard {
		t.Errorf("after set: %+v", res)
	}
	// A file that holds only a cap is not a model of the card's own: the model
	// still inherits from the workspace.
	if res, _ := w.ModelDefaultFor(ctx, ctrlproto.DefaultForParams{Card: "elira-abc123"}); res.Source != ctrlproto.DefaultSourceWorkspace {
		t.Errorf("a cap-only card claimed the model rung: %+v", res)
	}
	for _, bad := range []int{-1, 10, config.MaxStageOutputCap + 1} {
		if err := w.CardMaxTokensSet(ctx, ctrlproto.CardMaxTokensSetParams{Card: "elira-abc123", MaxTokens: bad}); err == nil {
			t.Errorf("a cap of %d was stored", bad)
		}
	}
	if err := w.CardMaxTokensSet(ctx, ctrlproto.CardMaxTokensSetParams{Card: "elira-abc123"}); err != nil {
		t.Fatal(err)
	}
	if res, _ := w.ModelDefaultFor(ctx, ctrlproto.DefaultForParams{Card: "elira-abc123"}); res.MaxTokensSource != ctrlproto.CapSourceBuiltin {
		t.Errorf("after clear: %+v", res)
	}
	// No card asked about: no cap in the answer.
	if res, _ := w.ModelDefaultFor(ctx, ctrlproto.DefaultForParams{}); res.MaxTokens != 0 || res.MaxTokensSource != "" {
		t.Errorf("no card: %+v", res)
	}
}

func TestStageCapSettingsRoundTrip(t *testing.T) {
	capHome(t)
	var item *ctrlproto.SettingItem
	find := func() {
		item = nil
		for _, it := range stageCapSettingItems() {
			if it.Key == stageCapPrefix+config.StageCapDoctor {
				it := it
				item = &it
			}
		}
		if item == nil {
			t.Fatal("no doctor item in the Stage group")
		}
	}
	find()
	if item.Value != "0" || item.Group != "stage" || item.Type != "enum" {
		t.Errorf("fresh item: %+v", item)
	}
	if handled, err := setStageCap(stageCapPrefix+config.StageCapDoctor, "16000"); !handled || err != nil {
		t.Fatalf("set: handled=%v err=%v", handled, err)
	}
	if got := config.StageOutputCap(config.StageCapDoctor); got != 16000 {
		t.Errorf("config reads %d, want 16000", got)
	}
	find()
	if item.Value != "16000" {
		t.Errorf("item value = %q, want 16000", item.Value)
	}
	if _, err := setStageCap(stageCapPrefix+config.StageCapDoctor, "5"); err == nil {
		t.Error("an out-of-range cap was accepted")
	}
	if _, err := setStageCap(stageCapPrefix+"title", "100"); err == nil {
		t.Error("an unknown tool was accepted")
	}
	// The "0" row of an inheriting item names what it inherits now.
	found := false
	for _, it := range stageCapSettingItems() {
		if it.Key == stageCapPrefix+config.StageCapSuggestUser {
			found = true
			if got := it.Options[0].Label; got != "1200 (same as Suggest a reply: length)" {
				t.Errorf("suggest_user default row = %q", got)
			}
		}
	}
	if !found {
		t.Error("no suggest_user item in the Stage group")
	}
	if handled, _ := setStageCap("theme", "dark"); handled {
		t.Error("a key outside the group was claimed")
	}
}
