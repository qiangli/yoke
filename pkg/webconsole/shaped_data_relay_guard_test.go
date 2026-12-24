package webconsole

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

// The relay as the console starts it, on its own listener.
func TestDataRelayGuard(t *testing.T) {
	var reached atomic.Int32
	owner := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached.Add(1) }))
	defer owner.Close()
	app := shapedApp{name: "copy", upstream: owner.URL + "/app/club", opts: ShapeOptions{Email: "member@example.test"}}
	relayURL, relay, err := app.startDataRelay(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer relay.Close()
	for _, c := range []struct {
		name, host, origin string
		want               int
	}{
		{"the app's own server", "", "", 200},
		{"foreign name", "outside.example", "", 403},
		{"other site", "", "https://outside.example", 403},
	} {
		before := reached.Load()
		r, err := http.NewRequest("POST", relayURL+"api/x", nil)
		if err != nil {
			t.Fatal(err)
		}
		if c.host != "" {
			r.Host = c.host
		}
		if c.origin != "" {
			r.Header.Set("Origin", c.origin)
		}
		resp, err := http.DefaultClient.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != c.want || (reached.Load() != before) != (c.want == 200) {
			t.Errorf("%s: %d, owner reached %v", c.name, resp.StatusCode, reached.Load() != before)
		}
	}
}
