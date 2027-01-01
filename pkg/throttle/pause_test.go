package throttle

import (
	"testing"
	"time"
)

func TestTerminalQuotaDiagnostic(t *testing.T) {
	now := time.Date(2027, 1, 1, 7, 0, 0, 0, time.UTC)
	for _, msg := range []string{
		"429 Subscription quota exhausted. Your usage window resets at 2027-01-04T00:00:00Z",
		"HTTP 429\nRetry-After: 120",
		"rate limited, try again in 5 minutes",
		"too many requests; retry in 30 seconds",
		"ERROR: You've hit your usage limit. Visit https://chatgpt.com/codex/settings/usage to purchase more credits or try again at 11:41 AM.",
	} {
		want, parsed := ParseReset(msg, now)
		if got, ok := TerminalQuota(msg, 1, now); !parsed || !ok || !got.Equal(want) {
			t.Errorf("%q: got %v, want %v", msg, got, want)
		}
		if _, ok := TerminalQuota(msg+" was the test input", 1, now); ok {
			t.Errorf("accepted prose after %q", msg)
		}
	}
}
