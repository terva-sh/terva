package workspace

import (
	"context"
	"strings"
	"testing"

	"terva.sh/terva/packages/agent/card"
	"terva.sh/terva/packages/agent/ctrlproto"
	"terva.sh/terva/packages/agent/modelreg"
	"terva.sh/terva/packages/provider"
	"terva.sh/terva/packages/testsupport"
)

// thinkerModel is a model that reasons at "high" unless told otherwise, the
// shape that spent Suggest's whole cap on thinking (TKT-01MAAQ1TVS1).
const thinkerModel = "thinker"

func seedThinker(t *testing.T) provider.Model {
	t.Helper()
	modelreg.ResetCatalogLayers()
	t.Cleanup(modelreg.ResetCatalogLayers)
	m := provider.Model{
		Provider: "scripted-fake", ID: thinkerModel, ContextWindow: 200000,
		MaxOutput: 64000, Reasoning: true, DefaultReasoning: "high",
	}
	modelreg.SetLiveModels([]provider.Model{m})
	return m
}

// thinkerSession is a chat World session running on thinkerModel, with the
// agent's own reasoning left unset so the model default decides.
func thinkerSession(t *testing.T, cl *scriptedClient) *wsSession {
	t.Helper()
	seedThinker(t)
	s := worldTestSession(t, cl, map[string]string{"Elira": "elira-ref"})
	s.provider, s.model = "scripted-fake", thinkerModel
	s.agent.SetMessages([]provider.Message{
		{Role: provider.RoleUser, Content: []provider.Content{provider.TextBlock{Text: "I bank the fire."}}},
		{Role: provider.RoleAssistant, Content: []provider.Content{provider.TextBlock{Text: "Elira bolts the door."}}},
	})
	return s
}

func onlyRequest(t *testing.T, cl *scriptedClient) provider.Request {
	t.Helper()
	reqs := cl.requests()
	if len(reqs) != 1 {
		t.Fatalf("want exactly one model call, got %d", len(reqs))
	}
	return reqs[0]
}

// assertQuiet: reasoning is sent OFF explicitly, so the model's default cannot
// apply, and the cap is the answer room alone.
func assertQuiet(t *testing.T, what string, req provider.Request, answer int) {
	t.Helper()
	if !req.ReasoningSet || req.Reasoning != "" {
		t.Errorf("%s sent reasoning %q (set=%v); want it off explicitly, or the model's default thinks inside the cap", what, req.Reasoning, req.ReasoningSet)
	}
	if req.MaxTokens != answer {
		t.Errorf("%s cap = %d, want %d", what, req.MaxTokens, answer)
	}
}

// assertRoomy: reasoning stays as the caller had it, and the cap carries the
// effective level's budget on top of the answer room.
func assertRoomy(t *testing.T, what string, req provider.Request, answer int, level string) {
	t.Helper()
	want := answer + provider.ReasoningBudget(level)
	if req.MaxTokens != want {
		t.Errorf("%s cap = %d, want %d (answer %d + the %s budget); a cap with no room for thinking returns a cut or empty reply", what, req.MaxTokens, want, answer, level)
	}
}

func TestSideBudgetFor(t *testing.T) {
	thinker := provider.Model{Reasoning: true, DefaultReasoning: "high", MaxOutput: 64000}
	plain := provider.Model{MaxOutput: 64000}
	cases := []struct {
		name      string
		tool      writingTool
		level     string
		set       bool
		m         provider.Model
		wantLevel string
		wantSet   bool
		wantCap   int
	}{
		{"quiet tool turns reasoning off on a thinker", toolSuggest, "high", true, thinker, "", true, 1200},
		{"quiet tool turns reasoning off with nothing set", toolVoice, "", false, thinker, "", true, 1200},
		{"thinking tool adds the model default's budget", toolDoctor, "", false, thinker, "", false, 8000 + 16384},
		{"thinking tool adds the session level's budget", toolNextScene, "medium", true, thinker, "medium", true, 4000 + 8192},
		{"an explicit off adds nothing", toolRealize, "", true, thinker, "", true, 12000},
		{"a model that does not reason adds nothing", toolDoctor, "high", true, plain, "high", true, 8000},
		{"the sum is clamped to MaxOutput", toolRealize, "max", true, provider.Model{Reasoning: true, MaxOutput: 20000}, "max", true, 20000},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			b := sideBudgetFor(c.tool, c.level, c.set, c.m)
			if b.Reasoning != c.wantLevel || b.ReasoningSet != c.wantSet || b.MaxTokens != c.wantCap {
				t.Errorf("got %+v, want level %q set %v cap %d", b, c.wantLevel, c.wantSet, c.wantCap)
			}
		})
	}
}

func TestSuggestSendsReasoningOff(t *testing.T) {
	capHome(t)
	cl := &scriptedClient{replies: []string{"I reach for the lamp."}}
	s := thinkerSession(t, cl)
	s.ws.sessions = map[string]*wsSession{s.id: s}

	res, err := s.ws.SuggestReply(context.Background(), s.id, ctrlproto.SuggestParams{})
	if err != nil {
		t.Fatalf("SuggestReply: %v", err)
	}
	if res.Truncated {
		t.Error("a reply that ended normally was marked cut off")
	}
	assertQuiet(t, "suggest", onlyRequest(t, cl), toolSuggest.answer)
}

func TestSuggestMarksACutDraft(t *testing.T) {
	capHome(t)
	cl := &scriptedClient{replies: []string{"I reach for the"}, stop: provider.StopLength}
	s := thinkerSession(t, cl)
	s.ws.sessions = map[string]*wsSession{s.id: s}

	res, err := s.ws.SuggestReply(context.Background(), s.id, ctrlproto.SuggestParams{})
	if err != nil {
		t.Fatalf("SuggestReply: %v", err)
	}
	if !res.Truncated {
		t.Error("a draft that stopped at the cap reached the client as finished")
	}
}

func TestRouterAndVoiceSendReasoningOff(t *testing.T) {
	capHome(t)
	cl := &scriptedClient{replies: []string{"Elira", `*She turns.* "You came back."`}}
	s := thinkerSession(t, cl)

	pick := s.pickSpeaker(context.Background(), "I open the door.")
	if err := s.voiceLine(context.Background(), pick, "I open the door."); err != nil {
		t.Fatalf("voiceLine: %v", err)
	}
	reqs := cl.requests()
	if len(reqs) != 2 {
		t.Fatalf("want router + voice = 2 calls, got %d", len(reqs))
	}
	assertQuiet(t, "router", reqs[0], toolRoute.answer)
	assertQuiet(t, "voice", reqs[1], toolVoice.answer)
}

func TestVoiceWarnsOnACutLine(t *testing.T) {
	capHome(t)
	cl := &scriptedClient{replies: []string{`*She turns.* "You came`}, stop: provider.StopLength}
	s := thinkerSession(t, cl)
	sub := s.hub.add(nil, true)

	if err := s.voiceLine(context.Background(), speakerPick{name: "Elira", ref: "elira-ref"}, ""); err != nil {
		t.Fatalf("voiceLine: %v", err)
	}
	for {
		select {
		case ev := <-sub:
			if ev.Type == ctrlproto.EventNotice && ev.Notice != nil && strings.Contains(ev.Notice.Text, "cut off") {
				return
			}
		default:
			t.Fatal("a voiced line that stopped at the cap raised no notice")
		}
	}
}

func TestThinkingToolsMakeRoomForReasoning(t *testing.T) {
	t.Run("next scene", func(t *testing.T) {
		capHome(t)
		cl := &scriptedClient{replies: []string{`{"title":"T","summary":"S","opening":"O"}`}}
		s := thinkerSession(t, cl)
		if _, err := proposeNextScene(context.Background(), s, ctrlproto.NextSceneParams{}); err != nil {
			t.Fatalf("proposeNextScene: %v", err)
		}
		assertRoomy(t, "next scene", onlyRequest(t, cl), toolNextScene.answer, "high")
	})
	t.Run("realize", func(t *testing.T) {
		capHome(t)
		cl := &scriptedClient{replies: []string{realizeReply}}
		s := thinkerSession(t, cl)
		if _, err := proposeRealize(context.Background(), s, ctrlproto.RealizeParams{}); err != nil {
			t.Fatalf("proposeRealize: %v", err)
		}
		assertRoomy(t, "realize", onlyRequest(t, cl), toolRealize.answer, "high")
	})
	t.Run("session doctor", func(t *testing.T) {
		capHome(t)
		cl := &scriptedClient{replies: []string{`{"note":"","proposals":[]}`}}
		s := thinkerSession(t, cl)
		if _, err := sessionsDoctor(context.Background(), s, ctrlproto.SessionDoctorParams{}); err != nil {
			t.Fatalf("sessionsDoctor: %v", err)
		}
		assertRoomy(t, "session doctor", onlyRequest(t, cl), toolDoctor.answer, "high")
	})
	t.Run("card doctor in editor mode follows the session level", func(t *testing.T) {
		capHome(t)
		cl := &scriptedClient{replies: []string{`{"note":"ok","proposals":[]}`}}
		s := thinkerSession(t, cl)
		s.agent.SetReasoning("low")
		if _, err := cardsDoctor(context.Background(), s.ws, s, card.Card{Name: "Elira"}, ctrlproto.DoctorParams{}); err != nil {
			t.Fatalf("cardsDoctor: %v", err)
		}
		req := onlyRequest(t, cl)
		if req.Reasoning != "low" || !req.ReasoningSet {
			t.Errorf("editor doctor sent reasoning %q (set=%v), want the session's low", req.Reasoning, req.ReasoningSet)
		}
		assertRoomy(t, "card doctor", req, toolDoctor.answer, "low")
	})
	t.Run("card doctor in the Library has no session", func(t *testing.T) {
		capHome(t)
		seedThinker(t)
		cl := &scriptedClient{replies: []string{`{"note":"ok","proposals":[]}`}}
		if _, err := doctorRun(context.Background(), cl, thinkerModel, "sys", "user", map[string]string{}, nil); err != nil {
			t.Fatalf("doctorRun: %v", err)
		}
		assertRoomy(t, "library doctor", onlyRequest(t, cl), toolDoctor.answer, "high")
	})
	t.Run("world doctor", func(t *testing.T) {
		t.Setenv("TERVA_HOME", testsupport.TempDir(t))
		kobeni := storeCard(t, "Kobeni", "a nervous devil hunter", "anxious")
		w, doc := worldDoctorFixture(t, map[string]string{"Kobeni": kobeni})
		seedThinker(t)
		cl := &scriptedClient{replies: []string{`{"note":"ok","card_proposals":[],"world_proposals":[]}`}}
		if _, err := w.worldsDoctor(context.Background(), cl, thinkerModel, doc, ctrlproto.WorldDoctorParams{ID: doc.ID}); err != nil {
			t.Fatalf("worldsDoctor: %v", err)
		}
		assertRoomy(t, "world doctor", onlyRequest(t, cl), toolDoctor.answer, "high")
	})
}

// A JSON tool whose reply stopped at the cap says so, instead of a parse error
// that sends the author looking at the model's output.
func TestThinkingToolsRefuseACutReply(t *testing.T) {
	capHome(t)
	cl := &scriptedClient{replies: []string{`{"title":"The North`}, stop: provider.StopLength}
	s := thinkerSession(t, cl)
	_, err := proposeNextScene(context.Background(), s, ctrlproto.NextSceneParams{})
	if err == nil || !strings.Contains(err.Error(), "output limit") {
		t.Fatalf("err = %v, want the output-limit refusal", err)
	}
}

func TestTitleSendsReasoningOff(t *testing.T) {
	capHome(t)
	seedThinker(t)
	cl := &scriptedClient{replies: []string{"The Cold Shop"}}
	if got := generateTitle(context.Background(), cl, thinkerModel, "seed", nil); got == "" {
		t.Fatal("no title")
	}
	assertQuiet(t, "title", onlyRequest(t, cl), toolTitle.answer)
}
