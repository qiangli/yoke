package social

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

// A rate-limited read waits for Retry-After and succeeds; a write is not
// retried; a read that stays limited fails after the bounded retries.
func TestClientPacesRateLimitedReads(t *testing.T) {
	defer func(w, m time.Duration) { rateLimitWait, rateLimitMaxWait = w, m }(rateLimitWait, rateLimitMaxWait)
	rateLimitWait, rateLimitMaxWait = time.Millisecond, 5*time.Millisecond
	var calls, limited atomic.Int32
	limited.Store(2)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if limited.Add(-1) >= 0 {
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(http.StatusTooManyRequests)
			w.Write([]byte(`{"error":"rate limit exceeded"}`))
			return
		}
		w.Write([]byte(`{}`))
	}))
	defer srv.Close()
	c := &Client{BaseURL: srv.URL, HTTP: srv.Client()}

	if _, err := c.do(context.Background(), http.MethodGet, "/api/v1/profiles?email=x", nil); err != nil || calls.Load() != 3 {
		t.Fatalf("paced read: err=%v calls=%d, want nil after 3 calls", err, calls.Load())
	}

	calls.Store(0)
	limited.Store(1)
	if _, err := c.do(context.Background(), http.MethodPut, "/api/v1/profile", map[string]string{}); err == nil || calls.Load() != 1 {
		t.Fatalf("write: err=%v calls=%d, want the 429 after one call", err, calls.Load())
	}

	calls.Store(0)
	limited.Store(100)
	_, err := c.do(context.Background(), http.MethodGet, "/api/v1/profiles?email=x", nil)
	if apiErr, ok := err.(*APIError); !ok || apiErr.Status != http.StatusTooManyRequests || calls.Load() != rateLimitRetries+1 {
		t.Fatalf("persistent limit: err=%v calls=%d, want 429 after %d calls", err, calls.Load(), rateLimitRetries+1)
	}
}
