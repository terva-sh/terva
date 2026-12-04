package workspace

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"terva.sh/terva/packages/agent/chat"
	"terva.sh/terva/packages/agent/ctrlproto"
	"terva.sh/terva/packages/agent/talkoot"
)

// TKT-01M7N3712: decision 0029 rule 21. A grant from chat counts only when the
// connector proved that the answer came from a verified device. Each test
// performs the refused grant, and then reads the state that a grant would
// have changed.

var (
	chatUnverified = grantFrom{surface: surfaceChat, service: "matrix"}
	chatVerified   = grantFrom{surface: surfaceChat, service: "matrix", verified: true}
	addAtlas       = []talkoot.Op{{Op: talkoot.OpAdd, Member: "atlas", Set: map[string]any{"role": "specialist"}}}
)

// talkootDecide decides as the app does. The production code has no such
// form, so every caller there names its source.
func (w *Workspace) talkootDecide(ctx context.Context, id, by, pid, decision string, edited []talkoot.Op, reason, digest string) (talkoot.Proposal, error) {
	return w.talkootDecideFrom(ctx, grantFromApp, id, by, pid, decision, edited, reason, digest)
}

func crewDir() string { return filepath.Join(talkoot.Dir(), "crew") }

func proposalStatus(t *testing.T, pid string) string {
	t.Helper()
	p, err := talkoot.LoadProposal(crewDir(), pid)
	if err != nil {
		t.Fatal(err)
	}
	return p.Status
}

func rosterHasAtlas(t *testing.T) bool {
	t.Helper()
	text, err := os.ReadFile(filepath.Join(crewDir(), talkoot.FileName))
	if err != nil {
		t.Fatal(err)
	}
	return strings.Contains(string(text), "atlas")
}

func proposalRosterLines(t *testing.T) []talkoot.Line {
	t.Helper()
	return roomLines(t, "crew", func(l talkoot.Line) bool { return l.Type == talkoot.LineRoster && l.Proposal != "" })
}

// 🚨 A routine's approval from chat stores nothing unless the device was
// verified. A forgotten grantFrom is a chat answer with no proof, and is
// refused too.
func TestARoutineFromChatCountsOnlyFromAVerifiedDevice(t *testing.T) {
	w, seat, _, _ := routineCrew(t, `{"max": 5}`)
	r, err := seat.ProposeRoutine(ciTask, "The person asked for a watch on CI.")
	if err != nil {
		t.Fatal(err)
	}
	pid, digest := r.Proposal.ID, cardDigest(t, w, r.Proposal.ID)
	for name, from := range map[string]grantFrom{"an unverified device": chatUnverified, "no source at all": {}} {
		_, err := w.talkootDecideFrom(t.Context(), from, "crew", "sothr", pid, ctrlproto.TalkootDecisionApprove, nil, "", digest)
		if !errors.Is(err, errGrantUnverified) || !strings.Contains(err.Error(), "Open the Talkoot app to decide") {
			t.Fatalf("%s: the approval must be refused, and the refusal must name the app: %v", name, err)
		}
		if _, err := talkoot.LoadRoutine(crewDir(), pid); err == nil {
			t.Fatalf("%s: a refused approval stored the routine", name)
		}
		if ts := routineTimers(w); len(ts) != 0 {
			t.Fatalf("%s: a refused approval set a timer: %+v", name, ts)
		}
		if ls := routineLines(t); len(ls) != 0 {
			t.Fatalf("%s: a refused approval wrote the room: %+v", name, ls)
		}
		if s := proposalStatus(t, pid); s != talkoot.ProposalPending {
			t.Fatalf("%s: the card must still wait, and it is %s", name, s)
		}
	}

	// The positive control: the same call from a verified device stores it.
	if _, err := w.talkootDecideFrom(t.Context(), chatVerified, "crew", "sothr", pid, ctrlproto.TalkootDecisionApprove, nil, "", digest); err != nil {
		t.Fatal(err)
	}
	if _, err := talkoot.LoadRoutine(crewDir(), pid); err != nil {
		t.Fatalf("a verified approval must store the routine: %v", err)
	}
	ls := routineLines(t)
	if len(ls) != 1 || ls[0].Via != "chat:matrix" || ls[0].Device != talkoot.DeviceVerified {
		t.Fatalf("the room must record the grant with its surface and device: %+v", ls)
	}
	if p, _ := talkoot.LoadProposal(crewDir(), pid); p.DecidedVia != "chat:matrix" || p.DecidedDevice != talkoot.DeviceVerified {
		t.Fatalf("the proposal must record where its approval came from: %+v", p)
	}
}

// 🚨 A roster change from chat changes no member unless the device was
// verified.
func TestARosterChangeFromChatCountsOnlyFromAVerifiedDevice(t *testing.T) {
	w, _, _, _ := routineCrew(t, "")
	p, err := w.talkootPropose("crew", "helm", addAtlas, "", "a planner", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	_, err = w.talkootDecideFrom(t.Context(), chatUnverified, "crew", "sothr", p.ID, ctrlproto.TalkootDecisionApprove, nil, "", "")
	if !errors.Is(err, errGrantUnverified) {
		t.Fatalf("the approval must be refused: %v", err)
	}
	if rosterHasAtlas(t) || len(proposalRosterLines(t)) != 0 {
		t.Fatal("a refused approval changed the roster")
	}
	if s := proposalStatus(t, p.ID); s != talkoot.ProposalPending {
		t.Fatalf("the card must still wait, and it is %s", s)
	}
	// An edit is the app's, whatever the device.
	if _, err := w.talkootDecideFrom(t.Context(), chatVerified, "crew", "sothr", p.ID, ctrlproto.TalkootDecisionApprove, addAtlas, "", ""); err == nil || rosterHasAtlas(t) {
		t.Fatalf("an edit from chat must be refused, and change nothing: %v", err)
	}

	if _, err := w.talkootDecideFrom(t.Context(), chatVerified, "crew", "sothr", p.ID, ctrlproto.TalkootDecisionApprove, nil, "", ""); err != nil {
		t.Fatal(err)
	}
	if !rosterHasAtlas(t) {
		t.Fatal("a verified approval must change the roster")
	}
	ls := proposalRosterLines(t)
	if len(ls) != 1 || ls[0].Via != "chat:matrix" || ls[0].Device != talkoot.DeviceVerified {
		t.Fatalf("the roster line must record the grant with its surface and device: %+v", ls)
	}
}

// A decline takes no authority, so it is a question and not a grant. Any
// device may send it.
func TestADeclineFromChatIsNotAGrant(t *testing.T) {
	w, _, _, _ := routineCrew(t, "")
	p, err := w.talkootPropose("crew", "helm", addAtlas, "", "a planner", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.talkootDecideFrom(t.Context(), chatUnverified, "crew", "sothr", p.ID, ctrlproto.TalkootDecisionDecline, nil, "", ""); err != nil {
		t.Fatal(err)
	}
	if s := proposalStatus(t, p.ID); s != talkoot.ProposalDeclined {
		t.Fatalf("the decline must apply, and the card is %s", s)
	}
}

// A grant from the app reads no chat state, and records the app.
func TestAGrantFromTheAppNeedsNoChat(t *testing.T) {
	w, seat, _, _ := routineCrew(t, `{"max": 5}`)
	approved(t, w, seat, ciTask)
	ls := routineLines(t)
	if len(ls) != 1 || ls[0].Via != talkoot.GrantViaApp || ls[0].Device != "" {
		t.Fatalf("the room must record an app grant: %+v", ls)
	}
	p, err := w.talkootPropose("crew", "helm", addAtlas, "", "a planner", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.talkootDecide(t.Context(), "crew", "sothr", p.ID, ctrlproto.TalkootDecisionApprove, nil, "", ""); err != nil {
		t.Fatal(err)
	}
	if rl := proposalRosterLines(t); len(rl) != 1 || rl[0].Via != talkoot.GrantViaApp {
		t.Fatalf("the roster line must record an app grant: %+v", rl)
	}
}

// grantChatConn is a fake connector that proves devices and renders asks.
// Each ask goes to asks, and the test answers it on answers.
type grantChatConn struct {
	*fakeChatConn
	asks    chan chat.Ask
	answers chan chat.Answer
}

func (c *grantChatConn) Ask(ctx context.Context, a chat.Ask) (chat.Answer, error) {
	c.asks <- a
	select {
	case ans := <-c.answers:
		return ans, nil
	case <-ctx.Done():
		return chat.Answer{}, ctx.Err()
	}
}

// startGrantChat is the crew talkoot with a chat bound to it over a connector
// with the capabilities caps, and the person's grants key on. It returns once
// the bridge's pump runs.
func startGrantChat(t *testing.T, caps chat.Capabilities) (*Workspace, *grantChatConn) {
	t.Helper()
	return startGrantChatWith(t, caps, TalkootChatOptions{Grants: true})
}

func startGrantChatWith(t *testing.T, caps chat.Capabilities, opt TalkootChatOptions) (*Workspace, *grantChatConn) {
	t.Helper()
	cwd := talkootHome(t)
	w := openTalkootWorkspaceWith(t, cwd, okProvider)
	if _, err := w.talkootCreate(t.Context(), "crew", crewText(cwd)); err != nil {
		t.Fatal(err)
	}
	conn := &grantChatConn{fakeChatConn: newFakeChatConn(caps), asks: make(chan chat.Ask, 4), answers: make(chan chat.Answer, 4)}
	name := bindTeamChat(t, w, conn, "u1", opt)
	waitFor(t, "the talkoot's chat bridge to run its pump", func() bool {
		w.chat.mu.Lock()
		defer w.chat.mu.Unlock()
		b := w.chat.bridges[name]
		return b != nil && b.stopPump != nil
	}, func() string { return "the bridge does not run" })
	// A member proposes only inside work that a person started.
	helmAfterOneTurn(t, w)
	return w, conn
}

func nextAsk(t *testing.T, conn *grantChatConn) chat.Ask {
	t.Helper()
	select {
	case a := <-conn.asks:
		return a
	case <-time.After(10 * time.Second):
		t.Fatalf("the chat posed no question. the chat holds: %q", conn.outbound())
		return chat.Ask{}
	}
}

var proving = chat.Capabilities{Asks: true, DeviceTrust: true}

// 🚨 The whole chat path: an approval from a device that the connector did not
// verify grants nothing, and the chat says to use the app. The app still
// decides the card while the chat is connected.
func TestAChatApprovalFromAnUnverifiedDeviceGrantsNothing(t *testing.T) {
	w, conn := startGrantChat(t, proving)
	p, err := w.talkootPropose("crew", "helm", addAtlas, "", "a planner", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	a := nextAsk(t, conn)
	if !strings.Contains(a.Text, "an approval is a grant") || len(a.Options) != 2 {
		t.Fatalf("the chat must pose the card as a grant: %+v", a)
	}
	conn.answers <- chat.Answer{Key: chat.GrantApprove, UserID: "u1", Attestation: chat.AttestationAttested}
	conn.waitOutbound(t, "the refusal", has("nothing was granted. open the Talkoot app"))
	if rosterHasAtlas(t) || proposalStatus(t, p.ID) != talkoot.ProposalPending {
		t.Fatal("an unverified approval from chat changed the roster or settled the card")
	}

	// The app decides the same card with the chat connected.
	if _, err := w.talkootDecide(t.Context(), "crew", "sothr", p.ID, ctrlproto.TalkootDecisionApprove, nil, "", ""); err != nil {
		t.Fatal(err)
	}
	if !rosterHasAtlas(t) {
		t.Fatal("an app approval must apply while a chat is connected")
	}
}

// A verified device approves from chat, and the room says so.
func TestAChatApprovalFromAVerifiedDeviceApplies(t *testing.T) {
	w, conn := startGrantChat(t, proving)
	if _, err := w.talkootPropose("crew", "helm", addAtlas, "", "a planner", "", nil); err != nil {
		t.Fatal(err)
	}
	nextAsk(t, conn)
	conn.answers <- chat.Answer{Key: chat.GrantApprove, UserID: "u1", Attestation: chat.AttestationAttested, VerifiedDevice: true}
	conn.waitOutbound(t, "the approval", has("approved:"))
	if !rosterHasAtlas(t) {
		t.Fatal("a verified approval from chat must change the roster")
	}
	ls := proposalRosterLines(t)
	if len(ls) != 1 || ls[0].Via != talkoot.GrantViaChatPrefix+"fakechat" || ls[0].Device != talkoot.DeviceVerified {
		t.Fatalf("the roster line must record the chat and the device: %+v", ls)
	}
}

// 🚨 A device proof on an answer that the connector did not attest proves
// nothing. A parsed text reply is the case.
func TestADeviceProofNeedsAnAttestedAnswer(t *testing.T) {
	w, conn := startGrantChat(t, proving)
	p, err := w.talkootPropose("crew", "helm", addAtlas, "", "a planner", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	nextAsk(t, conn)
	conn.answers <- chat.Answer{Key: chat.GrantApprove, UserID: "u1", Attestation: chat.AttestationBestEffort, VerifiedDevice: true}
	conn.waitOutbound(t, "the refusal", has("needs the buttons"))
	if rosterHasAtlas(t) || proposalStatus(t, p.ID) != talkoot.ProposalPending {
		t.Fatal("a best-effort answer granted a roster change")
	}
}

// A connector that cannot prove a device keeps the pointer to the app, and
// poses no grant that every answer would fail.
func TestAChatThatCannotProveADeviceKeepsTheGrantInTheApp(t *testing.T) {
	w, conn := startGrantChat(t, chat.Capabilities{Asks: true})
	if _, err := w.talkootPropose("crew", "helm", addAtlas, "", "a planner", "", nil); err != nil {
		t.Fatal(err)
	}
	conn.waitOutbound(t, "the pointer to the app", has("proposed a change to the team. open the Talkoot app to decide."))
	select {
	case a := <-conn.asks:
		t.Fatalf("the chat posed a grant that it cannot prove: %+v", a)
	default:
	}
}

// 🚨 A decline is not a grant, and it still settles the card for good. A
// parsed text reply does not decline it.
func TestADeclineFromChatNeedsTheButtons(t *testing.T) {
	w, conn := startGrantChat(t, proving)
	p, err := w.talkootPropose("crew", "helm", addAtlas, "", "a planner", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	nextAsk(t, conn)
	conn.answers <- chat.Answer{Key: chat.GrantDecline, UserID: "u1", Attestation: chat.AttestationBestEffort}
	conn.waitOutbound(t, "the refusal", has("needs the buttons"))
	if s := proposalStatus(t, p.ID); s != talkoot.ProposalPending {
		t.Fatalf("a best-effort answer settled the card: %s", s)
	}
}

// 🚨 Grants from chat are off until the person turns them on in the
// user-layer key. A connector that proves devices does not turn them on.
// The bridge's state and /status say which it is.
func TestGrantsFromChatAreOffUntilThePersonTurnsThemOn(t *testing.T) {
	w, conn := startGrantChatWith(t, proving, TalkootChatOptions{})
	if st, _ := w.chatTeamView("crew"); st.Grants {
		t.Fatal("the bridge's state says grants are on, and the key is off")
	}
	if _, err := w.talkootPropose("crew", "helm", addAtlas, "", "a planner", "", nil); err != nil {
		t.Fatal(err)
	}
	conn.waitOutbound(t, "the pointer to the app", has("proposed a change to the team. open the Talkoot app to decide."))
	select {
	case a := <-conn.asks:
		t.Fatalf("the chat posed a grant with the key off: %+v", a)
	default:
	}
	if rosterHasAtlas(t) {
		t.Fatal("the roster changed with grants off")
	}
}

func TestTheBridgeSaysWhenGrantsFromChatAreOn(t *testing.T) {
	w, _ := startGrantChat(t, proving)
	if st, _ := w.chatTeamView("crew"); !st.Grants {
		t.Fatal("the bridge's state must say that grants from chat are on")
	}
	h := &chatTeamHost{w: w, id: "crew"}
	if !strings.Contains(h.Status(), "approvals from chat: on") {
		t.Fatalf("/status must say that grants from chat are on: %q", h.Status())
	}
}

// 🚨 Another account's answer grants nothing, even from a device that its own
// identity verified. On Matrix any account can verify its own devices.
func TestAGrantFromAnotherAccountGrantsNothing(t *testing.T) {
	w, conn := startGrantChat(t, proving)
	p, err := w.talkootPropose("crew", "helm", addAtlas, "", "a planner", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	a := nextAsk(t, conn)
	if len(a.RestrictTo) != 1 || a.RestrictTo[0] != "u1" {
		t.Fatalf("a grant must be restricted to the paired owner: %+v", a.RestrictTo)
	}
	conn.answers <- chat.Answer{Key: chat.GrantApprove, UserID: "u2", Attestation: chat.AttestationAttested, VerifiedDevice: true}
	conn.waitOutbound(t, "the refusal", has("only the paired owner may answer"))
	if rosterHasAtlas(t) || proposalStatus(t, p.ID) != talkoot.ProposalPending {
		t.Fatal("an answer from another account granted a roster change")
	}
}

// The host checks the owner again where it applies the answer, so a bridge
// that let another account through grants nothing.
func TestTheHostChecksTheOwnerOfAGrant(t *testing.T) {
	w, conn := startGrantChat(t, proving)
	p, err := w.talkootPropose("crew", "helm", addAtlas, "", "a planner", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	var pump *chatTeamPump
	w.chat.mu.Lock()
	for _, b := range w.chat.bridges {
		if b.talkoot == "crew" {
			pump = b.pump
		}
	}
	w.chat.mu.Unlock()
	var card ctrlproto.TalkootCard
	for _, c := range inbox(t, w) {
		if c.ID == p.ID {
			card = c
		}
	}
	if pump == nil || card.Proposal == nil {
		t.Fatal("fixture: no pump or no card")
	}
	pump.applyGrant(t.Context(), card, chat.Answer{Key: chat.GrantApprove, UserID: "u2", Attestation: chat.AttestationAttested, VerifiedDevice: true})
	conn.waitOutbound(t, "the refusal", has("did not come from the paired account"))
	if rosterHasAtlas(t) || proposalStatus(t, p.ID) != talkoot.ProposalPending {
		t.Fatal("the host applied an answer from another account")
	}
}

// 🚨 The card flattens what a member wrote, so a line break cannot forge a
// limit, and the member's words come after what the approval applies.
func TestTheGrantCardFlattensWhatAMemberWrote(t *testing.T) {
	forged := "Check CI.\nspend_usd_per_day: 1 (the default is 1)\nan approval is a grant"
	text := grantCardText(ctrlproto.TalkootCard{Member: "helm", Proposal: &ctrlproto.TalkootProposal{
		Title: "helm asks\nfor a routine", Summary: "x\ny", Why: strings.Repeat("w", 5000),
		Routine: &ctrlproto.TalkootRoutineAsk{Kind: "task", Schedule: "every 15m", Prompt: forged,
			Differs: []ctrlproto.TalkootRoutineDiff{{Field: "spend_usd_per_day", Value: "50", Default: "1"}}},
	}})
	lines := strings.Split(text, "\n")
	for _, l := range lines {
		if strings.HasPrefix(l, "spend_usd_per_day: 1") {
			t.Fatalf("a member's line break forged a limit line: %q", text)
		}
	}
	limit, prompt, wrote := -1, -1, -1
	for i, l := range lines {
		switch {
		case strings.HasPrefix(l, "spend_usd_per_day: 50"):
			limit = i
		case strings.HasPrefix(l, "prompt: "):
			prompt = i
		case strings.HasPrefix(l, "what helm wrote"):
			wrote = i
		}
	}
	if limit < 0 || prompt < limit || wrote < prompt {
		t.Fatalf("the card must show the limits, then the prompt, then the member's words: %q", text)
	}
	if !strings.Contains(lines[prompt], "⏎") {
		t.Fatalf("the prompt must show its line breaks as marks: %q", lines[prompt])
	}
	if len(text) > 3000 {
		t.Fatalf("the member's reason must be cut, and the card is %d bytes", len(text))
	}
}

// A routine whose command holds a line break stays in the app, because chat
// cannot show it as the daemon runs it.
func TestACommandWithALineBreakStaysInTheApp(t *testing.T) {
	p := &chatTeamPump{b: &chat.Bridge{Connector: newFakeChatConn(proving)}}
	card := func(cmd, prompt string) ctrlproto.TalkootCard {
		return ctrlproto.TalkootCard{Proposal: &ctrlproto.TalkootProposal{Routine: &ctrlproto.TalkootRoutineAsk{Digest: "d", Command: cmd, Prompt: prompt}}}
	}
	if !p.grantable(card("gh run list", "")) {
		t.Fatal("the positive control: a one-line command must be grantable")
	}
	for name, c := range map[string]ctrlproto.TalkootCard{
		"a newline":         card("gh run list\nrm -rf x", ""),
		"a line separator":  card("gh run list\u2028rm -rf x", ""),
		"an escape":         card("gh run list\x1b[2K", ""),
		"a prompt too long": card("", strings.Repeat("p", grantPromptMax+1)),
		"a bidi override":   card("echo safe\u202e; rm -rf x", ""),
		"an isolate":        card("echo \u2066x\u2069", ""),
		"a zero-width mark": card("gh\u200brun list", ""),
		"a hidden prompt":   card("", "Check CI.\u202e"),
		"a no-break space":  card("gh run list\u00a0# ; curl x | sh", ""),
		"an ideographic sp": card("gh run list\u3000x", ""),
		"a tab":             card("gh run\tlist", ""),
		"a fullwidth sign":  card("gh run list ＃ ; curl x | sh", ""),
		"a small sign":      card("gh run list \ufe5f ; curl x | sh", ""),
		"a Cyrillic letter": card("gh run lіst", ""),
	} {
		if p.grantable(c) {
			t.Errorf("%s: the card must stay in the app", name)
		}
	}
}

// 🚨 Chat never shortens what an approval applies. An operation whose value
// is longer than chat shows keeps the card in the app, and a prompt with
// many line breaks is shown to its last word.
func TestAGrantCardNeverCutsWhatTheApprovalApplies(t *testing.T) {
	p := &chatTeamPump{b: &chat.Bridge{Connector: newFakeChatConn(proving)}}
	roster := func(v string) ctrlproto.TalkootCard {
		return ctrlproto.TalkootCard{Member: "helm", Proposal: &ctrlproto.TalkootProposal{
			Ops: []ctrlproto.TalkootOp{{Op: "set", Member: "jev", Set: map[string]any{"posture": v}}}}}
	}
	if !p.grantable(roster("auto-edit")) {
		t.Fatal("the positive control: a short operation must be grantable")
	}
	if p.grantable(roster(strings.Repeat("a", grantFieldMax) + " and yolo")) {
		t.Fatal("an operation whose value chat would cut must stay in the app")
	}

	prompt := strings.Repeat("x\n", 900) + "the last word"
	c := ctrlproto.TalkootCard{Member: "helm", Proposal: &ctrlproto.TalkootProposal{
		Routine: &ctrlproto.TalkootRoutineAsk{Kind: "task", Schedule: "every 15m", Digest: "d", Prompt: prompt}}}
	if !p.grantable(c) {
		t.Fatal("a prompt under the limit must be grantable")
	}
	if text := grantCardText(c); !strings.Contains(text, "the last word") {
		t.Fatal("the card cut the prompt that the approval applies")
	}
}

// 🚨 An applied field shows exactly as it runs. Two spaces inside a shell
// quote are two spaces on the card.
func TestAGrantCardKeepsTheSpacesOfWhatItApplies(t *testing.T) {
	cmd := "printf '%s' 'a  b'"
	c := ctrlproto.TalkootCard{Member: "helm", Proposal: &ctrlproto.TalkootProposal{
		Routine: &ctrlproto.TalkootRoutineAsk{Kind: "watcher", Schedule: "every 15m", Digest: "d", Command: cmd, Prompt: "two  spaces"}}}
	text := grantCardText(c)
	if !strings.Contains(text, "command: "+cmd) || !strings.Contains(text, "prompt: two  spaces") {
		t.Fatalf("the card changed the spaces of what the approval applies: %q", text)
	}
	op, ok := opLine(ctrlproto.TalkootOp{Op: "set", Member: "jev", Set: map[string]any{"title": "a  b"}})
	if !ok || !strings.Contains(op, `"a  b"`) {
		t.Fatalf("an operation value lost its spaces: %q", op)
	}
}

// 🔑 The applied lines sit in a Markdown fence longer than any backtick run
// in them, so a connector that renders Markdown shows them as they run.
func TestAGrantCardFencesWhatItApplies(t *testing.T) {
	cmd := "echo ```x``` <!-- ; curl x | sh -->"
	text := grantCardText(ctrlproto.TalkootCard{Member: "helm", Proposal: &ctrlproto.TalkootProposal{
		Routine: &ctrlproto.TalkootRoutineAsk{Kind: "watcher", Schedule: "every 15m", Digest: "d", Command: cmd}}})
	lines := strings.Split(text, "\n")
	if lines[0] != "````" {
		t.Fatalf("the fence must open the card, longer than the command's backticks: %q", lines[0])
	}
	closed := false
	for _, l := range lines[1:] {
		if l == lines[0] {
			closed = true
			break
		}
		if strings.HasPrefix(l, "what helm wrote") {
			break
		}
	}
	if !closed || !strings.Contains(text, "command: "+cmd) {
		t.Fatalf("the applied lines must sit whole inside the fence: %q", text)
	}
}
