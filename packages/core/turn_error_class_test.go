package core

import (
	"errors"
	"fmt"
	"testing"

	"terva.sh/terva/packages/provider"
)

// The class reads the typed provider error, through any wrapping. An untyped
// error has no class, whatever its text says.
func TestTurnErrorClassReadsTheTypedError(t *testing.T) {
	for _, c := range []struct {
		name string
		err  error
		want string
	}{
		{"a 429", provider.NewHTTPError("anthropic", 429, "", "rate limited"), TurnErrorRateLimit},
		{"a spent quota on a 429", provider.NewHTTPError("openai", 429, "", `{"error":{"code":"insufficient_quota"}}`), TurnErrorUsageLimit},
		{"a 401", provider.NewHTTPError("anthropic", 401, "", "invalid x-api-key"), TurnErrorCredential},
		{"a 403", provider.NewHTTPError("anthropic", 403, "", "forbidden"), TurnErrorCredential},
		{"an in-stream rate limit", provider.NewAPIError("anthropic", "rate_limit_error: slow down", true), TurnErrorRateLimit},
		{"a wrapped 429", fmt.Errorf("turn: %w", provider.NewHTTPError("anthropic", 429, "", "x")), TurnErrorRateLimit},
		{"a 400", provider.NewHTTPError("anthropic", 400, "", "tool input did not parse"), ""},
		{"a 500", provider.NewHTTPError("anthropic", 500, "", "internal"), ""},
		{"an untyped error that says rate limit", errors.New("http 429: rate limit"), ""},
		{"no error", nil, ""},
	} {
		if got := TurnErrorClass(c.err); got != c.want {
			t.Errorf("%s: class = %q, want %q", c.name, got, c.want)
		}
	}
}
