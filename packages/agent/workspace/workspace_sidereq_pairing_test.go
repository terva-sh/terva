package workspace

// A side request (/nextstep, /btw) sends the session's transcript, and a
// provider rejects a transcript that leaves a tool call without its result:
// "No tool output found for function call call_…" on the Responses API,
// "tool_use ids were found without tool_result blocks" on Anthropic. A real
// turn repairs the transcript before it sends it, so a side request must too.

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"

	"terva.sh/terva/packages/provider"
)

// openCallTranscripts are the two shapes that leave a call open. The trailing
// one is a turn still running its tool, or one cut off before the result
// landed. The middle one is an older abort that the session kept.
func openCallTranscripts() map[string][]provider.Message {
	user := func(s string) provider.Message {
		return provider.Message{Role: provider.RoleUser, Content: []provider.Content{provider.TextBlock{Text: s}}}
	}
	call := provider.Message{Role: provider.RoleAssistant, Content: []provider.Content{
		provider.TextBlock{Text: "Let me read it."},
		provider.ToolCallBlock{ID: "call_open", Name: "read", Arguments: json.RawMessage(`{"path":"main.go"}`)},
	}}
	answer := provider.Message{Role: provider.RoleAssistant, Content: []provider.Content{provider.TextBlock{Text: "done"}}}
	return map[string][]provider.Message{
		"trailing": {user("what broke the build?"), call},
		"middle":   {user("what broke the build?"), call, user("go on"), answer},
	}
}

// assertEveryCallAnswered fails when an assistant tool call has no result for
// its id in the message right after it, which is the rule the providers apply.
func assertEveryCallAnswered(t *testing.T, msgs []provider.Message) {
	t.Helper()
	calls := 0
	for i, m := range msgs {
		for _, c := range m.Content {
			cb, ok := c.(provider.ToolCallBlock)
			if !ok {
				continue
			}
			calls++
			answered := false
			if i+1 < len(msgs) {
				for _, r := range msgs[i+1].Content {
					if rb, ok := r.(provider.ToolResultBlock); ok && rb.CallID == cb.ID {
						answered = true
					}
				}
			}
			if !answered {
				t.Fatalf("message %d calls %s, and message %d holds no result for it", i, cb.ID, i+1)
			}
		}
	}
	// The positive control: the request still carries the call. A fix that
	// dropped the call would pass the loop above with nothing to check.
	if calls == 0 {
		t.Fatal("the request carries no tool call, so the check above proved nothing")
	}
}

// assertTranscriptUnchanged compares content, not just length. A repair that
// edited a message in place would keep the count and still change what the
// session holds.
func assertTranscriptUnchanged(t *testing.T, seed, got []provider.Message) {
	t.Helper()
	if !reflect.DeepEqual(got, seed) {
		t.Fatalf("the transcript changed:\nbefore: %#v\nafter:  %#v", seed, got)
	}
}

func TestNextStepAnswersAToolCallTheTranscriptLeftOpen(t *testing.T) {
	for name, seed := range openCallTranscripts() {
		t.Run(name, func(t *testing.T) {
			w, s, cl := nextStepSession(t, "s1", "run the tests")
			s.agent.SetMessages(seed)

			if _, err := w.SuggestNextStep(context.Background(), "s1", asked); err != nil {
				t.Fatalf("suggest: %v", err)
			}
			assertEveryCallAnswered(t, cl.lastReq(t).Messages)
			// The repair is for the request alone. The session keeps what it had.
			assertTranscriptUnchanged(t, seed, s.agent.Messages())
		})
	}
}

func TestSideChatAnswersAToolCallTheTranscriptLeftOpen(t *testing.T) {
	for name, seed := range openCallTranscripts() {
		t.Run(name, func(t *testing.T) {
			w, s, cl := sidechatTestSession(t, "s1")
			s.agent.SetMessages(seed)

			id, err := w.SideChatOpen(context.Background(), "s1")
			if err != nil {
				t.Fatalf("open: %v", err)
			}
			if _, err := w.SideChatAsk(context.Background(), "s1", id, nil, "a side question"); err != nil {
				t.Fatalf("ask: %v", err)
			}
			assertEveryCallAnswered(t, cl.lastRequest(t).Messages)
			assertTranscriptUnchanged(t, seed, s.agent.Messages())
		})
	}
}
