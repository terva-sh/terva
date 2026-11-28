package provider

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// geminiFrames drives one SSE response made of frames and returns the terminal
// event and the last usage report.
func geminiFrames(t *testing.T, frames ...string) (EventDone, Usage) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("content-type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		for _, f := range frames {
			_, _ = w.Write([]byte("data: " + f + "\n\n"))
		}
	}))
	defer srv.Close()

	evs, err := NewGemini("k", srv.URL).Stream(context.Background(), Request{
		Model:    "gemini-3.1-pro-preview",
		Messages: []Message{{Role: RoleUser, Content: []Content{TextBlock{Text: "hi"}}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	var done EventDone
	var usage Usage
	for ev := range evs {
		switch e := ev.(type) {
		case EventDone:
			done = e
		case EventUsage:
			usage = e.Usage
		}
	}
	return done, usage
}

// assertPromptBlocked checks that done is a permanent error naming reason.
func assertPromptBlocked(t *testing.T, done EventDone, reason string) {
	t.Helper()
	if done.Stop != StopError || done.Err == nil {
		t.Fatalf("stop=%v err=%v, want StopError with an error", done.Stop, done.Err)
	}
	if !strings.Contains(done.Err.Error(), reason) {
		t.Errorf("Err = %q, want it to name the block reason %s", done.Err, reason)
	}
	if errors.Is(done.Err, io.ErrUnexpectedEOF) {
		t.Errorf("Err = %q reads as a stream that died, want a prompt block", done.Err)
	}
	var pe *ProviderError
	if !errors.As(done.Err, &pe) {
		t.Fatalf("Err is %T, want *ProviderError so canRetryError can classify it", done.Err)
	}
	if pe.Transient {
		t.Error("Transient = true; the same prompt is blocked again on every retry")
	}
}

// 🔑 Gemini refuses a blocked prompt with promptFeedback.blockReason and no
// candidate, so no finishReason ever arrives. Without a read of promptFeedback
// the stream ended as a death, which is transient, and the turn loop retried a
// refusal that cannot succeed.
func TestGeminiPromptBlockIsAPermanentError(t *testing.T) {
	done, usage := geminiFrames(t,
		`{"promptFeedback":{"blockReason":"PROHIBITED_CONTENT"},"usageMetadata":{"promptTokenCount":12,"totalTokenCount":12}}`)

	assertPromptBlocked(t, done, "PROHIBITED_CONTENT")
	if usage.InputTokens != 12 {
		t.Errorf("InputTokens = %d, want 12: the blocked prompt is still billed", usage.InputTokens)
	}
}

// The block can also arrive in a later chunk, after the stream started. The
// prompt block still decides the turn.
func TestGeminiPromptBlockInALaterChunk(t *testing.T) {
	done, _ := geminiFrames(t,
		`{"candidates":[{"content":{"role":"model","parts":[{"text":"Sure"}]}}]}`,
		`{"candidates":[{"content":{"role":"model","parts":[{"text":""}]}}],"promptFeedback":{"blockReason":"SAFETY"}}`)

	assertPromptBlocked(t, done, "SAFETY")
}

// promptFeedback without a block reason carries only safety ratings, and
// BLOCK_REASON_UNSPECIFIED is the enum's zero value. Neither is a block, so a
// normal stream beside them still ends clean.
func TestGeminiPromptFeedbackWithoutABlockIsNotAnError(t *testing.T) {
	for name, feedback := range map[string]string{
		"no feedback":  ``,
		"ratings only": `,"promptFeedback":{"safetyRatings":[{"category":"HARM_CATEGORY_HARASSMENT","probability":"NEGLIGIBLE"}]}`,
		"unspecified":  `,"promptFeedback":{"blockReason":"BLOCK_REASON_UNSPECIFIED"}`,
	} {
		done, _ := geminiFrames(t,
			`{"candidates":[{"content":{"role":"model","parts":[{"text":"hello"}]},"finishReason":"STOP"}]`+feedback+`}`)
		if done.Stop != StopEnd || done.Err != nil {
			t.Errorf("%s: stop=%v err=%v, want StopEnd with no error", name, done.Stop, done.Err)
		}
	}
}
