package core

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"terva.sh/terva/packages/provider"
)

// geminiTurnRequests runs one prompt through the agent loop against a real
// Gemini client whose server answers every request with frame. It returns how
// many requests reached the server and the error of the last turn.
func geminiTurnRequests(t *testing.T, frame string) (int32, error) {
	t.Helper()
	var requests int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&requests, 1)
		w.Header().Set("content-type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("data: " + frame + "\n\n"))
	}))
	defer srv.Close()

	a := newTestAgent(provider.NewGemini("k", srv.URL), "gemini-3.1-pro-preview", "system", Registry{})
	a.retryBaseDelay = time.Millisecond

	var lastErr error
	_ = a.Prompt(context.Background(), "hello", nil, func(ev AgentEvent) {
		if e, ok := ev.(EvTurnEnd); ok && e.Err != nil {
			lastErr = e.Err
		}
	})
	return atomic.LoadInt32(&requests), lastErr
}

// 🔑 A Gemini prompt block is a refusal of the prompt itself, so the same
// request is refused again on every retry. The loop must fail on the first
// attempt and show the block reason, and must not spend the retry budget.
func TestAgentDoesNotRetryAGeminiPromptBlock(t *testing.T) {
	n, err := geminiTurnRequests(t, `{"promptFeedback":{"blockReason":"PROHIBITED_CONTENT"},"usageMetadata":{"promptTokenCount":12}}`)
	if n != 1 {
		t.Errorf("requests = %d, want 1: a prompt block cannot succeed on a retry", n)
	}
	if err == nil || !strings.Contains(err.Error(), "PROHIBITED_CONTENT") {
		t.Errorf("turn error = %v, want it to name the block reason", err)
	}
}

// The positive control for the count above: a stream that ends with no
// terminal frame and no block is a truncation, and the loop retries it.
func TestAgentRetriesAGeminiStreamThatDied(t *testing.T) {
	n, _ := geminiTurnRequests(t, `{"candidates":[{"content":{"role":"model","parts":[{"text":"par"}]}}]}`)
	if n < 2 {
		t.Errorf("requests = %d, want a retry of a truncated stream", n)
	}
}
